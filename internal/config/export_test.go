package config

import "github.com/i-Naji/gramux/internal/policy"

// GrantOf is what a token allows, if anything.
func GrantOf(c *Config, token string) (policy.Grant, bool) {
	p, err := c.Authenticate(token)
	return p.Grant, err == nil
}
