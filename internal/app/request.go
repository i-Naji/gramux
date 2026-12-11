// Package app holds the service's use cases. HTTP and MCP both call it, and
// it reaches Telegram only through engine.Engine.
package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Where a result goes.
const (
	// SavedMessages delivers to the Saved Messages of the account the job
	// runs on. It is the only Telegram destination: a result is never sent
	// to a chat named anywhere else.
	SavedMessages = "saved_messages"
	// Pull sends nothing. The result is read through the API.
	Pull = "none"
)

// Request is the owner's bounded question. Sources is the whole scope:
// nothing found in a message can add to it.
type Request struct {
	Account  string   `json:"account"`
	Question string   `json:"question,omitempty"`
	Sources  []string `json:"sources"`
	// Terms selects posts: one that contains any term qualifies. With no
	// terms every post in the window qualifies.
	Terms []string  `json:"terms,omitempty"`
	Start time.Time `json:"start"` // inclusive
	End   time.Time `json:"end"`   // exclusive
	// Join allows the job to join, or ask to join, a source the account is
	// not a member of.
	Join              bool   `json:"join,omitempty"`
	DeliverTo         string `json:"deliver_to,omitempty"`
	MaxPagesPerSource int    `json:"max_pages_per_source,omitempty"`
	DeadlineSeconds   int    `json:"deadline_seconds,omitempty"`
	// IdempotencyKey names the job. The same key with the same request
	// returns the job already created. Without one, the request itself is
	// the key.
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// InputError says which part of a request is not acceptable.
type InputError struct{ Field, Problem string }

func (e *InputError) Error() string { return e.Field + ": " + e.Problem }

func bad(field, format string, args ...any) error {
	return &InputError{Field: field, Problem: fmt.Sprintf(format, args...)}
}

var (
	handleRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{3,31}$`)
	inviteRe = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)
)

// ParseSource turns what an owner may write for a channel into the form the
// engine takes: "@handle" in lower case, or "+invitehash". It accepts
// "@name", "+hash", and t.me links to a channel or an invite.
func ParseSource(s string) (string, error) {
	s = strings.TrimSpace(s)
	rest := s
	for _, p := range []string{"https://", "http://"} {
		rest = strings.TrimPrefix(rest, p)
	}
	linked := false
	for _, host := range []string{"t.me/", "telegram.me/"} {
		if r, ok := strings.CutPrefix(rest, host); ok {
			rest, linked = strings.TrimSuffix(r, "/"), true
		}
	}
	switch {
	case strings.HasPrefix(rest, "+"):
		if hash := rest[1:]; inviteRe.MatchString(hash) {
			return "+" + hash, nil
		}
	case linked && strings.HasPrefix(rest, "joinchat/"):
		if hash := strings.TrimPrefix(rest, "joinchat/"); inviteRe.MatchString(hash) {
			return "+" + hash, nil
		}
	case strings.HasPrefix(rest, "@") && !linked:
		if name := rest[1:]; handleRe.MatchString(name) {
			return "@" + strings.ToLower(name), nil
		}
	case linked:
		if handleRe.MatchString(rest) {
			return "@" + strings.ToLower(rest), nil
		}
	}
	return "", fmt.Errorf("%q is not a channel handle or an invite link", s)
}

// Limits bound a request and the work done for it.
type Limits struct {
	MaxSources       int
	MaxTerms         int
	MaxTermRunes     int
	MaxQuestionRunes int
	DefaultPages     int // history reads per source when the request names none
	MaxPages         int
	DefaultDeadline  time.Duration
	MaxDeadline      time.Duration
	MaxFindings      int // the newest are kept
	ExcerptRunes     int
	PartUnits        int           // UTF-16 units per delivered message; Telegram allows 4096
	DeliveryTries    int           // sends Telegram refused before delivery is given up
	DeliveryRetry    time.Duration // pause after a refused send
	DoubtRetry       time.Duration // pause after a send with no answer
	AccountRetry     time.Duration // pause while the account is not connected
}

// DefaultLimits are the limits of a single small host.
func DefaultLimits() Limits {
	return Limits{
		MaxSources: 10, MaxTerms: 16, MaxTermRunes: 64, MaxQuestionRunes: 500,
		DefaultPages: 20, MaxPages: 100,
		DefaultDeadline: 10 * time.Minute, MaxDeadline: time.Hour,
		MaxFindings: 50, ExcerptRunes: 600, PartUnits: 4000,
		DeliveryTries: 5, DeliveryRetry: 30 * time.Second, DoubtRetry: 5 * time.Second,
		AccountRetry: 30 * time.Second,
	}
}

// normalize checks a request and returns it in canonical form: sources as
// engine references, terms trimmed, times in UTC, defaults filled in.
func (l Limits) normalize(r Request) (Request, error) {
	if r.Account == "" {
		return r, bad("account", "is required")
	}
	if n := len([]rune(r.Question)); n > l.MaxQuestionRunes {
		return r, bad("question", "is %d characters; the limit is %d", n, l.MaxQuestionRunes)
	}
	if n := len([]rune(r.IdempotencyKey)); n > 128 {
		return r, bad("idempotency_key", "is %d characters; the limit is 128", n)
	}
	for _, c := range r.IdempotencyKey {
		if !unicode.IsPrint(c) {
			return r, bad("idempotency_key", "must be printable characters on one line")
		}
	}
	if len(r.Sources) == 0 {
		return r, bad("sources", "name at least one channel")
	}
	if len(r.Sources) > l.MaxSources {
		return r, bad("sources", "%d sources; the limit is %d", len(r.Sources), l.MaxSources)
	}
	seen := map[string]bool{}
	sources := make([]string, 0, len(r.Sources))
	for _, s := range r.Sources {
		ref, err := ParseSource(s)
		if err != nil {
			return r, bad("sources", "%v", err)
		}
		if seen[ref] {
			return r, bad("sources", "%s is listed twice", ref)
		}
		seen[ref] = true
		sources = append(sources, ref)
	}
	r.Sources = sources

	var terms []string
	seenTerm := map[string]bool{}
	for _, t := range r.Terms {
		t = strings.TrimSpace(t)
		if t == "" || seenTerm[t] {
			continue
		}
		if n := len([]rune(t)); n > l.MaxTermRunes {
			return r, bad("terms", "a term is %d characters; the limit is %d", n, l.MaxTermRunes)
		}
		seenTerm[t] = true
		terms = append(terms, t)
	}
	if len(terms) > l.MaxTerms {
		return r, bad("terms", "%d terms; the limit is %d", len(terms), l.MaxTerms)
	}
	r.Terms = terms

	if r.Start.IsZero() || r.End.IsZero() {
		return r, bad("start", "start and end are both required")
	}
	if !r.End.After(r.Start) {
		return r, bad("end", "must be after start")
	}
	r.Start, r.End = r.Start.UTC(), r.End.UTC()

	switch r.DeliverTo {
	case "":
		r.DeliverTo = Pull
	case Pull, SavedMessages:
	default:
		return r, bad("deliver_to", "must be %q or %q", SavedMessages, Pull)
	}
	switch {
	case r.MaxPagesPerSource < 0 || r.MaxPagesPerSource > l.MaxPages:
		return r, bad("max_pages_per_source", "must be between 1 and %d", l.MaxPages)
	case r.MaxPagesPerSource == 0:
		r.MaxPagesPerSource = l.DefaultPages
	}
	switch {
	case r.DeadlineSeconds < 0 || time.Duration(r.DeadlineSeconds)*time.Second > l.MaxDeadline:
		return r, bad("deadline_seconds", "must be between 1 and %d", int(l.MaxDeadline/time.Second))
	case r.DeadlineSeconds == 0:
		r.DeadlineSeconds = int(l.DefaultDeadline / time.Second)
	}
	return r, nil
}

// canonical returns the stored form of a normalized request and the key
// that names its job.
func canonical(r Request) (body []byte, key string, err error) {
	key = r.IdempotencyKey
	r.IdempotencyKey = ""
	body, err = json.Marshal(r)
	if err != nil {
		return nil, "", err
	}
	if key == "" {
		sum := sha256.Sum256(body)
		key = "auto:" + hex.EncodeToString(sum[:16])
	} else {
		key = "key:" + key
	}
	return body, key, nil
}
