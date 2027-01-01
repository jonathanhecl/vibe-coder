package llm

import (
	"context"
	"strings"
)

func (m Model) SupportsTools() bool {
	for _, cap := range m.Capabilities {
		c := strings.TrimSpace(strings.ToLower(cap))
		if c == "tools" || c == "tool-calling" || c == "function-calling" {
			return true
		}
	}
	return false
}

// SupportsVision reports whether the model advertises vision capability.
func (m Model) SupportsVision() bool {
	for _, cap := range m.Capabilities {
		if strings.TrimSpace(strings.ToLower(cap)) == "vision" {
			return true
		}
	}
	return false
}

// SupportsThinking reports whether the model advertises thinking capability.
func (m Model) SupportsThinking() bool {
	for _, cap := range m.Capabilities {
		if strings.TrimSpace(strings.ToLower(cap)) == "thinking" {
			return true
		}
	}
	return false
}

// Supports reports whether the model advertises the named capability.
func (m Model) Supports(capability string) bool {
	want := strings.TrimSpace(strings.ToLower(capability))
	if want == "" {
		return false
	}
	for _, cap := range m.Capabilities {
		if strings.TrimSpace(strings.ToLower(cap)) == want {
			return true
		}
	}
	return false
}

// SupportsCompletion reports whether the model can serve chat completions.
func (m Model) SupportsCompletion() bool {
	return m.Supports("completion") || m.Supports("chat")
}

// SupportsEmbedding reports whether the model produces embeddings.
func (m Model) SupportsEmbedding() bool {
	return m.Supports("embedding")
}

// SupportsDecision reports whether the model advertises decision capability
// for the System One decision protocol.
func (m Model) SupportsDecision() bool {
	return m.Supports("decision")
}

// LookupVision resolves vision support for name against a lowercase
// model-name to vision-support map. It tolerates a missing or extra ":latest"
// tag and a tagless name that matches exactly one model base.
func LookupVision(byModel map[string]bool, name string) (available, known bool) {
	want := strings.ToLower(strings.TrimSpace(name))
	if want == "" {
		return false, false
	}
	if v, ok := byModel[want]; ok {
		return v, true
	}
	if v, ok := byModel[want+":latest"]; ok {
		return v, true
	}
	base := want
	tag := ""
	if idx := strings.LastIndex(want, ":"); idx > 0 {
		base, tag = want[:idx], want[idx+1:]
	}
	if tag != "" && tag != "latest" {
		return false, false
	}
	if v, ok := byModel[base]; ok {
		return v, true
	}
	var match *bool
	for key, v := range byModel {
		keyBase := key
		if idx := strings.LastIndex(keyBase, ":"); idx > 0 {
			keyBase = keyBase[:idx]
		}
		if keyBase != base {
			continue
		}
		if match != nil {
			return false, false
		}
		value := v
		match = &value
	}
	if match != nil {
		return *match, true
	}
	return false, false
}

// MatchModel finds name in models, tolerating a missing or extra ":latest"
// tag and case differences. It returns nil when there is no match.
func MatchModel(models []Model, name string) *Model {
	want := strings.ToLower(strings.TrimSpace(name))
	if want == "" {
		return nil
	}
	base := want
	if idx := strings.LastIndex(base, ":"); idx >= 0 {
		base = base[:idx]
	}
	for i := range models {
		got := strings.ToLower(strings.TrimSpace(models[i].Name))
		if got == "" {
			continue
		}
		gotBase := got
		if idx := strings.LastIndex(gotBase, ":"); idx >= 0 {
			gotBase = gotBase[:idx]
		}
		if got == want || gotBase == base {
			return &models[i]
		}
	}
	return nil
}

// FilterToolCapableModels returns only the models advertising tool support.
func FilterToolCapableModels(models []Model) []Model {
	out := make([]Model, 0, len(models))
	for _, model := range models {
		if model.SupportsTools() {
			out = append(out, model)
		}
	}
	return out
}

// ResolveModelCapabilities enriches models with detailed metadata when the
// client implements ModelInspector.
func ResolveModelCapabilities(ctx context.Context, client Client, models []Model) []Model {
	out := make([]Model, len(models))
	copy(out, models)
	inspector, ok := client.(ModelInspector)
	if !ok {
		return out
	}
	for i := range out {
		name := strings.TrimSpace(out[i].Name)
		if name == "" {
			continue
		}
		info, err := inspector.Show(ctx, name)
		if err != nil {
			continue
		}
		caps := NormalizeCapabilities(out[i].Capabilities, info.Capabilities)
		out[i].Capabilities = caps
		out[i].CapabilitiesKnown = len(caps) > 0 || out[i].CapabilitiesKnown || info.CapabilitiesKnown
		out[i].ToolsSupportKnown = out[i].ToolsSupportKnown || info.ToolsSupportKnown
		out[i].ThinkingSupportKnown = out[i].ThinkingSupportKnown || info.ThinkingSupportKnown
		if out[i].ContextLength == 0 {
			out[i].ContextLength = info.ContextLength
		}
	}
	return out
}

// NormalizeCapabilities lowercases, trims, and deduplicates capability groups.
func NormalizeCapabilities(groups ...[]string) []string {
	total := 0
	for _, g := range groups {
		total += len(g)
	}
	seen := map[string]struct{}{}
	unique := make([]string, 0, total)
	for _, group := range groups {
		for _, cap := range group {
			trimmed := strings.TrimSpace(strings.ToLower(cap))
			if trimmed == "" {
				continue
			}
			if _, ok := seen[trimmed]; ok {
				continue
			}
			seen[trimmed] = struct{}{}
			unique = append(unique, trimmed)
		}
	}
	return unique
}
