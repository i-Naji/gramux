package diag

import (
	"testing"
)

func TestBaseURLReachesWildcardsOnLoopback(t *testing.T) {
	for listen, want := range map[string]string{
		"127.0.0.1:8787": "http://127.0.0.1:8787",
		"0.0.0.0:9000":   "http://127.0.0.1:9000",
		":9000":          "http://127.0.0.1:9000",
		"[::]:9000":      "http://[::1]:9000",
		"localhost:1":    "http://localhost:1",
	} {
		if got := BaseURL(listen); got != want {
			t.Errorf("%s: %s, want %s", listen, got, want)
		}
	}
}
