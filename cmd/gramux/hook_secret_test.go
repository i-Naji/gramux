package main

import "testing"

// The filter holds back values, and lets through code and commands that only
// speak of keys and tokens.
func TestWhatLooksLikeASecretIsHeldBack(t *testing.T) {
	for _, s := range []string{
		`curl --token abc123 x`, `tool --api-key=abc`, `API_KEY=abc123 make`, `export DB_PASSWORD="hunter22"`, `password: "hunter22"`,
		`{"token":"abcdef123"}`, `{\"token\": \"abcdef123\"}`, `apiKey = 'abcdef123'`, `password: correcthorse`, `curl -H "Authorization: Bearer x"`,
		`psql postgres://me:hunter2@db/x`, "-----BEGIN RSA PRIVATE KEY-----", "gmx_abc", "tgs_abc", "sk-abcdefgh", "ghp_abc", "AKIAABCDEFGHIJKL", "xoxb-1",
	} {
		if !hookSecret.MatchString(s) {
			t.Errorf("shown: %s", s)
		}
	}
	for _, s := range []string{
		`key := value`, `for key := range m {`, `token := next()`, `func token(key string) string {`, `TOKEN=$TOKEN make`, `git log --oneline`, `map[key]: value`,
		`token: string`, `if token == "" {`, `key: val`, `the monkey: banana bread`, `grep -rn "password" docs`, `https://example.org:8080/a`, `go test -run TestToken ./...`,
	} {
		if hookSecret.MatchString(s) {
			t.Errorf("held back: %s", s)
		}
	}
}
