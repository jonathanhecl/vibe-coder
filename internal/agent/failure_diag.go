package agent

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/decision"
)

// failureClassifyTimeout bounds how long a failed tool may stall waiting for
// the decision model to label an error the model must read anyway.
var failureClassifyTimeout = 8 * time.Second

const maxCachedFailureDiagnoses = 64

type failureDiagCache struct {
	mu      sync.Mutex
	entries map[string]string
}

func (c *failureDiagCache) get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.entries[key]
	return v, ok
}

func (c *failureDiagCache) put(key, val string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]string, maxCachedFailureDiagnoses)
	}
	if len(c.entries) >= maxCachedFailureDiagnoses {
		// Reset keeps memory bounded without LRU bookkeeping; repeated
		// failures inside one run still hit the cache on the next round.
		c.entries = make(map[string]string, maxCachedFailureDiagnoses)
	}
	c.entries[key] = val
}

// shouldClassifyToolFailure skips the decision model on errors that already
// tell the model exactly what to fix. Classifying "old_string not found" or a
// missing Read path adds a network round trip without adding information.
func shouldClassifyToolFailure(toolName, output string) bool {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	selfExplanatory := []string{
		"tool arguments are not valid json",
		"old_string not found",
		"old_string matched multiple times",
		"old_string is required",
		"permission denied",
	}
	for _, marker := range selfExplanatory {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	// Path-addressed tools with stat errors are unambiguous: none of the six
	// failure classes (compile, missing dependency, test, permission, network,
	// other) add guidance beyond the error message itself. Bash and HTTP tools
	// still get classified (e.g. "command not found" -> missing dependency).
	switch toolName {
	case "Read", "ReadMany", "Edit", "Write", "MultiEdit", "NotebookEdit", "Glob", "Grep":
		for _, marker := range []string{"no such file or directory", "is a directory", "file already exists"} {
			if strings.Contains(lower, marker) {
				return false
			}
		}
	}
	return true
}

func (a *Agent) classifyToolFailure(ctx context.Context, decider decision.Decider, toolName, output string) (string, bool) {
	if decider == nil || !decider.Enabled() || !shouldClassifyToolFailure(toolName, output) {
		return "", false
	}
	key := toolName + "\x00" + output
	if diag, ok := a.failureDiag.get(key); ok {
		return diag, diag != ""
	}
	callCtx, cancel := context.WithTimeout(ctx, failureClassifyTimeout)
	defer cancel()
	diag, err := decider.ClassifyFailure(callCtx, output)
	if err != nil {
		// Do not cache transient errors or timeouts: a retry may succeed.
		return "", false
	}
	a.failureDiag.put(key, diag)
	return diag, diag != ""
}
