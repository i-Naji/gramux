package gotd

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/engine"
)

// plain is text of a table, which may not be nil.
func plain(text string) tg.RichTextClass {
	if text == "" {
		return &tg.TextEmpty{}
	}
	return &tg.TextPlain{Text: text}
}

var number = regexp.MustCompile(`^[-+]?[0-9][0-9,.]*%?$`)

func table(t engine.Table) *tg.PageBlockTable {
	right := make([]bool, len(t.Columns))
	for i := range right {
		right[i] = !slices.ContainsFunc(t.Rows, func(r []string) bool { return r[i] != "" && !number.MatchString(r[i]) })
	}
	row := func(cells []string, head bool) tg.PageTableRow {
		var out tg.PageTableRow
		for i, text := range cells {
			cell := tg.PageTableCell{Header: head, AlignRight: right[i]}
			cell.SetText(plain(text))
			if rest, ok := strings.CutPrefix(text, "https://"); ok && !strings.ContainsAny(text, " \n") {
				cell.SetText(&tg.TextURL{Text: plain(rest), URL: text})
			}
			out.Cells = append(out.Cells, cell)
		}
		return out
	}
	out := &tg.PageBlockTable{Bordered: true, Striped: true, Title: plain(t.Title), Rows: []tg.PageTableRow{row(t.Columns, true)}}
	for _, r := range t.Rows {
		out.Rows = append(out.Rows, row(r, false))
	}
	return out
}

// SendTables implements engine.Composer with a rich message. Telegram takes
// Markdown and HTML for one from bots only; an account sends blocks.
func (e *Engine) SendTables(ctx context.Context, a engine.Account, chatID string, id int64, tables []engine.Table, o engine.SendOptions) (int, error) {
	c, in, err := e.sendTarget(ctx, a, chatID)
	if err != nil {
		return 0, err
	}
	rich := &tg.InputRichMessage{}
	for _, t := range tables {
		rich.Blocks = append(rich.Blocks, table(t))
	}
	req := &tg.MessagesSendMessageRequest{Peer: in, RandomID: id}
	req.SetRichMessage(rich)
	schedule(req, o)
	res, err := c.API.MessagesSendMessage(ctx, req)
	if err != nil {
		return 0, sendErr(err)
	}
	return sent(res, id)
}
