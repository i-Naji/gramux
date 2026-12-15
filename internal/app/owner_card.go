package app

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/format"
)

const (
	HookAllow   = "✅ Allow once"
	HookDeny    = "❌ Deny"
	HookApprove = "✅ Approve"
	HookReject  = "❌ Reject"
	// Leave room to replace the heading with an answer, including a full
	// 64-character button label made of supplementary Unicode characters.
	QuestionLimit = maxBotText - 180
)

func questionButtons(options []string) ([][]engine.OutButton, error) {
	var rows [][]engine.OutButton
	for i, o := range options {
		if strings.TrimSpace(o) == "" || len([]rune(o)) > maxButtonText {
			return nil, bad("options", "each is 1 to %d characters", maxButtonText)
		}
		b := engine.OutButton{Text: o, Data: botstore.QuestionPrefix + strconv.Itoa(i)}
		if n := len(rows); n > 0 && len(rows[n-1]) == 1 && units(rows[n-1][0].Text) <= 14 && units(o) <= 14 {
			rows[n-1] = append(rows[n-1], b)
		} else {
			rows = append(rows, []engine.OutButton{b})
		}
	}
	return rows, nil
}

// Headings are constructed separately so changing them never changes
// entity offsets within the body.
func headed(icon, title, suffix string, body format.Part) format.Part {
	prefix := icon + " " + title + suffix + "\n"
	ents := []format.Entity{{Type: format.Bold, Offset: units(icon + " "), Length: units(title)}}
	shift := units(prefix)
	for _, e := range body.Entities {
		e.Offset += shift
		ents = append(ents, e)
	}
	return format.Part{Text: prefix + body.Text, Entities: ents, Length: shift + units(body.Text)}
}

type ownerCard struct {
	Client string
	Caller string
	Body   format.Part
}

// A hook has already supplied a formatted heading and a folder. Recognize
// that layout for display only. Decisions are made by the hook process. Only an
// access that can do nothing but ask is a hook: the question of any other agent
// carries its name, so that it cannot pass for a permission prompt.
func prepareQuestion(p *format.Part, in OwnerMessage, caller string, hook bool) string {
	card := ownerCard{Body: *p}
	line, rest, _ := strings.Cut(p.Text, "\n")
	if hook && in.Format == format.HTML && strings.HasPrefix(rest, "📁 ") {
		words := strings.Fields(line)
		if len(words) >= 3 && (words[0] == "❓" || words[0] == "🔐" || words[0] == "📋") && (words[1] == "Claude" || words[1] == "Codex") {
			card.Client = words[1]
			card.Body = format.Part{Text: rest}
			shift := units(line) + 1
			for _, e := range p.Entities {
				if e.Offset >= shift {
					e.Offset -= shift
					card.Body.Entities = append(card.Body.Entities, e)
				}
			}
		}
	}
	if card.Client == "" {
		card.Caller = caller
		if len(card.Body.Entities) == 0 {
			card.Body.Entities = []format.Entity{{Type: format.Bold, Length: units(p.Text)}}
		}
		choice := 0
		for _, row := range in.Buttons {
			for _, b := range row {
				choice++
				card.Body.Text += "\n" + strconv.Itoa(choice) + ". " + b.Text
			}
		}
		switch {
		case in.buttonsOnly:
			card.Body.Text += "\n\nPress a button to answer."
		case len(in.Buttons) > 0:
			card.Body.Text += "\n\nTap a choice, or reply to this message in your own words."
		default:
			card.Body.Text += "\n\nReply to this message."
		}
		*p = headed("❓", caller+" asks", "\n", card.Body)
	}
	raw, _ := json.Marshal(card)
	return string(raw)
}

func (card ownerCard) ended(q botstore.Question) format.Part {
	icon, title, suffix := "⏹", "Cancelled", ""
	switch q.State {
	case "answered":
		answer := q.Choice
		if answer == "" {
			answer = q.Text
		}
		icon, title = "💬", "Answered: "+short(answer, 64)
		if card.Client != "" && q.ButtonsOnly {
			switch q.Choice {
			case HookAllow:
				icon, title = "✅", "Allowed"
			case HookDeny:
				icon, title = "❌", "Denied"
			case HookApprove:
				icon, title = "✅", "Approved"
			case HookReject:
				icon, title = "❌", "Rejected"
			}
		}
		suffix = " " + q.At.Local().Format("15:04")
		if card.Client != "" {
			suffix += " · " + card.Client
		} else if card.Caller != "" {
			suffix += " · " + card.Caller
		}
	case "expired":
		icon, title = "⌛", "Not answered"
		if card.Client != "" {
			suffix = ". Look at " + card.Client + " in the terminal"
		}
	}
	if card.Client == "" {
		suffix += "\n"
	}
	// How to answer is of no use any more. It is the end of the text, so no
	// formatting moves.
	for _, hint := range []string{"Tap a choice, or reply to this message in your own words.", "Press a button to answer.", "Reply to this message."} {
		card.Body.Text = strings.TrimSuffix(card.Body.Text, "\n\n"+hint)
	}
	return headed(icon, title, suffix, card.Body)
}
