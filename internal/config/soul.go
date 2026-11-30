package config

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxSoulRunes caps the persona prompt length. Runes, not bytes: a Japanese
// or emoji soul costs several bytes per character.
const MaxSoulRunes = 1024

// CleanSoul trims a soul prompt and removes control characters so it stays a
// single line inside the config file and the system message. It does not
// enforce MaxSoulRunes; callers that accept user input validate that first.
func CleanSoul(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// TruncateSoul returns the first MaxSoulRunes runes of s.
func TruncateSoul(s string) string {
	if utf8.RuneCountInString(s) <= MaxSoulRunes {
		return s
	}
	return string([]rune(s)[:MaxSoulRunes])
}
