package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/format"
)

type hookEvent struct {
	Event string          `json:"hook_event_name"`
	CWD   string          `json:"cwd"`
	Tool  string          `json:"tool_name"`
	Input json.RawMessage `json:"tool_input"`
}

type hookQuestion struct {
	Question    string
	Header      string
	Options     []struct{ Label, Description string }
	MultiSelect bool
}

type hookCard struct {
	body     string
	options  []string
	question string
}

const permissionEvent = "PermissionRequest"

// A match withholds the entire payload, including option labels. Quoting a
// value or embedding it in a tool's JSON must not expose it in the fallback.
var hookSecret = regexp.MustCompile(`(?i)--[\w-]*(password|token|secret|api[-_]?key)(\s|=|")|[\w-]*(key|token|secret|password)[\w-]*"?\s*[:=]|authorization"?\s*:|-----BEGIN [^-]*PRIVATE KEY-----|gmx_|\bsk-|ghp_|github_pat_|AKIA[A-Z0-9]+|xox[a-z]-`)

func (e hookEvent) cards(client string) ([]hookCard, error) {
	esc := html.EscapeString
	dir := filepath.Clean(e.CWD)
	project := filepath.Join(filepath.Base(filepath.Dir(dir)), filepath.Base(dir))
	head := "🖥 " + client + " · " + esc(project) + " · <b>" + esc(e.Tool) + "</b>\n"
	var cards []hookCard
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(e.Input, &fields)
	var text string
	switch {
	case client == "claude" && e.Tool == "AskUserQuestion":
		var qs []hookQuestion
		if json.Unmarshal(fields["questions"], &qs) != nil || len(qs) == 0 || len(qs) > 4 {
			return nil, errors.New("invalid questions")
		}
		seen := map[string]bool{}
		for _, q := range qs {
			if q.MultiSelect {
				return nil, errors.New("choose multiple answers in the terminal")
			}
			if q.Question == "" || seen[q.Question] || len(q.Options) == 0 || len(q.Options) > 8 {
				return nil, errors.New("invalid question or options")
			}
			seen[q.Question] = true
			card := hookCard{body: head + esc(q.Header) + "\n" + esc(q.Question), question: q.Question}
			for _, o := range q.Options {
				if utf8.RuneCountInString(o.Label) > 64 {
					return []hookCard{{body: "🖥 " + client + " · Choice too long for a button. Answer in the terminal."}}, nil
				}
				if strings.TrimSpace(o.Label) == "" {
					return nil, errors.New("invalid option")
				}
				card.options = append(card.options, o.Label)
				card.body += "\n<b>" + esc(o.Label) + "</b> — " + esc(o.Description)
			}
			card.body += "\n\nChoose a button or reply with your own words."
			cards = append(cards, card)
		}
	case client == "claude" && e.Tool == "ExitPlanMode":
		if json.Unmarshal(fields["plan"], &text) != nil || strings.TrimSpace(text) == "" {
			return nil, errors.New("missing plan")
		}
		cards = []hookCard{{body: head + esc(text) + "\n\nApprove this plan?", options: []string{"Approve", "Reject"}}}
	default:
		var body string
		if e.Tool == "Bash" || client == "codex" && e.Tool == "apply_patch" {
			if json.Unmarshal(fields["command"], &text) != nil || strings.TrimSpace(text) == "" {
				return nil, errors.New("missing command or patch")
			}
			body = "<pre>" + esc(text) + "</pre>\n"
			delete(fields, "command")
		}
		if body == "" || len(fields) > 0 {
			var input any
			decoder := json.NewDecoder(bytes.NewReader(e.Input))
			decoder.UseNumber()
			if err := decoder.Decode(&input); err != nil {
				return nil, errors.New("missing tool input")
			}
			if body != "" {
				input = fields
			}
			var raw bytes.Buffer
			encoder := json.NewEncoder(&raw)
			encoder.SetEscapeHTML(false)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(input); err != nil {
				return nil, err
			}
			body += "<pre>" + esc(strings.TrimSuffix(raw.String(), "\n")) + "</pre>\n"
		}
		cards = []hookCard{{body: head + body + "\nAllow this once?", options: []string{"Allow once", "Deny"}}}
	}
	// Check all questions before exposing the first one.
	for _, card := range cards {
		plain, _, err := format.Parse(format.HTML, card.body)
		if err != nil {
			return nil, errors.New("cannot format question")
		}
		reason := ""
		switch {
		case hookSecret.MatchString(plain) || hookSecret.Match(e.Input):
			reason = "Possible secret hidden."
		case hookDisguise.MatchString(plain) || hookDisguise.Match(e.Input):
			reason = "It has hidden characters that change how it reads."
		case format.Units(plain) > 4096:
			reason = "Too long for one message."
		}
		if reason != "" {
			return []hookCard{{body: "🖥 " + client + " · " + reason + " Answer in the terminal."}}, nil
		}
	}
	return cards, nil
}

// hookDisguise are characters that make a text read in another order than it
// runs.
var hookDisguise = regexp.MustCompile(`[\x{202A}-\x{202E}\x{2066}-\x{2069}]|(?i)\\u(202[a-e]|206[6-9])`)

type hookAsk func(context.Context, hookCard) (app.AskView, error)

func decideHook(ctx context.Context, client string, e hookEvent, ask hookAsk) ([]byte, error) {
	if (client != "claude" && client != "codex") || e.Event != permissionEvent || strings.TrimSpace(e.Tool) == "" || strings.TrimSpace(e.CWD) == "" || len(e.Input) == 0 || string(e.Input) == "null" {
		return nil, errors.New("unsupported event")
	}
	cards, err := e.cards(client)
	if err != nil {
		return nil, err
	}
	answers := map[string]string{}
	granted := false
	for _, card := range cards {
		v, err := ask(ctx, card)
		if err != nil {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if len(card.options) == 0 {
			return nil, nil
		}
		if v.State != "answered" || v.AskID <= 0 {
			return nil, errors.New("no answer")
		}
		if v.Index == nil {
			if card.question == "" || strings.TrimSpace(v.Text) == "" || v.Choice != "" {
				return nil, errors.New("expected a button press")
			}
			answers[card.question] = v.Text
			continue
		}
		i := *v.Index
		if i < 0 || i >= len(card.options) || card.options[i] != v.Choice || v.Text != "" {
			return nil, errors.New("unexpected button")
		}
		if card.question != "" {
			answers[card.question] = v.Choice
			continue
		}
		granted = i == 0 && (v.Choice == "Allow once" || v.Choice == "Approve")
	}
	// Only an explicit approval or a completed interactive answer can reach allow.
	decision := map[string]any{"behavior": "deny", "message": "The owner denied this on Telegram."}
	if granted || len(answers) > 0 {
		decision = map[string]any{"behavior": "allow"}
	}
	if client == "codex" {
		return codexDecision(decision)
	}
	return claudeDecision(e, decision, answers, granted)
}

func codexDecision(d map[string]any) ([]byte, error) {
	return json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": permissionEvent, "decision": d}})
}

func claudeDecision(e hookEvent, d map[string]any, answers map[string]string, granted bool) ([]byte, error) {
	if len(answers) > 0 || granted && e.Tool == "ExitPlanMode" {
		var input map[string]json.RawMessage
		if err := json.Unmarshal(e.Input, &input); err != nil {
			return nil, fmt.Errorf("invalid interaction: %w", err)
		}
		if len(answers) > 0 {
			input["answers"], _ = json.Marshal(answers)
		}
		d["updatedInput"] = input
	}
	return json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": permissionEvent, "decision": d}})
}
