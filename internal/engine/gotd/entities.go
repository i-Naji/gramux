package gotd

import (
	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/format"
)

// entitiesOf turns formatting into Telegram's message entities.
func entitiesOf(ents []format.Entity) []tg.MessageEntityClass {
	out := make([]tg.MessageEntityClass, 0, len(ents))
	for _, e := range ents {
		o, l := e.Offset, e.Length
		switch e.Type {
		case format.Bold:
			out = append(out, &tg.MessageEntityBold{Offset: o, Length: l})
		case format.Italic:
			out = append(out, &tg.MessageEntityItalic{Offset: o, Length: l})
		case format.Underline:
			out = append(out, &tg.MessageEntityUnderline{Offset: o, Length: l})
		case format.Strike:
			out = append(out, &tg.MessageEntityStrike{Offset: o, Length: l})
		case format.Spoiler:
			out = append(out, &tg.MessageEntitySpoiler{Offset: o, Length: l})
		case format.Code:
			out = append(out, &tg.MessageEntityCode{Offset: o, Length: l})
		case format.Pre:
			out = append(out, &tg.MessageEntityPre{Offset: o, Length: l, Language: e.Language})
		case format.Link:
			out = append(out, &tg.MessageEntityTextURL{Offset: o, Length: l, URL: e.URL})
		case format.Blockquote:
			out = append(out, &tg.MessageEntityBlockquote{Offset: o, Length: l})
		}
	}
	return out
}
