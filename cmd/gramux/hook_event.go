package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/i-Naji/gramux/internal/app"
)

type hookEvent struct {
	Event string          `json:"hook_event_name"`
	CWD   string          `json:"cwd"`
	Tool  string          `json:"tool_name"`
	Input json.RawMessage `json:"tool_input"`
}

type hookCard struct {
	body     string
	options  []string
	question string
}

const permissionEvent = "PermissionRequest"

// hookSecret finds what looks like a secret. A match withholds the entire
// payload, since quoting or nesting could expose the value in a part of it. It
// asks for a value, and not only for a name: "key := x" in a change is code.
var hookSecret = regexp.MustCompile(strings.Join([]string{
	// --token VALUE
	`(?i:--[\w-]*(?:password|passwd|token|secret|api[-_]?key)[\w-]*(?:\s+|=|\\?"))`,
	// -Password VALUE and $env:NAME = VALUE
	`(?i:(?:^|[\s"])-(?:\w*(?:password|passwd|token|secret|credential)|api[-_]?key)(?:\s+|:)\\?["']?[^\s"'$\\-])`,
	`(?i:\$env:\w*(?:key|token|secret|password|passwd)\w*\s*=\s*\\?["']?[^\s"'$\\])`,
	// NAME=value, but not NAME=$OTHER
	`\b[A-Z0-9_]*(?:KEY|TOKEN|SECRET|PASSWORD|PASSWD)[A-Z0-9_]*=\\?["']?[^\s"'$\\]`,
	// password: "value"
	`(?i:(?:password|passwd|secret|token|(?:api|access|private|auth)[-_]?key)\w*\\?["']?\s*(?:=|:=?|=>)\s*\\?["'][^\s"'$\\]{6,})`,
	// password: value
	`(?i:\b(?:password|passwd|secret|token|(?:api|access|private|auth)[-_]?key)\\?["']?\s*[:=]\s*[^\s"'=:$(){}\[\]<>,;\\]{8,})`,
	`(?i:authorization\\?["']?\s*:)`,
	// https://user:password@host
	`(?i:://[^/\s:@"']+:[^/\s@"'$]+@)`,
	`-----BEGIN [^-]*PRIVATE KEY-----`, `gmx_`, `tgs_`, `\bsk-\w`, `gh[pousr]_`, `github_pat_`, `AKIA[A-Z0-9]+`, `xox[a-z]-`,
}, "|"))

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
		granted = i == 0 && (v.Choice == app.HookAllow || v.Choice == app.HookApprove)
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
