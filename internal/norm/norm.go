// Package norm prepares text for matching across English and Persian.
package norm

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Normalize prepares text for matching only: NFC, Arabic yeh and kaf folded
// to Persian, decimal digits to ASCII, and case folded. Excerpts shown to a
// reader keep their original spelling.
func Normalize(s string) string {
	s = norm.NFC.String(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == 'ي' || r == 'ى': // Arabic yeh, alef maksura
			r = 'ی'
		case r == 'ك': // Arabic kaf
			r = 'ک'
		case unicode.IsDigit(r):
			if d := digitValue(r); d >= 0 {
				r = rune('0' + d)
			}
		default:
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Contains reports whether text contains term after both are normalized.
func Contains(text, term string) bool {
	return strings.Contains(Normalize(text), Normalize(term))
}

func digitValue(r rune) int {
	switch {
	case r >= '0' && r <= '9':
		return int(r - '0')
	case r >= '٠' && r <= '٩': // Arabic-Indic
		return int(r - '٠')
	case r >= '۰' && r <= '۹': // Extended Arabic-Indic (Persian)
		return int(r - '۰')
	}
	return -1
}
