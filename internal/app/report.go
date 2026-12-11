package app

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/norm"
)

// Research status of a result. Delivery is tracked separately.
const (
	Complete   = "complete"    // every source was read through the window
	Partial    = "partial"     // some coverage is missing; Coverage says which
	NoCoverage = "no_coverage" // no source could be read at all
	Missing    = "missing"     // one source that was not read
)

// Finding is one post that qualified, with the link the engine gave for it.
type Finding struct {
	Ref       string    `json:"ref"`
	Source    string    `json:"source"`
	Peer      string    `json:"peer"`
	MessageID int       `json:"message_id"`
	Date      time.Time `json:"date"`
	Excerpt   string    `json:"excerpt,omitempty"`
	Author    string    `json:"author,omitempty"`
	// Link comes from Telegram through the engine. It is empty when the
	// engine could not give one; the service never builds a link itself.
	Link string `json:"link,omitempty"`
	// Public is false for a post only members of its channel can open.
	Public bool `json:"public"`
	// ForwardedIn lists copies of this post found in other sources. They
	// repeat it and are not counted as separate findings.
	ForwardedIn []string `json:"forwarded_in,omitempty"`
}

// Coverage says what was read from one source and why not more.
type Coverage struct {
	Source  string `json:"source"`
	Status  string `json:"status"` // complete, partial or missing
	Reason  string `json:"reason,omitempty"`
	Join    string `json:"join,omitempty"`
	Pages   int    `json:"history_pages"`
	Records int    `json:"records_read"`
}

// Result is the deterministic report of a job. It lists what matched and
// what was read; it draws no conclusions.
type Result struct {
	Version     int        `json:"version"`
	JobID       string     `json:"job_id"`
	Status      string     `json:"status"`
	Question    string     `json:"question,omitempty"`
	Terms       []string   `json:"terms,omitempty"`
	Start       time.Time  `json:"start"`
	End         time.Time  `json:"end"`
	Findings    []Finding  `json:"findings"`
	Dropped     int        `json:"findings_dropped,omitempty"` // older findings beyond the limit
	Coverage    []Coverage `json:"coverage"`
	GeneratedAt time.Time  `json:"generated_at"`
}

// record is a post read for a job, before any is chosen.
type record struct {
	msg    engine.Message
	source string
	link   string
	linked bool
}

func matches(text string, terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	for _, t := range terms {
		if norm.Contains(text, t) {
			return true
		}
	}
	return false
}

func excerpt(text string, limit int) string {
	r := []rune(text)
	if len(r) <= limit {
		return text
	}
	return string(r[:limit]) + "…"
}

// findings picks the posts inside the window that match, folds forwarded
// copies into their originals and keeps the newest when there are too many.
func findings(req Request, recs []record, l Limits) (out []Finding, dropped int) {
	in := map[string]record{}
	for _, r := range recs {
		m := r.msg
		if m.Date.Before(req.Start) || !m.Date.Before(req.End) || !matches(m.Text, req.Terms) {
			continue
		}
		in[m.Ref.String()] = r
	}
	copies := map[string][]string{}
	for ref, r := range in {
		// A forward of a post we also hold says the same thing again.
		if f := r.msg.Forward; f != nil {
			if _, held := in[f.String()]; held {
				copies[f.String()] = append(copies[f.String()], ref)
				continue
			}
		}
		m := r.msg
		out = append(out, Finding{
			Ref: ref, Source: r.source, Peer: m.Ref.Peer, MessageID: m.Ref.ID, Date: m.Date.UTC(),
			Excerpt: excerpt(m.Text, l.ExcerptRunes), Author: m.Author, Link: r.link, Public: m.Public,
		})
	}
	for i := range out {
		c := copies[out[i].Ref]
		sort.Strings(c)
		out[i].ForwardedIn = c
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Date.Equal(out[j].Date) {
			return out[i].Date.Before(out[j].Date)
		}
		return out[i].Ref < out[j].Ref
	})
	if len(out) > l.MaxFindings {
		dropped = len(out) - l.MaxFindings
		out = out[dropped:]
	}
	return out, dropped
}

func overall(cov []Coverage) string {
	read, complete := 0, 0
	for _, c := range cov {
		if c.Status != Missing {
			read++
		}
		if c.Status == Complete {
			complete++
		}
	}
	switch {
	case read == 0:
		return NoCoverage
	case complete == len(cov):
		return Complete
	}
	return Partial
}

func units(s string) int { return len(utf16.Encode([]rune(s))) }

func words(s string) string { return strings.ReplaceAll(s, "_", " ") }

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// Render writes a result as plain text messages of at most limit UTF-16
// units each. Post text is quoted as found; nothing in it is interpreted.
func Render(r *Result, limit int) []string {
	read := 0
	for _, c := range r.Coverage {
		if c.Status != Missing {
			read++
		}
	}
	var head strings.Builder
	fmt.Fprintf(&head, "Research result · job %s\n", r.JobID[:min(8, len(r.JobID))])
	if r.Question != "" {
		fmt.Fprintf(&head, "%s\n", r.Question)
	}
	fmt.Fprintf(&head, "Window: %s to %s\n", stamp(r.Start), stamp(r.End))
	if len(r.Terms) > 0 {
		fmt.Fprintf(&head, "Terms: %s\n", strings.Join(r.Terms, ", "))
	}
	fmt.Fprintf(&head, "Status: %s · %d findings · %d of %d sources read", words(r.Status), len(r.Findings), read, len(r.Coverage))
	blocks := []string{head.String()}

	if len(r.Findings) == 0 {
		if read == 0 {
			blocks = append(blocks, "No source could be read, so nothing is known about what was posted.")
		} else {
			blocks = append(blocks, "No post matched in the sources that were read.")
		}
	}
	if r.Dropped > 0 {
		blocks = append(blocks, fmt.Sprintf("%d older findings are not shown.", r.Dropped))
	}
	for i, f := range r.Findings {
		var b strings.Builder
		fmt.Fprintf(&b, "%d. %s · %s\n%s\n", i+1, stamp(f.Date), f.Source, f.Excerpt)
		if f.Link != "" {
			b.WriteString(f.Link)
		} else {
			b.WriteString("(no link available)")
		}
		if len(f.ForwardedIn) > 0 {
			fmt.Fprintf(&b, "\nAlso forwarded in: %s", strings.Join(f.ForwardedIn, ", "))
		}
		blocks = append(blocks, b.String())
	}

	var cov strings.Builder
	cov.WriteString("Coverage")
	for _, c := range r.Coverage {
		fmt.Fprintf(&cov, "\n- %s: %s", c.Source, c.Status)
		if c.Reason != "" {
			fmt.Fprintf(&cov, ": %s", words(c.Reason))
		}
		var notes []string
		if c.Join != "" {
			notes = append(notes, words(c.Join))
		}
		if c.Pages > 0 {
			notes = append(notes, fmt.Sprintf("%d history pages, %d posts read", c.Pages, c.Records))
		}
		if len(notes) > 0 {
			fmt.Fprintf(&cov, " (%s)", strings.Join(notes, "; "))
		}
	}
	blocks = append(blocks, cov.String())
	return pack(blocks, limit)
}

// pack joins blocks into messages no longer than limit units, splitting a
// block only when it cannot fit in a message by itself. With more than one
// message each starts with its position.
func pack(blocks []string, limit int) []string {
	const label = 16 // room for "part 12/34\n"
	room := limit
	if total := units(strings.Join(blocks, "\n\n")); total > limit {
		room = limit - label
	}
	var parts []string
	cur := ""
	flush := func() {
		if cur != "" {
			parts = append(parts, cur)
			cur = ""
		}
	}
	for _, b := range blocks {
		for units(b) > room {
			flush()
			used, cut := 0, 0
			for i, r := range b {
				n := 1
				if r > 0xFFFF {
					n = 2
				}
				if used+n > room {
					break
				}
				used, cut = used+n, i+len(string(r))
			}
			parts = append(parts, b[:cut])
			b = b[cut:]
		}
		switch {
		case cur == "":
			cur = b
		case units(cur)+2+units(b) <= room:
			cur += "\n\n" + b
		default:
			flush()
			cur = b
		}
	}
	flush()
	if len(parts) > 1 {
		for i := range parts {
			parts[i] = fmt.Sprintf("part %d/%d\n%s", i+1, len(parts), parts[i])
		}
	}
	return parts
}
