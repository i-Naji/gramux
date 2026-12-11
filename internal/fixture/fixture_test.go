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

func TestMessageIsScopedByAccount(t *testing.T) {
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	m1, ok1 := f.Message("T1", "U1", "A", 101)
	m2, ok2 := f.Message("T2", "U2", "A", 101)
	if !ok1 || !ok2 {
		t.Fatal("scoped lookups failed")
	}
	if m1.Text == m2.Text || m1.Link == m2.Link {
		t.Fatal("same peer and id in two accounts returned the same record")
	}
}

func TestNormalizeFoldsArabicYehToPersian(t *testing.T) {
	// The corpus spells the word with Arabic yeh; the query uses Persian yeh.
	corpus, query := "نرگس ۳.۰ پايدار منتشر شد", "پایدار"
	if !Contains(corpus, query) {
		t.Fatal("normalized corpus does not contain the Persian query form")
	}
}

func TestNormalizeMapsDigitsAndCase(t *testing.T) {
	if got := Normalize("Aria ۲.۱ STABLE ك"); got != "aria 2.1 stable ک" {
		t.Fatalf("got %q", got)
	}
}
