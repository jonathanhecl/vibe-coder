package agent

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/ollama"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

// pipeInvokePrefix is an alternate opening emitted as assistant text by some models.
const pipeInvokePrefix = "<|tool_call>invoke"

// pipeQuote is the string delimiter used by the raw tool-call token format of
// some large models, e.g.:
//
//	<|tool_call>call:Bash{command:<|"|>echo hi<|"|>}
const pipeQuote = `<|"|>`

var (
	openInvokeRe   = regexp.MustCompile(`(?is)(?:<invoke|` + regexp.QuoteMeta(pipeInvokePrefix) + `\b)[^>]*name=["']([A-Za-z0-9_:-]+)["'][^>]*>`)
	openToolCallRe = regexp.MustCompile(`(?is)<tool_call[^>]*name=["']([A-Za-z0-9_:-]+)["'][^>]*>`)
	toolTagOpenRe  = regexp.MustCompile(`(?s)<([A-Z][A-Z0-9_]*)>`)
	// pipeToolCallRe matches a raw provider tool-call token leaked as text:
	// <|tool_call>call:Bash{...}, also accepting <|tool_call|> and a missing
	// `call:` prefix. The trailing '{' is consumed so parsing starts at the
	// argument object.
	pipeToolCallRe = regexp.MustCompile(`(?is)<\|tool_call\|?>\s*(?:call:)?([A-Za-z_][A-Za-z0-9_.:-]*)\s*\{`)
	// pipeToolCallTailTokens are closing markers a model may append after the
	// argument object; they are hidden along with the call itself.
	pipeToolCallTailTokens = []string{
		"<|/tool_call|>", "<|/tool_call>", "<|tool_call_end|>", "<|tool_call_end>",
		"</tool_call>", "</invoke>",
	}
)

// ToolCall is one parsed XML tool invocation from a model reply.
type ToolCall struct {
	Name   string
	Params map[string]any
}

// parseXMLFallback recovers the first tool call from a raw model reply.
// It accepts the same envelopes as parseXMLFallbackAll:
//
//	<invoke name="ToolName">{...}</invoke>
//	<tool_call name="ToolName">{...}</tool_call>
//	<TOOLNAME>{...}</TOOLNAME>
//
// Some models emit <|tool_call>invoke name="ToolName">{...}</invoke> as plain
// assistant text; it parses through the same invoke grammar and close tag.
//
// The JSON body is extracted with a brace-balanced, string-aware scanner so it
// survives nested braces inside string values (e.g. glob patterns like
// "**/*.{gd,cs}") and tolerates trailing junk between the closing brace and the
// closing tag (e.g. an extra quote the model accidentally appended).
func parseXMLFallback(text string) (string, map[string]any, bool) {
	calls := parseXMLFallbackAll(text, 1)
	if len(calls) == 0 {
		return "", nil, false
	}
	if _, hasErr := calls[0].Params[tools.ParseErrorKey]; hasErr {
		return "", nil, false
	}
	return calls[0].Name, calls[0].Params, true
}

// parseXMLFallbackAll recovers every tool call in reply order, capped by
// maxXMLFallbackCalls. It accepts the same envelopes as parseXMLFallback;
// named <invoke> / <tool_call> blocks whose body fails JSON decoding are
// surfaced with ParseErrorKey/RawArgsKey so the agent can repair or report
// them instead of silently dropping the call.
func parseXMLFallbackAll(text string, maxCalls int) []ToolCall {
	if maxCalls <= 0 {
		return nil
	}
	clean := text
	// The legacy envelopes close with a tag ("</"), while the raw pipe token
	// format may end at the argument object's closing brace with no tag.
	if !containsFold(clean, "</") && !containsFold(clean, "<|tool_call") {
		return nil
	}
	type candidate struct {
		start int
		call  ToolCall
	}
	var out []candidate
	collectNamed := func(openRe *regexp.Regexp, closeTag string) {
		for _, loc := range openRe.FindAllStringSubmatchIndex(clean, -1) {
			if len(loc) < 4 {
				continue
			}
			name := strings.TrimSpace(clean[loc[2]:loc[3]])
			body, end, ok := extractBalancedJSON(clean, loc[1])
			if !ok {
				if rawInner, foundClose := extractEnvelopeInnerBeforeClose(clean, loc[1], closeTag); foundClose {
					if params, err := ollama.ParseToolArguments(rawInner); err == nil {
						out = append(out, candidate{start: loc[0], call: ToolCall{Name: name, Params: params}})
					} else {
						out = append(out, candidate{start: loc[0], call: ToolCall{
							Name: name,
							Params: map[string]any{
								tools.ParseErrorKey: err.Error(),
								tools.RawArgsKey:    strings.TrimSpace(rawInner),
							},
						}})
					}
				}
				continue
			}
			if !containsFold(clean[end:], closeTag) {
				continue
			}
			params, err := ollama.ParseToolArguments(body)
			if err != nil {
				out = append(out, candidate{start: loc[0], call: ToolCall{
					Name: name,
					Params: map[string]any{
						tools.ParseErrorKey: err.Error(),
						tools.RawArgsKey:    strings.TrimSpace(body),
					},
				}})
				continue
			}
			out = append(out, candidate{start: loc[0], call: ToolCall{Name: name, Params: params}})
		}
	}
	collectNamed(openInvokeRe, "</invoke>")
	collectNamed(openToolCallRe, "</tool_call>")
	for _, loc := range pipeToolCallRe.FindAllStringSubmatchIndex(clean, -1) {
		if len(loc) < 4 {
			continue
		}
		name := strings.TrimSpace(clean[loc[2]:loc[3]])
		if name == "" {
			continue
		}
		// The regex consumes up to and including '{'.
		open := loc[1] - 1
		params, _, ok := parsePipeToolCallArgs(clean, open)
		if !ok {
			continue
		}
		out = append(out, candidate{start: loc[0], call: ToolCall{Name: name, Params: params}})
	}
	for _, loc := range toolTagOpenRe.FindAllStringSubmatchIndex(clean, -1) {
		if len(loc) < 4 {
			continue
		}
		tag := clean[loc[2]:loc[3]]
		body, end, ok := extractBalancedJSON(clean, loc[1])
		if !ok {
			continue
		}
		closeTag := "</" + tag + ">"
		if !strings.Contains(clean[end:], closeTag) {
			continue
		}
		params, ok := decodeToolJSON(body)
		if !ok {
			continue
		}
		out = append(out, candidate{start: loc[0], call: ToolCall{Name: toToolName(tag), Params: params}})
	}
	if len(out) == 0 {
		return nil
	}
	// Sort by appearance so batched invokes execute in reply order.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].start < out[j-1].start; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	calls := make([]ToolCall, 0, len(out))
	for _, c := range out {
		calls = append(calls, c.call)
		if len(calls) >= maxCalls {
			break
		}
	}
	return calls
}

// firstPipeToolCall parses the first raw <|tool_call>call:Name{...} in s and
// returns the span end just past the argument object and any closing token.
func firstPipeToolCall(s string) (name string, params map[string]any, start, end int, ok bool) {
	loc := pipeToolCallRe.FindStringSubmatchIndex(s)
	if loc == nil || len(loc) < 4 {
		return "", nil, 0, 0, false
	}
	name = strings.TrimSpace(s[loc[2]:loc[3]])
	if name == "" {
		return "", nil, 0, 0, false
	}
	params, end, ok = parsePipeToolCallArgs(s, loc[1]-1)
	if !ok {
		return "", nil, 0, 0, false
	}
	end = skipPipeToolCallTail(s, end)
	return name, params, loc[0], end, true
}

func skipPipeToolCallTail(s string, end int) int {
	for {
		advanced := false
		i := end
		for i < len(s) && isJSONSpace(s[i]) {
			i++
		}
		rest := strings.ToLower(s[i:])
		for _, tok := range pipeToolCallTailTokens {
			if strings.HasPrefix(rest, tok) {
				end = i + len(tok)
				advanced = true
				break
			}
		}
		if !advanced {
			return end
		}
	}
}

// parsePipeToolCallArgs parses the argument object of a raw pipe-style tool
// call. Keys are bare (or quoted), values use <|"|> as the string delimiter
// and may contain newlines, braces, quotes or commas; JSON scalars, arrays and
// objects are also accepted. It returns the parsed params and the index just
// past the closing '}'.
func parsePipeToolCallArgs(s string, open int) (map[string]any, int, bool) {
	if open < 0 || open >= len(s) || s[open] != '{' {
		return nil, open, false
	}
	params := make(map[string]any)
	i := open + 1
	for {
		for i < len(s) && (isJSONSpace(s[i]) || s[i] == ',') {
			i++
		}
		if i >= len(s) {
			return nil, i, false
		}
		if s[i] == '}' {
			return params, i + 1, true
		}
		key, next, ok := parsePipeKey(s, i)
		if !ok || key == "" {
			return nil, i, false
		}
		i = next
		for i < len(s) && isJSONSpace(s[i]) {
			i++
		}
		if i >= len(s) || s[i] != ':' {
			return nil, i, false
		}
		i++
		for i < len(s) && isJSONSpace(s[i]) {
			i++
		}
		val, next, ok := parsePipeValue(s, i)
		if !ok {
			return nil, i, false
		}
		params[key] = val
		i = next
	}
}

func parsePipeKey(s string, i int) (string, int, bool) {
	if strings.HasPrefix(s[i:], pipeQuote) {
		start := i + len(pipeQuote)
		rel := strings.Index(s[start:], pipeQuote)
		if rel < 0 {
			return "", i, false
		}
		return s[start : start+rel], start + rel + len(pipeQuote), true
	}
	if s[i] == '"' || s[i] == '\'' {
		q := s[i]
		var b strings.Builder
		j := i + 1
		for j < len(s) {
			if s[j] == '\\' && j+1 < len(s) {
				b.WriteByte(s[j+1])
				j += 2
				continue
			}
			if s[j] == q {
				return b.String(), j + 1, true
			}
			b.WriteByte(s[j])
			j++
		}
		return "", i, false
	}
	start := i
	for i < len(s) && s[i] != ':' && s[i] != '}' && !isJSONSpace(s[i]) {
		i++
	}
	key := strings.TrimSpace(s[start:i])
	if key == "" {
		return "", i, false
	}
	return key, i, true
}

func parsePipeValue(s string, i int) (any, int, bool) {
	if i >= len(s) {
		return nil, i, false
	}
	if strings.HasPrefix(s[i:], pipeQuote) {
		start := i + len(pipeQuote)
		rel := strings.Index(s[start:], pipeQuote)
		if rel < 0 {
			return nil, i, false
		}
		end := start + rel
		return s[start:end], end + len(pipeQuote), true
	}
	start := i
	brace, bracket := 0, 0
	inStr := false
	var quote byte
	escaped := false
	for i < len(s) {
		c := s[i]
		if inStr {
			if escaped {
				escaped = false
				i++
				continue
			}
			switch c {
			case '\\':
				escaped = true
			case quote:
				inStr = false
			}
			i++
			continue
		}
		if strings.HasPrefix(s[i:], pipeQuote) {
			rel := strings.Index(s[i+len(pipeQuote):], pipeQuote)
			if rel < 0 {
				return nil, i, false
			}
			i += len(pipeQuote) + rel + len(pipeQuote)
			continue
		}
		switch c {
		case '"', '\'':
			inStr = true
			quote = c
			i++
			continue
		case '{':
			brace++
		case '[':
			bracket++
		case '}':
			if brace == 0 && bracket == 0 {
				return decodePipeScalar(strings.TrimSpace(s[start:i])), i, true
			}
			brace--
		case ']':
			if bracket > 0 {
				bracket--
			}
		case ',':
			if brace == 0 && bracket == 0 {
				return decodePipeScalar(strings.TrimSpace(s[start:i])), i, true
			}
		}
		i++
	}
	return nil, i, false
}

func decodePipeScalar(raw string) any {
	if raw == "" {
		return ""
	}
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err == nil {
		return v
	}
	if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		inner := raw[1 : len(raw)-1]
		inner = strings.ReplaceAll(inner, `\'`, `'`)
		inner = strings.ReplaceAll(inner, `\\`, `\`)
		return inner
	}
	return raw
}

func parseNamedEnvelope(s string, openRe *regexp.Regexp, closeTag string) (string, map[string]any, bool) {
	loc := openRe.FindStringSubmatchIndex(s)
	if loc == nil {
		return "", nil, false
	}
	name := strings.TrimSpace(s[loc[2]:loc[3]])
	body, end, ok := extractBalancedJSON(s, loc[1])
	if !ok {
		return "", nil, false
	}
	if !containsFold(s[end:], closeTag) {
		return "", nil, false
	}
	params, ok := decodeToolJSON(body)
	if !ok {
		return "", nil, false
	}
	return name, params, true
}

func parseToolTagEnvelope(s string) (string, map[string]any, bool) {
	loc := toolTagOpenRe.FindStringSubmatchIndex(s)
	if loc == nil {
		return "", nil, false
	}
	tag := s[loc[2]:loc[3]]
	body, end, ok := extractBalancedJSON(s, loc[1])
	if !ok {
		return "", nil, false
	}
	closeTag := "</" + tag + ">"
	if !strings.Contains(s[end:], closeTag) {
		return "", nil, false
	}
	params, ok := decodeToolJSON(body)
	if !ok {
		return "", nil, false
	}
	return toToolName(tag), params, true
}

// extractBalancedJSON scans s starting at start, skips leading whitespace, and
// returns the first balanced JSON object as a substring along with the index
// just past the closing brace. It tracks string boundaries (with backslash
// escapes) so braces inside string values are ignored.
func extractBalancedJSON(s string, start int) (string, int, bool) {
	i := start
	for i < len(s) && isJSONSpace(s[i]) {
		i++
	}
	if i >= len(s) || s[i] != '{' {
		return "", i, false
	}
	depth := 0
	inString := false
	escaped := false
	for j := i; j < len(s); j++ {
		c := s[j]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			switch c {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[i : j+1], j + 1, true
			}
		}
	}
	return "", len(s), false
}

func decodeToolJSON(raw string) (map[string]any, bool) {
	params, err := ollama.ParseToolArguments(raw)
	if err != nil {
		return nil, false
	}
	return params, true
}

func extractEnvelopeInnerBeforeClose(s string, start int, closeTag string) (string, bool) {
	if start < 0 || start > len(s) {
		return "", false
	}
	rel := indexFold(s[start:], closeTag)
	if rel < 0 {
		return "", false
	}
	inner := s[start : start+rel]
	if containsFold(inner, "<invoke") || containsFold(inner, "<tool_call") || containsFold(inner, pipeInvokePrefix) {
		return "", false
	}
	return inner, true
}

func indexFold(haystack, needle string) int {
	return strings.Index(strings.ToLower(haystack), strings.ToLower(needle))
}

func toToolName(raw string) string {
	parts := strings.Split(strings.ToLower(raw), "_")
	for i, p := range parts {
		if p == "" {
			continue
		}
		parts[i] = strings.ToUpper(p[:1]) + p[1:]
	}
	return strings.Join(parts, "")
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func containsFold(haystack, needle string) bool {
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}
