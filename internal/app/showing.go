package app

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/format"
	"github.com/i-Naji/gramux/internal/policy"
)

// What the owner is shown of a write. They decide by it, so it has everything
// that the write would do, and nothing in it can pass for something else: what
// others wrote stands behind a bar, and what can be hidden in a text, such as
// where a link goes, is said before it.

// textLines is a text on lines of its own, each behind a bar.
func textLines(text string) string {
	lines := strings.FieldsFunc(strings.ReplaceAll(text, "\r\n", "\n"), isLineEnd)
	return "│ " + strings.Join(lines, "\n│ ")
}

// isLineEnd reports whether a character begins a new line on some screen.
func isLineEnd(r rune) bool {
	return r == '\n' || r == '\r' || r == '\v' || r == '\f' || r == '\u0085' || r == ' ' || r == ' '
}

// oneLine is a short text of someone else's on one line, in quotes.
func oneLine(text string, most int) string { return strconv.Quote(short(text, most)) }

// short is a text on one line and cut, without what a screen does not show.
func short(text string, most int) string {
	runes := []rune(strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		switch {
		case isLineEnd(r):
			return ' '
		case !unicode.IsPrint(r) && r != '\u200d': // which joins emoji
			return -1
		}
		return r
	}, text)), " "))
	if len(runes) > most {
		return string(runes[:most]) + "…"
	}
	return string(runes)
}

// maxLinks is how many links or buttons of one text are named one by one, and
// maxLinkText how much of the card they can take, so that there is room for the
// text.
const (
	maxLinks    = 12
	maxLinkText = 1200
)

// linkFacts says where the links and buttons of a text go, a line each.
func linkFacts(links []engine.TextLink, buttons [][]engine.Button) string {
	var facts []string
	for _, l := range links {
		if l.Text == "" {
			facts = append(facts, "it shows a preview of "+short(l.URL, 300))
			continue
		}
		facts = append(facts, fmt.Sprintf("the text %s opens %s", oneLine(l.Text, 100), short(l.URL, 300)))
	}
	for _, row := range buttons {
		for _, b := range row {
			if b.URL != "" {
				facts = append(facts, fmt.Sprintf("the button %s opens %s", oneLine(b.Text, maxButtonText), short(b.URL, 300)))
			} else {
				facts = append(facts, "a button "+oneLine(b.Text, maxButtonText))
			}
		}
	}
	out := ""
	for i, f := range facts {
		if i == maxLinks || i > 0 && units(out)+units(f) > maxLinkText {
			return out + fmt.Sprintf("[%d more links or buttons, "+linkMark+"\n", len(facts)-i)
		}
		out += "[" + f + "]\n"
	}
	return out
}

// linksIn are the links that the formatting of a text holds.
func linksIn(parts ...format.Part) []engine.TextLink {
	var out []engine.TextLink
	for _, p := range parts {
		for _, e := range p.Entities {
			if e.URL != "" {
				out = append(out, engine.TextLink{Text: format.Slice(p.Text, e.Offset, e.Length), URL: e.URL})
			}
		}
	}
	return out
}

// outButtons are buttons to be sent, as they would be read.
func outButtons(rows [][]engine.OutButton) [][]engine.Button {
	var out [][]engine.Button
	for _, row := range rows {
		var r []engine.Button
		for _, b := range row {
			r = append(r, engine.Button{Text: b.Text, URL: b.URL})
		}
		out = append(out, r)
	}
	return out
}

// sourceMessage is a message as it was when the owner was asked to pass it on.
type sourceMessage struct {
	ID     int
	From   string `json:",omitempty"`
	Out    bool   `json:",omitempty"`
	Text   string `json:",omitempty"`
	Media  string `json:",omitempty"`
	Edited int64  `json:",omitempty"`
	// Digest is of what is not in the other fields: formatting, links, buttons
	// and which file it is.
	Digest string
}

// sources reads the messages that a write passes on, for the owner to see and
// to compare when it is carried out. One that is not in the chat, or that cannot
// be read, refuses the write: the card would show less than is sent.
func (s *Service) sources(ctx context.Context, a engine.Account, chat string, ids []int) ([]sourceMessage, string, error) {
	ms, err := s.Chats.MessagesByID(ctx, a, chat, ids)
	if err != nil {
		if !notApplied(err) {
			err = fmt.Errorf("%w: what would be forwarded cannot be read: %w", engine.ErrNotSent, err)
		}
		return nil, "", err
	}
	if len(ms) != len(ids) {
		return nil, "", fmt.Errorf("%w: not all of the messages are in %s", engine.ErrNotFound, chat)
	}
	most := max(120, (maxShown-maxField)/len(ms)-200)
	var out []sourceMessage
	var shown []string
	for _, m := range ms {
		from := m.FromID
		if from == "" {
			from = m.FromUsername
		}
		one := sourceMessage{ID: m.ID, From: from, Out: m.Out, Text: m.Text, Media: m.Media, Digest: m.Digest}
		if !m.Edited.IsZero() {
			one.Edited = m.Edited.Unix()
		}
		out, shown = append(out, one), append(shown, described(m, most))
	}
	said := strings.Join(shown, "\n")
	if len(ms) > 1 && units(said) > maxShown-maxField {
		return nil, "", bad("ids", "are too many to show to the owner, who has to approve it. Forward fewer at a time")
	}
	return out, said, nil
}

// described shows a message: who wrote it, what it carries, where its links go
// and what it says.
func described(m ChatMessage, most int) string {
	by := "this account"
	if !m.Out {
		by = m.FromID
		if m.From != "" {
			by = strings.TrimSpace(oneLine(m.From, 60) + " " + m.FromID)
		}
		if by == "" {
			by = "someone who is not named"
		}
	}
	out := fmt.Sprintf("message %d by %s", m.ID, by)
	if m.Media != "" {
		out += ", with " + m.Media
	}
	if !m.Edited.IsZero() {
		out += ", edited " + showValue(m.Edited)
	}
	out += "\n" + linkFacts(m.Links, m.Buttons)
	if strings.TrimSpace(m.Text) != "" {
		out += textLines(cut(m.Text, most))
	} else {
		out += "(no text)"
	}
	return out
}

// lookTime bounds what is read only to make a card easier to understand.
const lookTime = 3 * time.Second

// maxNamed is how many messages that a write names are shown on its card.
const maxNamed = 5

// readsAll reports whether the caller may read every chat that the call is
// about.
func (c *call) readsAll() bool {
	if !c.g.Can(policy.ScopeRead) {
		return false
	}
	for _, t := range c.touched {
		if t.chat != "" && !c.g.Readable(t.chat) {
			return false
		}
	}
	return c.target == "" || c.bot != "" || c.g.Readable(c.target)
}

// sees reports whether the caller could read a card posted to the owner by an
// account: in Saved Messages, or in the owner's chat with the bot. Where that
// cannot be told, it could.
func (s *Service) sees(c *call, card engine.Account, owner string) bool {
	if !c.g.Can(policy.ScopeRead) {
		return false
	}
	chat := owner
	if card != c.a {
		id := int64(0)
		if s.BotID != nil {
			id = s.BotID(card)
		}
		if id == 0 {
			return len(c.g.ReadChats) > 0
		}
		chat = "user:" + strconv.FormatInt(id, 10)
	}
	return c.g.Readable(chat)
}

// surroundings tells what the numbers of a request stand for: the names of its
// chats, and how the messages begin that it would change. It is left out where
// it is not at hand, since the numbers are there in any case.
//
// open says that the caller can read the card itself. Then a chat that it may
// not read is only named there, and the owner looks at it in Telegram.
func (s *Service) surroundings(ctx context.Context, c *call, open bool) string {
	if s.Chats == nil || s.Bots[c.a] {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, lookTime)
	defer cancel()
	ids := []string{c.target}
	for _, t := range c.touched {
		ids = append(ids, t.chat)
	}
	out := ""
	if page, err := s.Chats.Chats(ctx, c.a, engine.ChatQuery{Archived: true}); err == nil {
		for _, ch := range page.Chats {
			if slices.Contains(ids, ch.ID) && ch.Title != "" {
				out += fmt.Sprintf("[%s is %s %s]\n", ch.ID, ch.Kind, oneLine(ch.Title, 60))
			}
		}
	}
	if c.what == "chat forward" { // its messages are shown whole
		return out
	}
	for _, t := range c.touched {
		var named []int
		for _, id := range t.messages {
			if id > 0 {
				named = append(named, id)
			}
		}
		if t.replyTo > 0 {
			named = append(named, t.replyTo)
		}
		if open && !c.g.Readable(t.chat) {
			if len(named) > 0 {
				out += fmt.Sprintf("[%s may not read %s, so its messages are not shown here: look at message %d there]\n", c.g.Name, t.chat, named[0])
			}
			continue
		}
		for _, id := range named[:min(len(named), maxNamed)] {
			ms, err := s.Chats.MessagesByID(ctx, c.a, t.chat, []int{id})
			if err != nil || len(ms) != 1 {
				continue
			}
			kind := ""
			if ms[0].Media != "" {
				kind = ms[0].Media + " "
			}
			out += fmt.Sprintf("[message %d reads now: %s%s]\n", id, kind, oneLine(ms[0].Text, 200))
		}
	}
	return out
}

// shown lists every field of a request that is set, one a line: the short ones
// first, so that a long one cannot push them off the card.
func shown(v any) string {
	var short, long []string
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		for i := range v.NumField() {
			f, field := v.Type().Field(i), v.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() && !f.Anonymous || name == "-" || field.IsZero() {
				continue
			}
			if f.Anonymous && field.Kind() == reflect.Struct {
				walk(field)
				continue
			}
			if name == "" {
				name = strings.ToLower(f.Name)
			}
			text := showValue(field.Interface())
			switch {
			case text == "":
			case strings.ContainsFunc(text, isLineEnd):
				// Its lines must not pass for fields of their own.
				long = append(long, name+":\n"+textLines(cut(text, maxField)))
			case units(text) > 200:
				long = append(long, name+": "+cut(text, maxField))
			default:
				short = append(short, name+": "+text)
			}
		}
	}
	walk(reflect.ValueOf(v))
	return strings.Join(append(short, long...), "\n")
}

func showValue(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case time.Time:
		return v.UTC().Format("2006-01-02 15:04 UTC")
	case []string:
		return strings.Join(v, ", ")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "[cannot be shown]"
	}
	return string(raw)
}
