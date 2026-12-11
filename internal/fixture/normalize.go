package fixture

import "github.com/i-Naji/gramux/internal/norm"

// Normalize prepares text for matching. See norm.Normalize.
func Normalize(s string) string { return norm.Normalize(s) }

// Contains reports whether text contains term after both are normalized.
func Contains(text, term string) bool { return norm.Contains(text, term) }
