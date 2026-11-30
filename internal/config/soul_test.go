package config

import (
	"strings"
	"testing"
)

func TestCleanSoulTrimsAndStripsControlChars(t *testing.T) {
	got := CleanSoul("  hola\nmundo\t!\x00  ")
	if got != "hola mundo !" {
		t.Fatalf("CleanSoul = %q, want %q", got, "hola mundo !")
	}
}

func TestTruncateSoulCountsRunes(t *testing.T) {
	// 1024 accented characters are 2048 bytes but exactly the rune limit.
	atLimit := strings.Repeat("á", MaxSoulRunes)
	if got := TruncateSoul(atLimit); got != atLimit {
		t.Fatalf("TruncateSoul changed a value at the limit")
	}
	over := strings.Repeat("á", MaxSoulRunes+5)
	if got := TruncateSoul(over); len([]rune(got)) != MaxSoulRunes {
		t.Fatalf("TruncateSoul runes = %d, want %d", len([]rune(got)), MaxSoulRunes)
	}
}
