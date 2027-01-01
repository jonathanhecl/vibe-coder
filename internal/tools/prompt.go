package tools

import (
	"fmt"
	"sort"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/prompt"
)

// RenderGuidelinesBlock renders the shared tool-usage guidelines for the
// system prompt. It applies to both tool modes: models with native function
// calling and models that use the XML fallback envelope. It returns "" when
// the registry is nil or empty.
func RenderGuidelinesBlock(reg *Registry, offline bool) string {
	if reg == nil || len(reg.Names()) == 0 {
		return ""
	}
	return prompt.Render("tool_guidelines", struct{ Offline bool }{Offline: offline})
}

// RenderXMLProtocolBlock renders the XML invocation protocol plus the tool
// catalogue for models without native tool-call support (the envelope the
// agent's parseXMLFallback parses). It returns "" when the registry is nil
// or empty.
func RenderXMLProtocolBlock(reg *Registry) string {
	return RenderXMLProtocolBlockForMode(reg, false, false, false)
}

// RenderXMLProtocolBlockForMode renders the XML invocation protocol and only
// the tools permitted under the given mode flags. It is the XML-only form used
// when the model is known not to support native function calling.
func RenderXMLProtocolBlockForMode(reg *Registry, planMode, reviewMode, offline bool) string {
	return RenderToolProtocolBlockForMode(reg, planMode, reviewMode, offline, false)
}

// RenderToolProtocolBlockForMode renders the tool-call fallback protocol. When
// native is true the model is first told to use the native tool interface and
// the XML envelope is only a fallback, avoiding the contradictory "use ONLY
// XML" instruction some models received while native tools were also sent.
func RenderToolProtocolBlockForMode(reg *Registry, planMode, reviewMode, offline, native bool) string {
	if reg == nil {
		return ""
	}
	names := reg.Names()
	if len(names) == 0 {
		return ""
	}
	lines := make([]string, 0, len(names))
	for _, name := range names {
		t := reg.Get(name)
		if !IsAllowedInMode(t, planMode, reviewMode, offline) {
			continue
		}
		desc := strings.TrimSpace(t.Description())
		if desc == "" {
			desc = "(no description)"
		}
		params := summarizeParams(t.Schema())
		if params != "" {
			lines = append(lines, fmt.Sprintf("%s(%s): %s", name, params, desc))
		} else {
			lines = append(lines, fmt.Sprintf("%s: %s", name, desc))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return prompt.Render("tool_protocol_xml", struct {
		Tools  []string
		Native bool
	}{Tools: lines, Native: native})
}

func summarizeParams(schema Schema) string {
	props, _ := schema.Function.Parameters["properties"].(map[string]any)
	if len(props) == 0 {
		return ""
	}
	required := map[string]bool{}
	switch list := schema.Function.Parameters["required"].(type) {
	case []string:
		for _, name := range list {
			if name != "" {
				required[name] = true
			}
		}
	case []any:
		for _, item := range list {
			if name, ok := item.(string); ok {
				required[name] = true
			}
		}
	}
	keys := make([]string, 0, len(props))
	for name := range props {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, name := range keys {
		if required[name] {
			parts = append(parts, name)
		} else {
			parts = append(parts, name+"?")
		}
	}
	return strings.Join(parts, ", ")
}
