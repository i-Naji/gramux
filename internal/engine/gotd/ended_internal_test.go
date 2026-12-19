package gotd

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// When the app a login is borrowed from has signed in again, the new login is
// used without a restart.
func TestABorrowedLoginThatWasReplacedIsTakenUp(t *testing.T) {
	file := filepath.Join(t.TempDir(), "s.txt")
	write := func(key byte) {
		var b bytes.Buffer
		b.Write([]byte{2, 149, 154, 167, 51})
		_ = binary.Write(&b, binary.BigEndian, uint16(443))
		b.Write(bytes.Repeat([]byte{key}, 256))
		if err := os.WriteFile(file, []byte("1"+base64.URLEncoding.EncodeToString(b.Bytes())), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a := engine.Account{Tenant: "T1", User: "U1"}
	l := &Live{Engine: New(), Now: time.Now, Sources: map[engine.Account]AuthSource{a: {StringFile: file}}}
	write(1)
	if _, err := l.storage(ctx, a); err != nil {
		t.Fatal(err)
	}
	s := l.account(a, true)
	s.ended = endedState{err: &engine.LoginEnded{Account: a, Reason: "SESSION_REVOKED"}, n: 1, due: time.Now().Add(time.Hour)}
	if e, _ := l.stands(a); e == nil {
		t.Error("the same login was taken for a new one")
	}
	write(2)
	if e, _ := l.stands(a); e == nil {
		t.Error("its file was read again at once")
	}
	s.looked = time.Now().Add(-time.Minute)
	if e, _ := l.stands(a); e != nil {
		t.Errorf("the new login was not taken up: %v", e)
	}
}
