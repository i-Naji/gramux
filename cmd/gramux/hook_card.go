package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/format"
)

func (e hookEvent) cards(client string) ([]hookCard, error) {
	name := map[string]string{"claude": "Claude", "codex": "Codex"}[client]
	folder := filepath.Base(filepath.Clean(e.CWD))
	esc := html.EscapeString
	head := func(icon, action, count string) string {
		return icon + " <b>" + name + " " + esc(action) + "</b>" + count + "\n📁 " + esc(folder) + "\n\n"
	}
	terminal := func(reason string) ([]hookCard, error) {
		return []hookCard{{body: head("🔐", "needs you in the terminal", "") + reason}}, nil
	}
	if hookSecret.MatchString(folder) || hookDisguise.MatchString(folder) || strings.ContainsAny(folder, "\r\n") || format.Units(folder) > 255 {
		folder = "(hidden)"
	}
	var input any
	d := json.NewDecoder(bytes.NewReader(e.Input))
	d.UseNumber()
	if err := d.Decode(&input); err != nil {
		return nil, errors.New("missing tool input")
	}
	fields, ok := input.(map[string]any)
	if !ok {
		fields = map[string]any{"input": input}
	}
	// Check decoded values too. A secret can be escaped in JSON or in a path
	// that will be shortened for display.
	raw, _ := json.Marshal(input)
	switch {
	case hookSecret.Match(e.Input) || hookSecret.Match(raw) || hookSecret.MatchString(e.CWD) || hookSecret.MatchString(e.Tool):
		return terminal("The request may hold a secret.")
	case hookDisguise.Match(e.Input) || hookDisguise.Match(raw) || hookDisguise.MatchString(e.CWD) || hookDisguise.MatchString(e.Tool) || strings.ContainsAny(e.Tool+e.CWD, "\r\n"):
		return terminal("Some characters change how the request reads.")
	}
	for _, key := range []string{"file_path", "notebook_path", "path", "cwd", "workdir"} {
		if path, ok := fields[key].(string); ok && filepath.IsAbs(path) {
			fields[key] = projectPath(e.CWD, path)
		}
	}
	claim := takeField(fields, "description")
	var cards []hookCard
	switch {
	case client == "claude" && e.Tool == "AskUserQuestion":
		qs, _ := fields["questions"].([]any)
		delete(fields, "questions")
		if len(qs) == 0 || len(qs) > 4 {
			return nil, errors.New("invalid questions")
		}
		seen := map[string]bool{}
		for i, v := range qs {
			q, _ := v.(map[string]any)
			question := takeField(q, "question")
			options, _ := q["options"].([]any)
			delete(q, "options")
			if multi, ok := q["multiSelect"].(bool); ok {
				if multi {
					return nil, errors.New("choose multiple answers in the terminal")
				}
				delete(q, "multiSelect")
			} else if _, exists := q["multiSelect"]; exists {
				return nil, errors.New("invalid question")
			}
			if strings.TrimSpace(question) == "" || seen[question] || len(options) == 0 || len(options) > 8 {
				return nil, errors.New("invalid question or options")
			}
			seen[question] = true
			count := ""
			if len(qs) > 1 {
				count = fmt.Sprintf(" · %d of %d", i+1, len(qs))
			}
			card := hookCard{body: head("❓", "asks", count), question: question}
			if header := takeField(q, "header"); header != "" {
				card.body += esc(header) + "\n"
			}
			card.body += "<b>" + esc(question) + "</b>"
			for j, v := range options {
				o, _ := v.(map[string]any)
				label := takeField(o, "label")
				if utf8.RuneCountInString(label) > 64 {
					return terminal("A choice is too long for a button.")
				}
				if strings.TrimSpace(label) == "" {
					return nil, errors.New("invalid option")
				}
				card.options = append(card.options, label)
				card.body += fmt.Sprintf("\n%d. %s", j+1, esc(label))
				if desc := takeField(o, "description"); desc != "" {
					card.body += ": " + esc(desc)
				}
				card.body += hookFields(o)
			}
			card.body += hookFields(q) + hookFields(fields) + hookClaim(claim) + "\n\nTap a choice, or reply to this message in your own words."
			cards = append(cards, card)
		}
	case client == "claude" && e.Tool == "ExitPlanMode":
		plan := takeField(fields, "plan")
		if strings.TrimSpace(plan) == "" {
			return nil, errors.New("missing plan")
		}
		if format.Units(plan) > 4096 {
			return terminal("The plan is too long for one message.")
		}
		cards = []hookCard{{body: head("📋", "has a plan", "") + hookPlan(plan) + hookFields(fields) + hookClaim(claim) + "\n\nApprove lets Claude start the plan. Its own settings decide which commands ask again.", options: []string{app.HookApprove, app.HookReject}}}
	default:
		action := "wants to use " + e.Tool
		body := ""
		switch e.Tool {
		case "Bash":
			command := takeField(fields, "command")
			if strings.TrimSpace(command) == "" {
				return nil, errors.New("missing command")
			}
			action, body = "wants to run a command", hookBlock(command)
		case "Edit", "Write", "NotebookEdit", "apply_patch":
			action = "wants to change a file"
			if all, ok := fields["replace_all"].(bool); ok && !all {
				delete(fields, "replace_all") // one place, as the change shows
			}
			for _, key := range []string{"file_path", "notebook_path", "path"} {
				if path := takeField(fields, key); path != "" {
					body = esc(projectPath(e.CWD, path)) + "\n"
					break
				}
			}
			if e.Tool == "apply_patch" {
				patch := takeField(fields, "command")
				if patch == "" {
					patch = takeField(fields, "patch")
				}
				if strings.TrimSpace(patch) == "" {
					return nil, errors.New("missing patch")
				}
				body += hookPatch(e.CWD, patch)
			} else {
				var lines []string
				for _, key := range []string{"old_string", "new_string", "content", "new_source"} {
					if _, ok := fields[key].(string); !ok {
						continue
					}
					sign := "+"
					if key == "old_string" {
						sign = "-"
					}
					for _, line := range strings.Split(takeField(fields, key), "\n") {
						lines = append(lines, sign+line)
					}
				}
				if len(lines) > 0 {
					body += hookBlock(strings.Join(lines, "\n"))
				}
			}
		case "WebFetch":
			action, body = "wants to open a web page", esc(takeField(fields, "url"))
		default:
			if rest, ok := strings.CutPrefix(e.Tool, "mcp__"); ok {
				if server, tool, ok := strings.Cut(rest, "__"); ok {
					action = "wants to use " + tool + " of " + server
				}
			}
		}
		body += hookFields(fields) + hookClaim(claim)
		cards = []hookCard{{body: head("🔐", action, "") + strings.TrimPrefix(body, "\n"), options: []string{app.HookAllow, app.HookDeny}}}
	}
	for _, card := range cards {
		plain, ents, err := format.Parse(format.HTML, card.body)
		switch {
		case err != nil:
			return nil, errors.New("cannot format question")
		case hookSecret.MatchString(plain):
			return terminal("The request may hold a secret.")
		case hookDisguise.MatchString(plain):
			return terminal("Some characters change how the request reads.")
		case format.Units(plain) > app.QuestionLimit || len(ents) > 100:
			return terminal("The request is too long for one message.")
		}
	}
	return cards, nil
}

func takeField(fields map[string]any, key string) string {
	v, ok := fields[key].(string)
	if ok {
		delete(fields, key)
	}
	return v
}

func projectPath(dir, path string) string {
	full := path
	if !filepath.IsAbs(path) {
		full = filepath.Join(dir, path)
	}
	rel, err := filepath.Rel(dir, full)
	if err == nil && filepath.IsLocal(rel) {
		return rel
	}
	return filepath.FromSlash(full)
}

func hookBlock(s string) string { return "<pre>" + html.EscapeString(s) + "</pre>" }

// Keep file operations visible even for a deletion with no diff lines.
func hookPatch(dir, patch string) string {
	var parts, diff []string
	flush := func() {
		if len(diff) > 0 {
			parts = append(parts, hookBlock(strings.Join(diff, "\n")))
			diff = nil
		}
	}
	for _, line := range strings.Split(strings.TrimSuffix(patch, "\n"), "\n") {
		if line == "*** Begin Patch" || line == "*** End Patch" {
			continue
		}
		op, path, _ := strings.Cut(line, ": ")
		switch op {
		case "*** Update File", "*** Add File", "*** Delete File", "*** Move to":
			if path != "" {
				flush()
				parts = append(parts, strings.TrimPrefix(op, "*** ")+": "+html.EscapeString(projectPath(dir, path)))
				continue
			}
		}
		diff = append(diff, line)
	}
	flush()
	if len(parts) == 0 {
		return hookBlock(patch)
	}
	return strings.Join(parts, "\n")
}

func hookClaim(s string) string {
	if s == "" {
		return ""
	}
	return hookValue("It says", s)
}

func hookFields(fields map[string]any) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		b.WriteString(hookValue(k, fields[k]))
	}
	return b.String()
}

func hookValue(key string, v any) string {
	prefix := "\n" + html.EscapeString(key) + ":"
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 0 {
			return prefix + " (empty object)"
		}
		return prefix + hookFields(x)
	case []any:
		if len(x) == 0 {
			return prefix + " (empty list)"
		}
		var b strings.Builder
		b.WriteString(prefix)
		for i, item := range x {
			b.WriteString(hookValue(fmt.Sprintf("  %d", i+1), item))
		}
		return b.String()
	case nil:
		return prefix + " null"
	}
	s := fmt.Sprint(v)
	if s == "" {
		return prefix + " (empty)"
	}
	if format.Units(s) > 64 || strings.ContainsAny(s, "\n\r") {
		return prefix + "\n" + hookBlock(s)
	}
	return prefix + " " + html.EscapeString(s)
}

// Render the supported Markdown as escaped HTML. Keep destinations visible
// and never hide part of a plan under a spoiler.
func hookPlan(plan string) string {
	// Telegram has no heading entity. Use bold for Markdown headings,
	// leaving shell comments inside code fences alone.
	lines := strings.Split(plan, "\n")
	fenced := false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
		} else if !fenced && strings.HasPrefix(line, "#") {
			mark, title, _ := strings.Cut(line, " ")
			if title != "" && len(mark) <= 6 && strings.Trim(mark, "#") == "" && !strings.Contains(title, "**") {
				lines[i] = "**" + title + "**"
			}
		}
	}
	plain, entities, _ := format.Parse(format.Markdown, strings.Join(lines, "\n"))
	tags := map[string]string{format.Bold: "b", format.Italic: "i", format.Underline: "u", format.Strike: "s", format.Code: "code", format.Pre: "pre", format.Blockquote: "blockquote"}
	open, close := map[int]string{}, map[int]string{}
	for _, e := range entities {
		end := e.Offset + e.Length
		if tag := tags[e.Type]; tag != "" {
			open[e.Offset] += "<" + tag + ">"
			close[end] = "</" + tag + ">" + close[end]
		} else if e.Type == format.Link {
			close[end] += " (" + html.EscapeString(e.URL) + ")"
		}
	}
	var b strings.Builder
	offset := 0
	for _, r := range plain {
		b.WriteString(close[offset] + open[offset] + html.EscapeString(string(r)))
		offset += utf16.RuneLen(r)
	}
	b.WriteString(close[offset])
	result := b.String()
	if strings.TrimSpace(plain) == "" {
		return html.EscapeString(plan)
	}
	if _, _, err := format.Parse(format.HTML, result); err != nil {
		return html.EscapeString(plan)
	}
	return result
}
