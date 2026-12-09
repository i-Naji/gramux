package format

import (
	"strings"
	"unicode"
)

// parseMarkdown reads the Markdown agents write: **bold**, *italic* or
// _italic_, __underline__, ~~strike~~, ||spoiler||, `code`, fenced code
// blocks with an optional language, [text](url) links, and > quotes. A
// backslash makes the next character literal, and a marker without its
// closing twin on the same line stays as written.
func parseMarkdown(text string) (string, []Entity, error) {
	w := &builder{}
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if i > 0 {
			w.write("\n")
		}
		if fence, ok := strings.CutPrefix(strings.TrimSpace(line), "```"); ok {
			// A code block, to the closing fence or the end.
			var body []string
			j := i + 1
			for ; j < len(lines) && strings.TrimSpace(lines[j]) != "```"; j++ {
				body = append(body, lines[j])
			}
			start := w.units
			w.write(strings.Join(body, "\n"))
			w.add(Entity{Type: Pre, Offset: start, Length: w.units - start, Language: strings.TrimSpace(fence)})
			i = j
			continue
		}
		if quote, ok := strings.CutPrefix(line, "> "); ok || line == ">" {
			// A quote, over consecutive quoted lines.
			start := w.units
			inline(w, quote)
			for i+1 < len(lines) && (strings.HasPrefix(lines[i+1], "> ") || lines[i+1] == ">") {
				i++
				w.write("\n")
				inline(w, strings.TrimPrefix(strings.TrimPrefix(lines[i], ">"), " "))
			}
			w.add(Entity{Type: Blockquote, Offset: start, Length: w.units - start})
			continue
		}
		inline(w, line)
	}
	plain, ents := w.done()
	return plain, ents, nil
}

var markers = []struct{ mark, kind string }{
	{"**", Bold}, {"__", Underline}, {"~~", Strike}, {"||", Spoiler}, {"*", Italic}, {"_", Italic},
}

// inline writes one line, with its inline formatting.
func inline(w *builder, s string) {
	r := []rune(s)
	open := map[string]int{} // marker → start
	for i := 0; i < len(r); {
		c := r[i]
		switch {
		case c == '\\' && i+1 < len(r):
			w.write(string(r[i+1]))
			i += 2
			continue
		case c == '`':
			if end := indexFrom(r, i+1, "`"); end > 0 {
				start := w.units
				w.write(string(r[i+1 : end]))
				w.add(Entity{Type: Code, Offset: start, Length: w.units - start})
				i = end + 1
				continue
			}
		case c == '[':
			if close := indexFrom(r, i+1, "]("); close > 0 {
				if end := indexFrom(r, close+2, ")"); end > 0 {
					url := string(r[close+2 : end])
					if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "tg://") || strings.HasPrefix(url, "mailto:") {
						start := w.units
						inline(w, string(r[i+1:close]))
						w.add(Entity{Type: Link, Offset: start, Length: w.units - start, URL: url})
						i = end + 1
						continue
					}
				}
			}
		}
		matched := false
		for _, m := range markers {
			mr := []rune(m.mark)
			if !hasAt(r, i, mr) {
				continue
			}
			if m.mark == "_" && i > 0 && i+1 < len(r) && isWord(r[i-1]) && isWord(r[i+1]) {
				break // snake_case
			}
			if start, isOpen := open[m.mark]; isOpen {
				w.add(Entity{Type: m.kind, Offset: start, Length: w.units - start})
				delete(open, m.mark)
				i += len(mr)
				matched = true
			} else if indexFrom(r, i+len(mr), m.mark) > i+len(mr) {
				open[m.mark] = w.units
				i += len(mr)
				matched = true
			}
			break
		}
		if matched {
			continue
		}
		w.write(string(c))
		i++
	}
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func hasAt(r []rune, i int, m []rune) bool {
	if i+len(m) > len(r) {
		return false
	}
	for k := range m {
		if r[i+k] != m[k] {
			return false
		}
	}
	return true
}

// indexFrom finds an unescaped sep in r at or after from, or -1.
func indexFrom(r []rune, from int, sep string) int {
	s := []rune(sep)
	for i := from; i < len(r); i++ {
		if r[i] == '\\' {
			i++
			continue
		}
		if hasAt(r, i, s) {
			return i
		}
	}
	return -1
}
