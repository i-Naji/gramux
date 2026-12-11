// Package fixture loads the scripted account behind the demo and the tests and
// refuses any other bytes.
package fixture

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// ExpectedSHA256 is the digest of testdata/fixture.json,
// including the trailing line feed.
const ExpectedSHA256 = "d56be28939490743b42ea318166782b213f17e5dcf0e90375e30a15931d46a7f"

// Message is one corpus record. Peer and ID are unique only within an account.
type Message struct {
	Tenant        string    `json:"tenant"`
	Account       string    `json:"account"`
	Peer          string    `json:"peer"`
	ID            int       `json:"id"`
	Date          time.Time `json:"date"`
	Text          string    `json:"text"`
	Author        string    `json:"author"`
	Link          string    `json:"link"`
	Public        bool      `json:"public"`
	ForwardedFrom []any     `json:"forwarded_from,omitempty"`
	ReplyTo       int       `json:"reply_to,omitempty"`
}

// ForwardOrigin returns the original peer and message ID of a forward.
func (m Message) ForwardOrigin() (peer string, id int, ok bool) {
	if len(m.ForwardedFrom) != 2 {
		return "", 0, false
	}
	p, ok1 := m.ForwardedFrom[0].(string)
	n, ok2 := m.ForwardedFrom[1].(float64)
	return p, int(n), ok1 && ok2
}

// Limits are the request budgets.
type Limits struct {
	Sources               int `json:"sources"`
	HistoryPagesPerSource int `json:"history_pages_per_source"`
	PageSize              int `json:"page_size"`
	InputUTF8Bytes        int `json:"input_utf8_bytes"`
	OutputUTF8Bytes       int `json:"output_utf8_bytes"`
	PaidStars             int `json:"paid_stars"`
}

// Oracle is the labeled expected answer.
type Oracle struct {
	Stable    map[string][]string `json:"stable"`
	Conflict  map[string][]string `json:"conflict"`
	Duplicate map[string]string   `json:"duplicate"`
	Missing   map[string]string   `json:"missing"`
}

// Fixture is the whole corpus plus the request it is run with.
type Fixture struct {
	Version         int                `json:"version"`
	Seed            int                `json:"seed"`
	Question        string             `json:"question"`
	QueryTerms      []string           `json:"query_terms"`
	Timezone        string             `json:"timezone"`
	Start           time.Time          `json:"start"`
	EndExclusive    time.Time          `json:"end_exclusive"`
	Now             time.Time          `json:"now"`
	DeadlineSeconds int                `json:"deadline_seconds"`
	Destination     []string           `json:"destination"`
	Joins           map[string]string  `json:"joins"`
	HistoryPages    map[string][][]int `json:"history_pages"`
	SearchHits      map[string][]int   `json:"search_hits"`
	Messages        []Message          `json:"messages"`
	Limits          Limits             `json:"limits"`
	Oracle          Oracle             `json:"oracle"`

	SHA256 string `json:"-"`
}

// Load reads and verifies the fixture at path.
func Load(path string) (*Fixture, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse verifies the digest before decoding, so a fixture edited by hand
// cannot silently change what the tests expect.
func Parse(b []byte) (*Fixture, error) {
	sum := sha256.Sum256(b)
	digest := hex.EncodeToString(sum[:])
	if digest != ExpectedSHA256 {
		return nil, fmt.Errorf("fixture digest %s does not match pinned %s", digest, ExpectedSHA256)
	}
	var f Fixture
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	f.SHA256 = digest
	return &f, nil
}

// Message looks a record up inside one account.
func (f *Fixture) Message(tenant, account, peer string, id int) (Message, bool) {
	for _, m := range f.Messages {
		if m.Tenant == tenant && m.Account == account && m.Peer == peer && m.ID == id {
			return m, true
		}
	}
	return Message{}, false
}
