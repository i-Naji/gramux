package app

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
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

// Exported is one file of an export: one message a line, newest first, or with
// AfterID alone oldest first. An export that is not Complete goes on with
// NextBeforeID as before_id, or NextAfterID as after_id, in a file of its own;
// the files put together are the whole.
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
	NextAfterID  int    `json:"next_after_id,omitempty"`
}

// ChatExport writes messages of a chat of the read list to a file in the
// files folder, page by page, so a long chat is never whole in memory.
func (s *Service) ChatExport(ctx context.Context, g policy.Grant, account, chat string, in ExportRequest) (out Exported, err error) {
	c, err := s.enter("chat export", g, account, chat)
	defer func() {
		c.done(err, "chat", chat, "messages", out.Messages, "complete", out.Complete, "stopped", out.Stopped)
	}()
	if err != nil {
		return Exported{}, err
	}
	if !g.Can(policy.ScopeRead) {
		return Exported{}, policy.ErrForbidden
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
		forward := in.AfterID > 0 && in.BeforeID == 0
		for out.Stopped == "" {
			q.Limit = min(MaxHistoryPage, most-out.Messages)
			page, err := s.Chats.ChatHistory(ctx, c.a, chat, q)
			switch {
			case err != nil && (out.Messages == 0 || ctx.Err() != nil):
				return "", err
			case err != nil:
				out.Stopped = Code(err)
				continue
			}
			ms := page.Messages
			if !forward {
				slices.Reverse(ms)
			}
			for _, m := range ms {
				if err := lines.Encode(m); err != nil {
					return "", err
				}
				if out.OldestID == 0 || m.ID < out.OldestID {
					out.OldestID = m.ID
				}
				out.NewestID = max(out.NewestID, m.ID)
			}
			out.Messages += len(ms)
			if page.End {
				out.Complete = true
				return out.name(), w.Flush()
			}
			if forward {
				q.AfterID = page.Next
			} else {
				q.BeforeID = page.Next
			}
			switch {
			case out.Messages >= most:
				out.Stopped = "size"
			case time.Since(c.began) >= limit:
				out.Stopped = "time"
			}
		}
		if forward {
			out.NextAfterID = q.AfterID
		} else {
			out.NextBeforeID = q.BeforeID
		}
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
