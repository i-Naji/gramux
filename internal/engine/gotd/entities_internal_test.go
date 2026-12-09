package gotd

import (
	"testing"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/format"
)

func TestEveryFormatBecomesATelegramEntity(t *testing.T) {
	kinds := []string{format.Bold, format.Italic, format.Underline, format.Strike, format.Spoiler, format.Code, format.Pre, format.Link, format.Blockquote}
	var in []format.Entity
	for i, k := range kinds {
		in = append(in, format.Entity{Type: k, Offset: i, Length: 1, URL: "https://x.y", Language: "go"})
	}
	out := entitiesOf(in)
	if len(out) != len(kinds) {
		t.Fatalf("%d of %d", len(out), len(kinds))
	}
	if l, ok := out[7].(*tg.MessageEntityTextURL); !ok || l.URL != "https://x.y" || l.Offset != 7 {
		t.Errorf("link: %#v", out[7])
	}
	if p, ok := out[6].(*tg.MessageEntityPre); !ok || p.Language != "go" {
		t.Errorf("pre: %#v", out[6])
	}
}
