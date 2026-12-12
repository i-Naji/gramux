package app

import (
	"encoding/json"

	"github.com/i-Naji/gramux/internal/actions"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/format"
)

// message is one message of a text, whole as it goes out. The journal keeps
// them all before the first is sent, so that a later try sends the same,
// also when a newer build would cut the text in other places.
type message struct {
	Text    string             `json:"text"`
	Options engine.SendOptions `json:"options"`
}

// messages are the parts of a text with what goes with each: the first answers
// the message replied to, and the last carries the buttons.
func messages(parts []format.Part, o engine.SendOptions, buttons [][]engine.OutButton) []message {
	out := make([]message, len(parts))
	for i, p := range parts {
		m := message{p.Text, o}
		m.Options.Entities = p.Entities
		if i > 0 {
			m.Options.ReplyTo = 0
		}
		if i == len(parts)-1 {
			m.Options.Buttons = buttons
		}
		out[i] = m
	}
	return out
}

// bodies are messages as the journal keeps them.
func bodies(texts []message) []actions.Part {
	var out []actions.Part
	for _, m := range texts {
		raw, err := json.Marshal(m)
		if err != nil {
			panic(err) // a checked text is plain data
		}
		out = append(out, actions.Part{Body: raw})
	}
	return out
}
