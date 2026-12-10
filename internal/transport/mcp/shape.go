package mcpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/app"
)

// outputArgs choose how a tool that returns messages writes them.
type outputArgs struct {
	Format  string   `json:"format,omitempty" jsonschema:"compact: a line per message"`
	TextMax int      `json:"text_max,omitempty" jsonschema:"cut texts to this length"`
	Fields  []string `json:"fields,omitempty" jsonschema:"message fields to keep"`
}

func (o outputArgs) output() outputArgs { return o }

// shaper is a tool input that carries outputArgs.
type shaper interface{ output() outputArgs }

// messageFields are the fields a full message may be cut down to.
var messageFields = []string{"id", "date", "edited", "out", "text", "from", "from_id", "from_username", "mentions_me",
	"media", "buttons", "keyboard", "reply_to", "reply_preview", "poll", "chat", "chat_title", "link"}

// maxTextMax bounds text_max.
const maxTextMax = 100000

func (o outputArgs) check() error {
	switch o.Format {
	case "", "full", "compact":
	default:
		return &app.InputError{Field: "format", Problem: "is compact or full"}
	}
	if o.TextMax < 0 || o.TextMax > maxTextMax {
		return &app.InputError{Field: "text_max", Problem: fmt.Sprintf("is 0 for no limit, or up to %d", maxTextMax)}
	}
	if len(o.Fields) > 0 && o.Format == "compact" {
		return &app.InputError{Field: "fields", Problem: "goes with the full format"}
	}
	for _, f := range o.Fields {
		if !slices.Contains(messageFields, f) {
			return &app.InputError{Field: "fields", Problem: "can be " + strings.Join(messageFields, ", ")}
		}
	}
	return nil
}

// shape rewrites the message lists of a result: compact lines, cut texts or
// chosen fields. A result without message lists is left as it is.
func (o outputArgs) shape(v any) (any, error) {
	if o.Format != "compact" && o.TextMax == 0 && len(o.Fields) == 0 {
		return v, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	senders := map[string]map[string]string{}
	root = o.walk(root, senders)
	if m, ok := root.(map[string]any); ok && o.Format == "compact" && len(senders) > 0 {
		m["senders"] = senders
	}
	return root, nil
}

func (o outputArgs) walk(node any, senders map[string]map[string]string) any {
	switch v := node.(type) {
	case map[string]any:
		for k, child := range v {
			list, isList := child.([]any)
			if isList && (k == "messages" || k == "mentioned_in") && messagesOnly(list) {
				v[k] = o.messages(list, senders)
				continue
			}
			v[k] = o.walk(child, senders)
		}
	case []any:
		for i, child := range v {
			v[i] = o.walk(child, senders)
		}
	}
	return node
}

func messagesOnly(list []any) bool {
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok || m["id"] == nil {
			return false
		}
	}
	return true
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func (o outputArgs) cut(text string) string {
	if o.TextMax > 0 {
		if r := []rune(text); len(r) > o.TextMax {
			return string(r[:o.TextMax]) + "…"
		}
	}
	return text
}

func (o outputArgs) messages(list []any, senders map[string]map[string]string) any {
	if o.Format != "compact" {
		for _, item := range list {
			m := item.(map[string]any)
			if t := str(m, "text"); t != "" {
				m["text"] = o.cut(t)
			}
			if len(o.Fields) > 0 {
				for k := range m {
					if k != "id" && !slices.Contains(o.Fields, k) {
						delete(m, k)
					}
				}
			}
		}
		return list
	}
	labels := senderLabels(list, senders)
	out := make([]string, 0, len(list))
	lastDay := ""
	for i := 0; i < len(list); i++ {
		m := list[i].(map[string]any)
		who := labels[i]
		// A run of media without text from one sender becomes one line.
		run := 1
		if str(m, "text") == "" && str(m, "media") != "" && m["reply_to"] == nil {
			for j := i + 1; j < len(list); j++ {
				n := list[j].(map[string]any)
				if labels[j] != who || str(n, "text") != "" || str(n, "media") == "" || n["reply_to"] != nil || str(n, "chat") != str(m, "chat") {
					break
				}
				run++
			}
		}
		var b strings.Builder
		b.WriteString(fmt.Sprint(m["id"]))
		if run > 1 {
			fmt.Fprintf(&b, "..%v", list[i+run-1].(map[string]any)["id"])
		}
		if t, err := time.Parse(time.RFC3339, str(m, "date")); err == nil {
			day := t.UTC().Format("2006-01-02")
			if day != lastDay {
				b.WriteString(" " + day)
				lastDay = day
			}
			b.WriteString(" " + t.UTC().Format("15:04"))
		}
		if c := str(m, "chat"); c != "" {
			title := str(m, "chat_title")
			if title == "" {
				title = c
			}
			fmt.Fprintf(&b, " [%s]", title)
		}
		b.WriteString(" " + who + ":")
		if run > 1 {
			fmt.Fprintf(&b, " [%s ×%d]", mediaRun(list[i:i+run]), run)
		} else {
			if t := str(m, "text"); t != "" {
				b.WriteString(" " + strings.Join(strings.Fields(o.cut(t)), " "))
			}
			if media := str(m, "media"); media != "" {
				b.WriteString(" [" + media + "]")
			}
			if r := m["reply_to"]; r != nil {
				fmt.Fprintf(&b, " ↩%v", r)
				if p := str(m, "reply_preview"); p != "" {
					fmt.Fprintf(&b, " %q", p)
				}
			}
			if m["mentions_me"] == true {
				b.WriteString(" @me")
			}
			if str(m, "edited") != "" {
				b.WriteString(" (edited)")
			}
			if _, ok := m["buttons"]; ok {
				b.WriteString(" [buttons]")
			}
			if l := str(m, "link"); l != "" {
				b.WriteString(" " + l)
			}
		}
		out = append(out, b.String())
		i += run - 1
	}
	return out
}

func mediaRun(list []any) string {
	kinds := []string{}
	for _, item := range list {
		k := str(item.(map[string]any), "media")
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	return strings.Join(kinds, "/")
}

// senderLabels names each message's sender for its line, and records in
// senders who each name is. A name two senders share is told apart by
// username or id.
func senderLabels(list []any, senders map[string]map[string]string) []string {
	ids := map[string][]string{} // name → ids
	for _, item := range list {
		m := item.(map[string]any)
		if m["out"] == true {
			continue
		}
		name, id := str(m, "from"), str(m, "from_id")
		if !slices.Contains(ids[name], id) {
			ids[name] = append(ids[name], id)
		}
	}
	labels := make([]string, len(list))
	for i, item := range list {
		m := item.(map[string]any)
		if m["out"] == true {
			labels[i] = "me"
			continue
		}
		name, id, user := str(m, "from"), str(m, "from_id"), str(m, "from_username")
		label := name
		if label == "" {
			label = id
		}
		if label == "" {
			label = "?"
		}
		if len(ids[name]) > 1 && name != "" {
			if user != "" {
				label = name + " @" + user
			} else if id != "" {
				label = name + " " + id
			}
		}
		labels[i] = label
		if id != "" {
			entry := map[string]string{"id": id}
			if user != "" {
				entry["username"] = "@" + user
			}
			senders[label] = entry
		}
	}
	return labels
}

// windowArgs bound a read or a search in time.
type windowArgs struct {
	Since string `json:"since,omitempty" jsonschema:"from: a date, RFC 3339, or 48h, 7d back"`
	Until string `json:"until,omitempty" jsonschema:"before, like since"`
}

func (w windowArgs) window(svc *app.Service) (since, until time.Time, err error) {
	now := time.Now()
	if svc.Now != nil {
		now = svc.Now()
	}
	if since, err = app.ParseWhen("since", w.Since, now); err != nil {
		return
	}
	until, err = app.ParseWhen("until", w.Until, now)
	return
}
