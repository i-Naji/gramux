package format

import (
	"fmt"
	"strconv"
	"strings"
)

// htmlTags are the tags Telegram's HTML takes, by the entity they make.
var htmlTags = map[string]string{
	"b": Bold, "strong": Bold, "i": Italic, "em": Italic, "u": Underline, "ins": Underline,
	"s": Strike, "strike": Strike, "del": Strike, "code": Code, "pre": Pre, "a": Link,
	"blockquote": Blockquote, "tg-spoiler": Spoiler, "span": Spoiler,
}

// parseHTML reads Telegram's HTML: b, strong, i, em, u, ins, s, strike, del,
// code, pre (with <code class="language-x"> for a language), a href,
// blockquote, tg-spoiler or span class="tg-spoiler", and br. Text keeps its
// own line breaks. Any other tag is refused, so nothing is lost silently.
func parseHTML(text string) (string, []Entity, error) {
	w := &builder{}
	type opened struct {
		tag   string
		start int
		url   string
		lang  string
	}
	var stack []opened
	for i := 0; i < len(text); {
		switch text[i] {
		case '<':
			end := strings.IndexByte(text[i:], '>')
			if end < 0 {
				return "", nil, fmt.Errorf("format: a < is not closed by >; write &lt; for a literal <")
			}
			raw := text[i+1 : i+end]
			i += end + 1
			if name, closing := strings.CutPrefix(raw, "/"); closing {
				name = strings.ToLower(strings.TrimSpace(name))
				if len(stack) == 0 || stack[len(stack)-1].tag != name {
					return "", nil, fmt.Errorf("format: </%s> does not close the last opened tag", name)
				}
				o := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				kind := htmlTags[o.tag]
				switch {
				case o.tag == "code" && len(stack) > 0 && stack[len(stack)-1].tag == "pre":
					// <pre><code class="language-x">: the language goes to pre.
					stack[len(stack)-1].lang = o.lang
					continue
				case kind == Pre:
					w.add(Entity{Type: Pre, Offset: o.start, Length: w.units - o.start, Language: o.lang})
				case kind == Link:
					w.add(Entity{Type: Link, Offset: o.start, Length: w.units - o.start, URL: o.url})
				default:
					w.add(Entity{Type: kind, Offset: o.start, Length: w.units - o.start})
				}
				continue
			}
			name, attrs, _ := strings.Cut(strings.TrimSuffix(strings.TrimSpace(raw), "/"), " ")
			name = strings.ToLower(name)
			if name == "br" {
				w.write("\n")
				continue
			}
			if _, ok := htmlTags[name]; !ok {
				return "", nil, fmt.Errorf("format: <%s> is not a tag Telegram formats; use b, i, u, s, code, pre, a, blockquote or tg-spoiler", name)
			}
			o := opened{tag: name, start: w.units}
			switch name {
			case "a":
				o.url = attr(attrs, "href")
				if o.url == "" {
					return "", nil, fmt.Errorf("format: <a> needs href")
				}
			case "code":
				o.lang = strings.TrimPrefix(attr(attrs, "class"), "language-")
			case "span":
				if attr(attrs, "class") != "tg-spoiler" {
					return "", nil, fmt.Errorf("format: <span> is only for class=\"tg-spoiler\"")
				}
			}
			stack = append(stack, o)
		case '&':
			end := strings.IndexByte(text[i:], ';')
			if end < 0 || end > 10 {
				w.write("&")
				i++
				continue
			}
			ent := text[i+1 : i+end]
			i += end + 1
			switch {
			case ent == "lt":
				w.write("<")
			case ent == "gt":
				w.write(">")
			case ent == "amp":
				w.write("&")
			case ent == "quot":
				w.write(`"`)
			case strings.HasPrefix(ent, "#x"):
				n, err := strconv.ParseInt(ent[2:], 16, 32)
				if err != nil {
					return "", nil, fmt.Errorf("format: &%s; is not a character", ent)
				}
				w.write(string(rune(n)))
			case strings.HasPrefix(ent, "#"):
				n, err := strconv.Atoi(ent[1:])
				if err != nil {
					return "", nil, fmt.Errorf("format: &%s; is not a character", ent)
				}
				w.write(string(rune(n)))
			default:
				return "", nil, fmt.Errorf("format: &%s; is not an entity Telegram takes; use &lt; &gt; &amp; &quot;", ent)
			}
		default:
			j := i
			for j < len(text) && text[j] != '<' && text[j] != '&' {
				j++
			}
			w.write(text[i:j])
			i = j
		}
	}
	if len(stack) > 0 {
		return "", nil, fmt.Errorf("%w: <%s>", errUnclosed, stack[len(stack)-1].tag)
	}
	plain, ents := w.done()
	return plain, ents, nil
}

// attr finds name="value" (or single quotes) in a tag's attributes.
func attr(attrs, name string) string {
	for _, q := range []string{`"`, `'`} {
		key := name + "=" + q
		if i := strings.Index(attrs, key); i >= 0 {
			rest := attrs[i+len(key):]
			if j := strings.Index(rest, q); j >= 0 {
				return rest[:j]
			}
		}
	}
	return ""
}
