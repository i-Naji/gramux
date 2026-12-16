package configfile

import "testing"

func TestQuoting(t *testing.T) {
	for _, tc := range []struct{ in, posix, windows string }{
		{"/a/b-1.json", "/a/b-1.json", "/a/b-1.json"},
		{"/my dir/x", "'/my dir/x'", `"/my dir/x"`},
		{`C:\Users\me\x`, `'C:\Users\me\x'`, `C:\Users\me\x`},
		{"it's", `'it'\''s'`, `"it's"`},
		{"a$b's", `'a$b'\''s'`, `'a$b''s'`},
		{"O’Brien $x", "'O’Brien $x'", "'O’’Brien $x'"},
		{"", "''", `""`},
	} {
		if got := quotePOSIX(tc.in); got != tc.posix {
			t.Errorf("POSIX %q: %s, want %s", tc.in, got, tc.posix)
		}
		if got := quoteWindows(tc.in); got != tc.windows {
			t.Errorf("Windows %q: %s, want %s", tc.in, got, tc.windows)
		}
	}
}
