package vision

import (
	"context"
	"fmt"
	"strings"
)

// ChainSource is one candidate model that can describe an image.
type ChainSource struct {
	Name     string
	Describe func(ctx context.Context, question string) (string, error)
}

// RunChain tries each candidate in order and returns the model name and
// description from the first one that succeeds with non-empty text. Context
// cancellation stops the chain immediately.
func RunChain(ctx context.Context, question string, sources []ChainSource) (string, string, error) {
	var errs []string
	for _, s := range sources {
		if s.Describe == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		desc, err := s.Describe(ctx, question)
		if err == nil && strings.TrimSpace(desc) != "" {
			return s.Name, strings.TrimSpace(desc), nil
		}
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", s.Name, err))
		} else {
			errs = append(errs, fmt.Sprintf("%s: empty description", s.Name))
		}
	}
	if len(errs) == 0 {
		return "", "", fmt.Errorf("no vision-capable model available")
	}
	return "", "", fmt.Errorf("all vision candidates failed (%s)", strings.Join(errs, "; "))
}
