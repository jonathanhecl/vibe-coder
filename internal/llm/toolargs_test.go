package llm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseToolArgumentsRepairsAndPreservesTruncated(t *testing.T) {
	t.Parallel()

	t.Run("fenced json", func(t *testing.T) {
		raw := "```json\n{\"file_path\": \"a.go\", \"start_line\": 3}\n```"
		got, err := ParseToolArguments(raw)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if got["file_path"] != "a.go" {
			t.Fatalf("got %#v", got)
		}
	})

	t.Run("trailing comma and windows escape", func(t *testing.T) {
		raw := `{"file_path":"C:\Users\me\dir\a.txt","items":[1,2,],}`
		got, err := ParseToolArguments(raw)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if got["file_path"] != `C:\Users\me\dir\a.txt` {
			t.Fatalf("unexpected path: %#v", got["file_path"])
		}
	})

	t.Run("raw newlines inside closed string", func(t *testing.T) {
		raw := "{\"file_path\":\"a.txt\",\"contents\":\"line1\nline2\tindented\"}"
		got, err := ParseToolArguments(raw)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if got["contents"] != "line1\nline2\tindented" {
			t.Fatalf("unexpected contents: %#v", got["contents"])
		}
	})

	t.Run("truncated json stays an error", func(t *testing.T) {
		for _, raw := range []string{
			`{"file_path":"/tmp/x"`,
			`{"file_path": "a.txt", "contents": "abc`,
			`null`,
			`[]`,
			`   `,
		} {
			if _, err := ParseToolArguments(raw); err == nil {
				t.Fatalf("expected error for %q", raw)
			}
		}
	})
}

func TestResponseFormatMarshalJSON(t *testing.T) {
	t.Parallel()

	jsonMode, err := json.Marshal(ResponseFormat{})
	if err != nil {
		t.Fatal(err)
	}
	if string(jsonMode) != `"json"` {
		t.Fatalf("expected \"json\", got %s", jsonMode)
	}

	schemaMode, err := json.Marshal(ResponseFormat{
		Name:   "edit_args",
		Schema: map[string]any{"type": "object"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(schemaMode) != `{"type":"object"}` {
		t.Fatalf("expected schema object, got %s", schemaMode)
	}

	reqBody, err := json.Marshal(ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(reqBody), `"format"`) {
		t.Fatalf("expected nil format to be omitted, got %s", reqBody)
	}
}

func TestMessageToolCallFunctionMalformedPreservesParseError(t *testing.T) {
	t.Parallel()

	raw := `{"name":"Write","arguments":"{\"file_path\":\"/tmp/x\""}`
	var fn MessageToolCallFunction
	if err := json.Unmarshal([]byte(raw), &fn); err != nil {
		t.Fatalf("expected malformed stringified args not to fail UnmarshalJSON, got: %v", err)
	}
	if _, ok := fn.Arguments[ParseErrorKey]; !ok {
		t.Fatalf("expected ParseErrorKey in %#v", fn.Arguments)
	}
	if fn.Arguments[RawArgsKey] != `{"file_path":"/tmp/x"` {
		t.Fatalf("unexpected RawArgsKey: %#v", fn.Arguments[RawArgsKey])
	}
}
