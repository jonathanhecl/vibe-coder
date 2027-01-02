package slash

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// printModelRows prints the numbered model list under a title, with the
// capability tags colored per capability, appending the annotation returned by
// suffixFor to each row.
func (c *Ctx) printModelRows(models []llm.Model, title string, suffixFor func(llm.Model) string, scope ...string) {
	ep := ""
	if len(scope) > 0 {
		ep = scope[0]
	}
	st := tui.NewStyle(c.Out)
	fmt.Fprintln(c.Out, st.BoldCyan(title))
	for i, m := range models {
		line := fmt.Sprintf("  %s %s", st.BoldBrightGreen(fmt.Sprintf("[%d]", i+1)), m.Name)
		if tags := capabilityTagsFor(m, c.Cfg, ep); len(tags) > 0 {
			line += "  " + strings.Join(coloredCapabilityTags(st, tags), st.Dim(" · "))
		}
		if suffix := suffixFor(m); suffix != "" {
			line += "  " + st.Dim(suffix)
		}
		fmt.Fprintln(c.Out, line)
	}
}

// installedModels lists the default provider's models from its own lister.
// When that lister is configured it is authoritative: a failed call reports the
// error instead of falling back to c.Models, which may be the main chat client
// for a different provider (for example an OpenAI-compatible API).
func (c *Ctx) installedModels(ctx context.Context) ([]llm.Model, error) {
	lister := c.DefaultLister
	if lister == nil {
		lister = c.Models
	}
	if lister != nil {
		listCtx, cancel := context.WithTimeout(ctx, modelsListTimeout)
		defer cancel()
		models, err := lister.Tags(listCtx)
		if err != nil {
			return nil, err
		}
		return models, nil
	}
	return c.cachedModels(), nil
}

// cachedModels rebuilds a sorted model list from the capability maps filled at
// startup. It keeps the pickers usable without a network round-trip.
func (c *Ctx) cachedModels() []llm.Model {
	seen := map[string]struct{}{}
	collect := func(m map[string]bool) {
		for key := range m {
			if name := strings.TrimSpace(config.CapabilityCacheModel(key)); name != "" {
				seen[strings.ToLower(name)] = struct{}{}
			}
		}
	}
	if c.Cfg != nil {
		collect(c.Cfg.VisionByModel)
		collect(c.Cfg.ToolsByModel)
		collect(c.Cfg.ThinkingByModel)
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	models := make([]llm.Model, 0, len(names))
	for _, name := range names {
		models = append(models, llm.Model{Name: name})
	}
	return models
}

func parseModelChoiceIndex(raw string, total int) (int, bool) {
	if total <= 0 {
		return 0, false
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || !allDigits(raw) {
		return 0, false
	}
	n := 0
	for _, r := range raw {
		n = n*10 + int(r-'0')
	}
	if n <= 0 || n > total {
		return 0, false
	}
	return n - 1, true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
