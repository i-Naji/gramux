// Package format turns message text written in Markdown or a small HTML
// subset into plain text and formatting entities, the way Telegram stores
// them, and splits long text into parts Telegram accepts. Offsets and
// lengths count UTF-16 code units, as Telegram does.
package format

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf16"
)

// Modes a text can be written in.
const (
	Plain    = "plain"
	Markdown = "markdown"
	HTML     = "html"
)

// Entity kinds.
const (
	Bold       = "bold"
	Italic     = "italic"
	Underline  = "underline"
	Strike     = "strike"
	Spoiler    = "spoiler"
	Code       = "code"
	Pre        = "pre"
	Link       = "link"
	Blockquote = "blockquote"
)

// Entity is formatting over a range of the plain text.
type Entity struct {
	Type     string `json:"type"`
	Offset   int    `json:"offset"`
	Length   int    `json:"length"`
	URL      string `json:"url,omitempty"`
	Language string `json:"language,omitempty"`
}

// Part is one message of a split text.
type Part struct {
	Text     string   `json:"text"`
	Entities []Entity `json:"entities,omitempty"`
	Length   int      `json:"length"` // in UTF-16 units
}

// Units is the length of s as Telegram counts it.
func Units(s string) int { return len(utf16.Encode([]rune(s))) }

// Parse reads text in a mode: plain (or empty), markdown or html.
func Parse(mode, text string) (string, []Entity, error) {
	switch mode {
	case "", Plain:
		return text, nil, nil
	case Markdown:
		return parseMarkdown(text)
	case HTML:
		return parseHTML(text)
	}
	return "", nil, fmt.Errorf("format %q: use plain, markdown or html", mode)
}

// builder collects plain text and entities, counting UTF-16 units.
type builder struct {
	b     strings.Builder
	units int
	ents  []Entity
}

func (w *builder) write(s string) {
	w.b.WriteString(s)
	w.units += Units(s)
}

func (w *builder) add(e Entity) {
	if e.Length > 0 {
		w.ents = append(w.ents, e)
	}
}

func (w *builder) done() (string, []Entity) {
	sort.SliceStable(w.ents, func(i, j int) bool { return w.ents[i].Offset < w.ents[j].Offset })
	return w.b.String(), w.ents
}

var errUnclosed = errors.New("format: an opened tag is not closed")

// Split cuts formatted text into parts of at most limit units, at a
// paragraph break if it can, else a line break, else a space, else
// anywhere. Entities are cut with the text.
func Split(text string, ents []Entity, limit int) []Part {
	runes := []rune(text)
	// The UTF-16 offset of each rune.
	at := make([]int, len(runes)+1)
	for i, r := range runes {
		at[i+1] = at[i] + len(utf16.Encode([]rune{r}))
	}
	var parts []Part
	start := 0
	for start < len(runes) {
		end := len(runes)
		if at[end]-at[start] > limit {
			// The furthest rune that fits.
			fit := start
			for fit < len(runes) && at[fit+1]-at[start] <= limit {
				fit++
			}
			end = cut(runes, start, fit)
		}
		chunk := strings.TrimRight(string(runes[start:end]), " \n")
		part := Part{Text: chunk, Length: Units(chunk)}
		lo, hi := at[start], at[start]+part.Length
		for _, e := range ents {
			s, f := max(e.Offset, lo), min(e.Offset+e.Length, hi)
			if s < f {
				e.Offset, e.Length = s-lo, f-s
				part.Entities = append(part.Entities, e)
			}
		}
		if part.Text != "" {
			parts = append(parts, part)
		}
		start = end
		for start < len(runes) && (runes[start] == '\n' || runes[start] == ' ') {
			start++
		}
	}
	if len(parts) == 0 {
		parts = []Part{{Text: "", Length: 0}}
	}
	return parts
}

// cut chooses where a part that must end by fit ends.
func cut(runes []rune, start, fit int) int {
	for _, sep := range []string{"\n\n", "\n", " "} {
		s := []rune(sep)
		for i := fit - len(s); i > start; i-- {
			if string(runes[i:i+len(s)]) == sep {
				return i
			}
		}
	}
	return fit
}

// Slice is a part of a text by its offset and length in UTF-16 units, as
// entities count. What reaches beyond the text is cut off.
func Slice(text string, offset, length int) string {
	units := utf16.Encode([]rune(text))
	from := min(max(offset, 0), len(units))
	return string(utf16.Decode(units[from:min(max(from+length, from), len(units))]))
}
