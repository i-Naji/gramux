package format

import (
	"reflect"
	"strings"
	"testing"
)

func ents(es ...Entity) []Entity { return es }

func TestMarkdown(t *testing.T) {
	for in, want := range map[string]struct {
		plain string
		ents  []Entity
	}{
		"**bold** and _it_":       {"bold and it", ents(Entity{Type: Bold, Offset: 0, Length: 4}, Entity{Type: Italic, Offset: 9, Length: 2})},
		"a `x*y` b":               {"a x*y b", ents(Entity{Type: Code, Offset: 2, Length: 3})},
		"see [docs](https://x.y)": {"see docs", ents(Entity{Type: Link, Offset: 4, Length: 4, URL: "https://x.y"})},
		"snake_case_name":         {"snake_case_name", nil},
		"2 * 3 = 6":               {"2 * 3 = 6", nil},
		`\*not\*`:                 {"*not*", nil},
		"~~gone~~ ||secret||":     {"gone secret", ents(Entity{Type: Strike, Offset: 0, Length: 4}, Entity{Type: Spoiler, Offset: 5, Length: 6})},
		"```go\nx := 1\n```":      {"x := 1", ents(Entity{Type: Pre, Offset: 0, Length: 6, Language: "go"})},
		"> one\n> two\nafter":     {"one\ntwo\nafter", ents(Entity{Type: Blockquote, Offset: 0, Length: 7})},
		"[js](javascript:x)":      {"[js](javascript:x)", nil},
		"📊 **سلام**":              {"📊 سلام", ents(Entity{Type: Bold, Offset: 3, Length: 4})},
	} {
		plain, got, err := Parse(Markdown, in)
		if err != nil || plain != want.plain || !reflect.DeepEqual(got, want.ents) {
			t.Errorf("%q: %q %+v %v; want %q %+v", in, plain, got, err, want.plain, want.ents)
		}
	}
}

func TestHTML(t *testing.T) {
	plain, got, err := Parse(HTML, `<b>Hi</b> <a href="https://x.y">link</a> &lt;3<br><pre><code class="language-go">x</code></pre>`)
	want := ents(Entity{Type: Bold, Offset: 0, Length: 2}, Entity{Type: Link, Offset: 3, Length: 4, URL: "https://x.y"},
		Entity{Type: Pre, Offset: 11, Length: 1, Language: "go"})
	if err != nil || plain != "Hi link <3\nx" || !reflect.DeepEqual(got, want) {
		t.Errorf("html: %q %+v %v", plain, got, err)
	}
	for _, bad := range []string{"<b>open", "<b></i>", "<script>x</script>", "<a>x</a>", "&nbsp;", `<span class="x">y</span>`, "a < b"} {
		if _, _, err := Parse(HTML, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, _, err := Parse("rtf", "x"); err == nil {
		t.Error("an unknown mode")
	}
}

func TestSplitKeepsPartsWithinTheLimitAndCutsEntities(t *testing.T) {
	para := strings.Repeat("word ", 30) // 150 units
	text := para + "\n\n" + para + "\n\n" + para
	// Bold over every paragraph: HTML, since Markdown markers keep to a line.
	plain, es, _ := Parse(HTML, "<b>"+text+"</b>")
	parts := Split(plain, es, 200)
	if len(parts) != 3 {
		t.Fatalf("%d parts", len(parts))
	}
	for i, p := range parts {
		if p.Length > 200 || strings.HasPrefix(p.Text, "\n") || len(p.Entities) != 1 || p.Entities[0].Offset != 0 || p.Entities[0].Length != p.Length {
			t.Errorf("part %d: %d units, %+v", i, p.Length, p.Entities)
		}
	}
	// One long line splits at spaces; a word longer than the limit is cut.
	long := Split(strings.Repeat("abc ", 100), nil, 50)
	for _, p := range long {
		if p.Length > 50 || strings.HasSuffix(p.Text, " ") {
			t.Errorf("long line part: %q", p.Text)
		}
	}
	if hard := Split(strings.Repeat("x", 120), nil, 50); len(hard) != 3 || hard[0].Length != 50 {
		t.Errorf("hard cut: %+v", hard)
	}
	// Short text is one part; empty text is one empty part.
	if one := Split("hi", nil, 4096); len(one) != 1 || one[0].Text != "hi" {
		t.Errorf("short: %+v", one)
	}
}
