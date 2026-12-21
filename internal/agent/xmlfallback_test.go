package agent

import (
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

// Some large models leak their native tool-call token format into the text
// content: <|tool_call>call:Bash{command:<|"|>...<|"|>}. The parser must
// recover the call instead of treating it as a final answer.
func TestParseXMLFallbackPipeToolCall(t *testing.T) {
	in := `<|tool_call>call:Bash{command:<|"|>cd /tmp && python3 - <<'EOF'
from ftplib import FTP
data = {"a": 1}
print("ok")
EOF<|"|>}<|/tool_call|>`
	name, params, ok := parseXMLFallback(in)
	if !ok || name != "Bash" {
		t.Fatalf("expected pipe tool call parse, got ok=%t name=%q params=%#v", ok, name, params)
	}
	cmd, _ := params["command"].(string)
	for _, want := range []string{"cd /tmp", `python3 - <<'EOF'`, `data = {"a": 1}`, `print("ok")`} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("command missing %q: %q", want, cmd)
		}
	}
}

func TestParseXMLFallbackPipeToolCallVariants(t *testing.T) {
	in := `<|tool_call|>call:Read{file_path:<|"|>a.go<|"|>, limit:20, allow_writes:true}`
	name, params, ok := parseXMLFallback(in)
	if !ok || name != "Read" {
		t.Fatalf("expected variant parse, got ok=%t name=%q", ok, name)
	}
	if params["file_path"] != "a.go" {
		t.Fatalf("file_path = %#v", params["file_path"])
	}
	if got, ok := params["limit"].(float64); !ok || got != 20 {
		t.Fatalf("limit = %#v", params["limit"])
	}
	if got, ok := params["allow_writes"].(bool); !ok || !got {
		t.Fatalf("allow_writes = %#v", params["allow_writes"])
	}

	calls := parseXMLFallbackAll(
		`<|tool_call>call:Glob{pattern:<|"|>*.go<|"|>}<|/tool_call|><|tool_call>call:Read{file_path:<|"|>x.go<|"|>}`,
		5)
	if len(calls) != 2 || calls[0].Name != "Glob" || calls[1].Name != "Read" {
		t.Fatalf("expected two pipe calls in order, got %#v", calls)
	}
}

func TestParseXMLFallbackInvoke(t *testing.T) {
	name, params, ok := parseXMLFallback(`<invoke name="Glob">{"pattern":"*.go","path":"./internal"}</invoke>`)
	if !ok || name != "Glob" {
		t.Fatalf("expected invoke parse, got ok=%t name=%q", ok, name)
	}
	if params["pattern"] != "*.go" {
		t.Fatalf("unexpected params: %#v", params)
	}
}

func TestParseXMLFallbackToolTag(t *testing.T) {
	name, params, ok := parseXMLFallback(`<READ>{"file_path":"/tmp/a.txt",}</READ>`)
	if !ok || name != "Read" {
		t.Fatalf("expected tool tag parse, got ok=%t name=%q", ok, name)
	}
	if params["file_path"] != "/tmp/a.txt" {
		t.Fatalf("unexpected params: %#v", params)
	}
}

// Regression: the model emitted a glob pattern containing braces inside the
// JSON string. The previous non-greedy regex stopped at the first '}' of
// "{gd,cs,...}" and produced invalid JSON, so the agent silently dropped the
// tool call and ended its turn.
func TestParseXMLFallbackInvokeBracesInsideStringValue(t *testing.T) {
	in := `<invoke name="Glob">{"pattern":"**/*.{gd,cs,gdshader,gdext,gdnlib}"}</invoke>`
	name, params, ok := parseXMLFallback(in)
	if !ok || name != "Glob" {
		t.Fatalf("expected invoke parse with nested braces, got ok=%t name=%q", ok, name)
	}
	if params["pattern"] != "**/*.{gd,cs,gdshader,gdext,gdnlib}" {
		t.Fatalf("unexpected pattern: %#v", params["pattern"])
	}
}

// Regression: the model appended an extra '"' between the JSON object and the
// closing tag (e.g. `..."}"</invoke>`). The parser must tolerate trailing
// junk after the balanced JSON body.
func TestParseXMLFallbackInvokeTrailingJunkBeforeClose(t *testing.T) {
	in := `<invoke name="Glob">{"pattern":"**/*.{gd,cs,gdshader,gdext,gdnlib}"}"</invoke>`
	name, params, ok := parseXMLFallback(in)
	if !ok || name != "Glob" {
		t.Fatalf("expected invoke parse with trailing junk, got ok=%t name=%q", ok, name)
	}
	if params["pattern"] != "**/*.{gd,cs,gdshader,gdext,gdnlib}" {
		t.Fatalf("unexpected pattern: %#v", params["pattern"])
	}
}

// Strings inside the JSON body may contain escaped quotes; the brace scanner
// must respect string boundaries.
func TestParseXMLFallbackEscapedQuotesInString(t *testing.T) {
	in := `<invoke name="Bash">{"command":"echo \"hi}\""}</invoke>`
	name, params, ok := parseXMLFallback(in)
	if !ok || name != "Bash" {
		t.Fatalf("expected invoke parse with escaped quotes, got ok=%t name=%q", ok, name)
	}
	if params["command"] != `echo "hi}"` {
		t.Fatalf("unexpected command: %#v", params["command"])
	}
}

func TestParseXMLFallbackToolCallEnvelope(t *testing.T) {
	in := `<tool_call name="Glob">{"pattern":"*.md"}</tool_call>`
	name, params, ok := parseXMLFallback(in)
	if !ok || name != "Glob" {
		t.Fatalf("expected tool_call parse, got ok=%t name=%q", ok, name)
	}
	if params["pattern"] != "*.md" {
		t.Fatalf("unexpected params: %#v", params)
	}
}

func TestParseXMLFallbackAllMultiple(t *testing.T) {
	in := `<invoke name="Glob">{"pattern":"*.go"}</invoke> some text <invoke name="Read">{"file_path":"/tmp/a.txt"}</invoke>`
	calls := parseXMLFallbackAll(in, 5)
	if len(calls) != 2 {
		t.Fatalf("expected 2 calls, got %d: %#v", len(calls), calls)
	}
	if calls[0].Name != "Glob" || calls[1].Name != "Read" {
		t.Fatalf("unexpected call order: %#v", calls)
	}
}

func TestParseXMLFallbackAllRespectsCap(t *testing.T) {
	in := `<invoke name="Glob">{"pattern":"a"}</invoke><invoke name="Glob">{"pattern":"b"}</invoke><invoke name="Glob">{"pattern":"c"}</invoke>`
	calls := parseXMLFallbackAll(in, 2)
	if len(calls) != 2 {
		t.Fatalf("expected cap at 2 calls, got %d", len(calls))
	}
}

// Regression: models on Windows emit unescaped paths like "C:\Users\..."
// inside tool JSON. \U-style sequences are invalid JSON escapes; a strict
// parse used to drop the whole tool call silently.
func TestParseXMLFallbackWindowsPathEscapes(t *testing.T) {
	in := `<invoke name="Write">{"file_path":"C:\Users\me\dir\note.txt","contents":"ok"}</invoke>`
	name, params, ok := parseXMLFallback(in)
	if !ok || name != "Write" {
		t.Fatalf("expected invoke parse with Windows path, got ok=%t name=%q", ok, name)
	}
	if params["file_path"] != `C:\Users\me\dir`+"\n"+`ote.txt` {
		t.Fatalf("unexpected file_path: %#v", params["file_path"])
	}
}

// Surrounding prose around the envelope must not prevent recognition; the
// loop already streams the reply, but recovery should still succeed.
func TestParseXMLFallbackInvokeWithSurroundingText(t *testing.T) {
	in := "Sure, let me look:\n<invoke name=\"Glob\">{\"pattern\":\"*.go\"}</invoke>\nthanks"
	name, params, ok := parseXMLFallback(in)
	if !ok || name != "Glob" {
		t.Fatalf("expected invoke parse with surrounding text, got ok=%t name=%q", ok, name)
	}
	if params["pattern"] != "*.go" {
		t.Fatalf("unexpected params: %#v", params)
	}
}

func TestParseXMLFallbackAllSurfacesMalformedInvoke(t *testing.T) {
	in := `<invoke name="Edit">{"file_path":"a.go" "old_string":"x"}</invoke>`
	if _, _, ok := parseXMLFallback(in); ok {
		t.Fatal("single-call parseXMLFallback should still return false for malformed JSON")
	}
	calls := parseXMLFallbackAll(in, 5)
	if len(calls) != 1 || calls[0].Name != "Edit" {
		t.Fatalf("expected malformed invoke to surface as tool call, got %#v", calls)
	}
	if _, hasErr := calls[0].Params[tools.ParseErrorKey]; !hasErr {
		t.Fatalf("expected ParseErrorKey on surfaced broken invoke, got %#v", calls[0].Params)
	}
	if _, hasRaw := calls[0].Params[tools.RawArgsKey]; !hasRaw {
		t.Fatalf("expected RawArgsKey on surfaced broken invoke, got %#v", calls[0].Params)
	}
}
