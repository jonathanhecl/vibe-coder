package onboarding

import "github.com/jonathanhecl/vibe-coder/internal/ollama"

// normalizeHost trims a user-entered host and adds the http:// scheme and Ollama default port 11434 when missing,
// so "mac-mini.local" works as well as a full URL.
func normalizeHost(value string) string {
	return ollama.NormalizeURL(value)
}
