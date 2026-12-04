package fixture

import (
	"testing"
	"time"
)

const path = "../../testdata/fixture.json"

func TestLoadVerifiesPinnedDigest(t *testing.T) {
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.SHA256 != ExpectedSHA256 {
		t.Fatalf("digest %s, want %s", f.SHA256, ExpectedSHA256)
	}
	if len(f.Messages) != 14 {
		t.Fatalf("messages = %d, want 14", len(f.Messages))
	}
	if want := time.Date(2026, 12, 2, 20, 30, 0, 0, time.UTC); !f.Start.Equal(want) {
		t.Fatalf("start = %v, want %v", f.Start, want)
	}
}

func TestLoadRejectsAlteredFixture(t *testing.T) {
	if _, err := Parse([]byte(`{"version":1}` + "\n")); err == nil {
		t.Fatal("altered fixture accepted")
	}
}
