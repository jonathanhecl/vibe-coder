package agent

import (
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

func TestStableSystemCacheKeyIncludesSoul(t *testing.T) {
	base := &config.Config{Cwd: t.TempDir()}
	withSoul := &config.Config{Cwd: base.Cwd, Soul: "Eres feliz y entusiasta."}

	without := stableSystemCacheKey(base, nil, "", false, false)
	with := stableSystemCacheKey(withSoul, nil, "", false, false)
	if without == with {
		t.Fatal("changing the soul must invalidate the cached system prompt")
	}
}
