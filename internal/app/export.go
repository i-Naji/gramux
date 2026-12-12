package app

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strconv"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// Sizes of an export.
const (
	DefaultExport = 5000
	MaxExport     = 50000
	exportTime    = 40 * time.Second
)

// ExportRequest selects what to export: at most Max messages, older than
// BeforeID and newer than AfterID when they are set.
type ExportRequest struct {
	BeforeID int `json:"before_id,omitempty"`
	AfterID  int `json:"after_id,omitempty"`
	Max      int `json:"max_messages,omitempty"`
}

// Exported is one file of an export: one message a line, newest first. An
// export that is not Complete goes on with NextBeforeID as before_id, in a
// file of its own; the files put together are the whole.
type Exported struct {
	Chat     string `json:"chat"`
	Path     string `json:"path,omitempty"`
	SendPath string `json:"send_path,omitempty"` // as file_send takes it
	Messages int    `json:"messages"`
	Size     int64  `json:"size"`
	NewestID int    `json:"newest_id,omitempty"`
	OldestID int    `json:"oldest_id,omitempty"`
	Complete bool   `json:"complete"`
	// Stopped says why it ended early: "time", "size", or the code of what
	// Telegram said.
	Stopped      string `json:"stopped,omitempty"`
	NextBeforeID int    `json:"next_before_id,omitempty"`
}

// ChatExport writes messages of a chat of the read list to a file in the
// files folder, page by page, so a long chat is never whole in memory.
func (s *Service) ChatExport(ctx context.Context, g Grant, account, chat string, in ExportRequest) (out Exported, err error) {
	c, err := s.enter("chat export", g, account, chat)
	defer func() {
		c.done(err, "chat", chat, "messages", out.Messages, "complete", out.Complete, "stopped", out.Stopped)
	}()
	if err != nil {
		return Exported{}, err
	}
	if !g.Can(ScopeRead) {
		return Exported{}, ErrForbidden
	}
	switch {
	case in.BeforeID < 0:
		return Exported{}, bad("before_id", "must not be negative")
	case in.AfterID < 0:
		return Exported{}, bad("after_id", "must not be negative")
	case in.Max < 0:
		return Exported{}, bad("max_messages", "must not be negative")
	}
	if s.FilesDir == "" {
		return Exported{}, ErrUnsupported
	}
	most, limit := size(in.Max, DefaultExport, MaxExport), s.ExportTime
	if limit <= 0 {
		limit = exportTime
	}
	out.Chat = chat
	if _, err := s.gate(ctx, c, nil, ""); err != nil {
		return Exported{}, err
	}
	out.Path, out.SendPath, out.Size, err = s.saveAs(ctx, c.a, chat, func(f *os.File) (string, error) {
		w := bufio.NewWriter(f)
		lines := json.NewEncoder(w)
		lines.SetEscapeHTML(false) // a file, not a page
		q := engine.HistoryQuery{BeforeID: in.BeforeID, AfterID: in.AfterID}
		for out.Stopped == "" {
			q.Limit = min(MaxHistoryPage, most-out.Messages)
			ms, err := s.Chats.ChatHistory(ctx, c.a, chat, q)
			switch {
			case err != nil && (out.Messages == 0 || ctx.Err() != nil):
				return "", err
			case err != nil:
				out.Stopped = Code(err)
				continue
			case len(ms) == 0:
				out.Complete = true
				return out.name(), w.Flush()
			}
			for i := len(ms) - 1; i >= 0; i-- {
				if err := lines.Encode(ms[i]); err != nil {
					return "", err
				}
			}
			if out.Messages == 0 {
				out.NewestID = ms[len(ms)-1].ID
			}
			out.Messages += len(ms)
			out.OldestID, q.BeforeID = ms[0].ID, ms[0].ID
			switch {
			case out.Messages >= most:
				out.Stopped = "size"
			case time.Since(c.began) >= limit:
				out.Stopped = "time"
			}
		}
		out.NextBeforeID = out.OldestID
		return out.name(), w.Flush()
	})
	if err != nil {
		return Exported{}, err
	}
	return out, nil
}

// name is the file's, after the chat and the messages in it; none without
// messages.
func (e Exported) name() string {
	if e.Messages == 0 {
		return ""
	}
	return fileName(e.Chat, strconv.Itoa(e.NewestID)+"-"+strconv.Itoa(e.OldestID), "export.jsonl")
}
