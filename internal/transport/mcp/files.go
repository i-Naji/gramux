package mcpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux/internal/app"
)

type fileSendArgs struct {
	Account        string `json:"account" jsonschema:"the Telegram account"`
	Chat           string `json:"chat" jsonschema:"id, such as user:123"`
	Path           string `json:"path,omitempty" jsonschema:"in the files folder"`
	Data           string `json:"data,omitempty" jsonschema:"or base64, at most 5 MB"`
	Name           string `json:"name,omitempty" jsonschema:"file name; required with data"`
	As             string `json:"as,omitempty" jsonschema:"photo (JPEG, PNG, WebP), voice (OGG with Opus) or video_note (square MP4, 640 px, a minute); without it a file"`
	Caption        string `json:"caption,omitempty"`
	ReplyTo        int    `json:"reply_to,omitempty" jsonschema:"message id"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"the same key again does not act twice"`
	whenArgs
}

// inlineImage is a saved image as content a model can look at, when asked
// for and small enough.
func inlineImage(asked bool, saved app.SavedFile) *mcp.ImageContent {
	switch saved.MimeType {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
	default:
		return nil
	}
	if !asked || saved.Size > app.MaxInlineImage {
		return nil
	}
	data, err := os.ReadFile(saved.Path)
	if err != nil || int64(len(data)) > app.MaxInlineImage {
		return nil
	}
	return &mcp.ImageContent{Data: data, MIMEType: saved.MimeType}
}

func fileSendTool(s *toolbox, svc *app.Service, g app.Grant) {
	tool(s, &mcp.Tool{
		Name:        "file_send",
		Title:       "Send a file",
		Description: "Sends a file of the files folder by path, or data with a name." + asked,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no(), OpenWorldHint: yes()},
	}, func(ctx context.Context, in fileSendArgs) (any, error) {
		at, err := in.time()
		if err != nil {
			return nil, err
		}
		return svc.ChatSendFile(ctx, g, in.Account, in.Chat, app.FileSendRequest{
			Path: in.Path, Data: in.Data, Name: in.Name, As: in.As, Caption: in.Caption, ReplyTo: in.ReplyTo,
			SendAt: at, IdempotencyKey: in.IdempotencyKey,
		})
	})
}

// maxViewText is the most text view reads from a file.
const maxViewText = 512 << 10

// textLike says whether a file is text a model can read as it is.
func textLike(mime, name string) bool {
	switch {
	case strings.HasPrefix(mime, "text/"), mime == "application/json", mime == "application/xml", mime == "application/x-yaml",
		mime == "application/yaml", mime == "application/x-ndjson", mime == "application/javascript":
		return true
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".txt", ".md", ".csv", ".tsv", ".json", ".jsonl", ".yaml", ".yml", ".xml", ".log", ".ini", ".toml", ".go", ".py", ".js", ".ts", ".sql", ".html", ".srt", ".vtt":
		return true
	}
	return false
}

// viewed is what view shows of a file.
type viewed struct {
	File  app.SavedFile `json:"file"`
	Shown string        `json:"shown"` // image, text or nothing
	Note  string        `json:"note,omitempty"`
}

// view saves a message's file like download and shows it: an image to
// look at, or the text of a text file.
func view(saved app.SavedFile) (*mcp.CallToolResult, any, error) {
	v := viewed{File: saved, Shown: "nothing"}
	var extra mcp.Content
	switch {
	case inlineImage(true, saved) != nil:
		v.Shown, extra = "image", inlineImage(true, saved)
	case strings.HasPrefix(saved.MimeType, "image/"):
		v.Note = "the image is larger than 1 MB or of a kind that cannot be shown; it is saved at file.path"
	case textLike(saved.MimeType, saved.Name):
		if saved.Size > maxViewText {
			v.Note = "the text is longer than 512 KB; it is saved at file.path"
			break
		}
		data, err := os.ReadFile(saved.Path)
		if err != nil {
			return failed(err)
		}
		if !utf8.Valid(data) {
			v.Note = "the file is not UTF-8 text; it is saved at file.path"
			break
		}
		v.Shown, extra = "text", &mcp.TextContent{Text: string(data)}
	case saved.MimeType == "application/pdf" || strings.EqualFold(filepath.Ext(saved.Name), ".pdf"):
		if saved.Size > maxViewPDF {
			v.Note = "the PDF is larger than 20 MB; it is saved at file.path"
			break
		}
		text, pages, err := pdfText(saved.Path)
		switch {
		case err != nil:
			v.Note = "the PDF's text could not be read (" + err.Error() + "); it is saved at file.path"
		case strings.TrimSpace(text) == "":
			v.Note = fmt.Sprintf("the PDF has %d pages but no text layer, such as a scan; it is saved at file.path", pages)
		default:
			if len(text) > maxViewText {
				text = strings.ToValidUTF8(text[:maxViewText], "") + "\n[cut at 512 KB]"
			}
			v.Shown, v.Note, extra = "text", fmt.Sprintf("%d pages", pages), &mcp.TextContent{Text: text}
		}
	default:
		v.Note = "this kind of file cannot be shown; it is saved at file.path"
	}
	res, _, _ := done(v)
	if extra != nil {
		res.Content = append(res.Content, extra)
	}
	return res, nil, nil
}

// maxViewPDF is the largest PDF view reads.
const maxViewPDF = 20 << 20

// pdfText takes the text out of a PDF, giving up after a while: a PDF is
// someone else's file, and a reader can be led into a long walk or a
// panic by a crafted one.
func pdfText(path string) (text string, pages int, err error) {
	type result struct {
		text  string
		pages int
		err   error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- result{err: fmt.Errorf("the PDF is malformed")}
			}
		}()
		f, r, err := pdf.Open(path)
		if err != nil {
			done <- result{err: errors.New("not a PDF this reader understands")}
			return
		}
		defer func() { _ = f.Close() }()
		plain, err := r.GetPlainText()
		if err != nil {
			done <- result{pages: r.NumPage(), err: errors.New("its text could not be read")}
			return
		}
		var b strings.Builder
		_, err = io.Copy(&b, io.LimitReader(plain, maxViewText+1))
		done <- result{text: strings.ToValidUTF8(b.String(), ""), pages: r.NumPage(), err: err}
	}()
	select {
	case r := <-done:
		return r.text, r.pages, r.err
	case <-time.After(15 * time.Second):
		return "", 0, errors.New("reading it took too long")
	}
}
