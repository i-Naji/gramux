package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/i-Naji/gramux/internal/engine"
)

// canonicalAction writes an action in the one form that is compared: what is
// done, on which account, to whom, and every field of it. The digest names the
// form's version, so that one of another version never counts as equal.
func canonicalAction(op string, a engine.Account, target string, fields any) ([]byte, string) {
	raw, err := json.Marshal(struct {
		V                   int
		Op, Account, Target string
		Fields              any
	}{2, op, a.String(), target, fields})
	if err != nil {
		panic(err) // a checked request is plain data
	}
	sum := sha256.Sum256(raw)
	return raw, "v2:" + hex.EncodeToString(sum[:])
}
