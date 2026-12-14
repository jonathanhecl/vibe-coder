package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/agent"
	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/ollama"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/slash"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

type emptyRetryClient struct{}

func (emptyRetryClient) Tags(context.Context) ([]ollama.Model, error) { return nil, nil }
func (emptyRetryClient) Version(context.Context) (string, error)      { return "0.0.0", nil }
func (emptyRetryClient) Pull(context.Context, string, func(ollama.PullEvent)) error {
	return nil
}
func (emptyRetryClient) ChatSync(context.Context, ollama.ChatRequest) (ollama.ChatResponse, error) {
	return ollama.ChatResponse{}, nil
}
func (emptyRetryClient) Chat(context.Context, ollama.ChatRequest) (<-chan ollama.Chunk, error) {
	ch := make(chan ollama.Chunk, 1)
	ch <- ollama.Chunk{Thinking: "plan", Done: true}
	close(ch)
	return ch, nil
}

func newMainTestAgent(t *testing.T, client ollama.Client) (*agent.Agent, *tools.TodoWriteTool) {
	t.Helper()
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "llama3.2:3b",
		ContextWindow: 4096,
		MaxTokens:     128,
		Temperature:   0.2,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
	}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	tw, _ := reg.Get("TodoWrite").(*tools.TodoWriteTool)
	perm := permissions.NewManager(&config.Config{YesMode: true})
	ui := tui.NewPlain()
	t.Cleanup(ui.Stop)
	return agent.New(cfg, client, reg, perm, sess, ui), tw
}

func TestSidecarClientUsesMainWhenSidecarUnbound(t *testing.T) {
	t.Parallel()
	mainClient := emptyRetryClient{}
	cfg := &config.Config{
		Model:           "main-model",
		ModelEndpoint:   "https://api.example.com/v1",
		SidecarEndpoint: "http://localhost:11434",
		ModelProvider:   "openai",
	}
	if got := sidecarClientFor(cfg, mainClient); got != mainClient {
		t.Fatal("unbound sidecar must reuse the main client even with a different legacy sidecar endpoint")
	}
	cfg.SidecarModel = "side-model"
	if got := sidecarClientFor(cfg, mainClient); got == mainClient {
		t.Fatal("bound sidecar on another endpoint should use its own client")
	}
}

func TestVersionFlagSmoke(t *testing.T) {
	t.Parallel()

	cmd := exec.Command("go", "run", "./cmd/vibe", "--version")
	cmd.Dir = filepath.Clean("../..")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run --version failed: %v\noutput: %s", err, string(out))
	}

	got := strings.TrimSpace(string(out))
	if got != "vibe dev" {
		t.Fatalf("unexpected version output: %q", got)
	}
}

func TestRunAgentWithEmptyRetryStopsAfterCap(t *testing.T) {
	ag, tw := newMainTestAgent(t, emptyRetryClient{})
	if tw == nil {
		t.Fatal("TodoWrite tool not available")
	}
	seed := tw.Execute(context.Background(), map[string]any{
		"todos": []any{
			map[string]any{"id": "step-1", "content": "Create startup script", "status": "pending"},
		},
	})
	if seed.IsError {
		t.Fatalf("failed to seed todo store: %s", seed.Output)
	}

	err := runAgentWithEmptyRetry(context.Background(), ag, tui.NewPlain(), "continue")
	if err == nil {
		t.Fatal("expected empty-response retry wrapper to return an error")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "empty assistant response") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRetryContextBuilderAddsMarkers(t *testing.T) {
	ag, _ := newMainTestAgent(t, emptyRetryClient{})
	input := ag.BuildEmptyResponseRetryInput("do task", true)
	if !strings.Contains(input, "[retry_context]") {
		t.Fatalf("expected retry_context marker, got %q", input)
	}
	if !strings.Contains(input, "State appears unchanged") {
		t.Fatalf("expected repeated-state hint, got %q", input)
	}
	if !strings.Contains(input, "do task") {
		t.Fatalf("expected original input retained, got %q", input)
	}
}

func TestOneShotPromptSmoke(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat":
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"message":{"content":"response"},"done":true}` + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cmd := exec.Command("go", "run", "./cmd/vibe",
		"--ollama-host", srv.URL,
		"-m", "llama3.2:3b",
		"--no-sidecar",
		"-p", "say hi",
	)
	cmd.Dir = filepath.Clean("../..")
	cmd.Env = append(os.Environ(), "VIBE_CODER_CONFIG=/dev/null", "CONFIG=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run -p failed: %v\noutput: %s", err, string(out))
	}

	got := strings.TrimSpace(string(out))
	if !strings.Contains(got, "Session started:") {
		t.Fatalf("expected startup banner in one-shot output, got: %q", got)
	}
	if !strings.Contains(got, "- Main: [ollama] llama3.2:3b") {
		t.Fatalf("expected model line in one-shot output, got: %q", got)
	}
	if !strings.Contains(got, "response") {
		t.Fatalf("expected one-shot model response text, got: %q", got)
	}
	if !strings.Contains(got, "responded in") {
		t.Fatalf("expected response duration line in one-shot output, got: %q", got)
	}
}

func TestStartupBanner(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:        "llama3.2:3b",
		SidecarModel: "",
		OllamaHost:   "http://localhost:11434",
	}
	out := startupBanner(cfg, "session-123", false, tui.Style{}, nil)
	if !strings.Contains(out, "vibe") {
		t.Fatalf("missing app name banner: %q", out)
	}
	if !strings.Contains(out, "Session started: session-123") {
		t.Fatalf("missing session id: %q", out)
	}
	if !strings.Contains(out, "Models") {
		t.Fatalf("missing models section header: %q", out)
	}
	if !strings.Contains(out, "- Main: [ollama] llama3.2:3b") {
		t.Fatalf("missing main model line: %q", out)
	}
	if !strings.Contains(out, "- Sidecar: Fallback to Main") {
		t.Fatalf("missing sidecar fallback line: %q", out)
	}
	if strings.Contains(out, "Ollama:") {
		t.Fatalf("endpoints belong to /providers, not the banner: %q", out)
	}
}

func TestStartupBannerResumed(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:      "llama3.2:3b",
		OllamaHost: "http://localhost:11434",
	}
	// Plain/unstyled output
	out := startupBanner(cfg, "session-123", true, tui.Style{}, nil)
	if !strings.Contains(out, "Session started: session-123 (resumed)") {
		t.Fatalf("expected (resumed) in session line, got %q", out)
	}

	// Styled output: (resumed) should be colored in cyan/celeste (\x1b[36m)
	styled := startupBanner(cfg, "session-123", true, tui.NewStyleForTest(true), nil)
	if !strings.Contains(styled, "\x1b[36m(resumed)\x1b[0m") {
		t.Fatalf("expected cyan (resumed) in styled banner, got %q", styled)
	}
}

func TestExtractPersistDirective(t *testing.T) {
	t.Parallel()

	args, persist := extractPersistDirective([]string{
		"-model", "qwen3.5:9b",
		"-sidecar", "qwen3.5:4b",
		"-ollama-host", "http://192.168.1.50:11434",
		"-save",
	})
	if !persist {
		t.Fatal("expected persist directive to be detected")
	}
	if strings.Join(args, " ") != "-model qwen3.5:9b -sidecar qwen3.5:4b -ollama-host http://192.168.1.50:11434" {
		t.Fatalf("unexpected args after filter: %v", args)
	}
}

func TestShouldContinueInteractiveAfterPrompt(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{Prompt: "hello", Interactive: true}
	if !shouldContinueInteractiveAfterPrompt(cfg, true, true) {
		t.Fatal("expected interactive continuation when prompt is set and both streams are TTY")
	}
	if shouldContinueInteractiveAfterPrompt(cfg, true, false) {
		t.Fatal("expected no continuation when stdout is not a TTY")
	}
	if shouldContinueInteractiveAfterPrompt(cfg, false, true) {
		t.Fatal("expected no continuation when stdin is not a TTY")
	}
	if shouldContinueInteractiveAfterPrompt(&config.Config{Prompt: "", Interactive: true}, true, true) {
		t.Fatal("expected no continuation with empty prompt")
	}
	if shouldContinueInteractiveAfterPrompt(&config.Config{Prompt: "hello", Interactive: false}, true, true) {
		t.Fatal("expected no continuation when interactive mode is disabled")
	}
	if shouldContinueInteractiveAfterPrompt(nil, true, true) {
		t.Fatal("expected no continuation with nil config")
	}
}

func TestPlanTaskFromSlash(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{in: "/plan", want: "", ok: false},
		{in: "/plan off", want: "", ok: false},
		{in: "/plan exit", want: "", ok: false},
		{in: "/plan cancel", want: "", ok: false},
		{in: "/plan revisar arquitectura", want: "revisar arquitectura", ok: true},
		{in: "   /plan   fix login   ", want: "fix login", ok: true},
		{in: "/approve", want: "", ok: false},
	}

	for _, tc := range cases {
		got, ok := planTaskFromSlash(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("planTaskFromSlash(%q) => (%q,%t), want (%q,%t)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestGoalTaskFromSlash(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{in: "/goal", want: "", ok: false},
		{in: "/goal deploy backend", want: "deploy backend", ok: true},
		{in: "   /goal   fix bug   ", want: "fix bug", ok: true},
		{in: "/mission start add feature", want: "add feature", ok: true},
	}

	for _, tc := range cases {
		got, ok := slash.GoalTaskFromSlash(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("GoalTaskFromSlash(%q) => (%q,%t), want (%q,%t)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestResolveSessionAutoResume(t *testing.T) {
	dir := t.TempDir()
	sessionsDir := filepath.Join(dir, "sessions")

	cfg := &config.Config{
		Cwd:         dir,
		SessionsDir: sessionsDir,
	}

	// 1. Initial run: no saved session exists yet for this project.
	s1 := session.New(cfg)
	resumed, err := resolveSession(cfg, s1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resumed {
		t.Fatal("expected resumed to be false when no previous session exists")
	}

	// Save s1 so it becomes the project's last session.
	s1.AddUser("first prompt in project")
	if err := s1.Save(); err != nil {
		t.Fatalf("failed to save s1: %v", err)
	}

	// 2. Subsequent run in same directory: must auto-resume s1.
	s2 := session.New(cfg)
	resumed, err = resolveSession(cfg, s2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resumed {
		t.Fatal("expected auto-resume to be true for existing project session")
	}
	if s2.ID() != s1.ID() {
		t.Fatalf("expected auto-resumed session %s, got %s", s1.ID(), s2.ID())
	}
	if s2.MessageCount() != 1 {
		t.Fatalf("expected 1 message in resumed session, got %d", s2.MessageCount())
	}

	// 3. User passes --new: must NOT auto-resume.
	cfgNew := &config.Config{
		Cwd:         dir,
		SessionsDir: sessionsDir,
		NewSession:  true,
	}
	s3 := session.New(cfgNew)
	resumed, err = resolveSession(cfgNew, s3)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resumed {
		t.Fatal("expected resumed to be false when --new is passed")
	}
	if s3.ID() == s1.ID() {
		t.Fatalf("expected new session id, got %s", s3.ID())
	}

	// 4. Specific session id requested: must resume that id.
	cfgSpecific := &config.Config{
		Cwd:         dir,
		SessionsDir: sessionsDir,
		SessionID:   s1.ID(),
	}
	s4 := session.New(cfgSpecific)
	resumed, err = resolveSession(cfgSpecific, s4)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resumed || s4.ID() != s1.ID() {
		t.Fatalf("expected resumed specific session %s, got %s (resumed=%t)", s1.ID(), s4.ID(), resumed)
	}

	// 5. Temporal mode: must NOT auto-resume.
	cfgTemp := &config.Config{
		Cwd:         dir,
		SessionsDir: sessionsDir,
		Temporal:    true,
	}
	s5 := session.New(cfgTemp)
	resumed, err = resolveSession(cfgTemp, s5)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resumed {
		t.Fatal("expected resumed to be false when Temporal is true")
	}

	// 6. Isolated session in directory: auto-detects and loads isolated session
	cfgIso := &config.Config{
		Cwd:         dir,
		SessionsDir: sessionsDir,
		Isolated:    true,
	}
	sIso := session.New(cfgIso)
	sIso.AddUser("isolated question")
	if err := sIso.Save(); err != nil {
		t.Fatalf("save isolated: %v", err)
	}

	cfgDetect := &config.Config{
		Cwd:         dir,
		SessionsDir: sessionsDir,
	}
	sDetect := session.New(cfgDetect)
	resumed, err = resolveSession(cfgDetect, sDetect)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resumed {
		t.Fatal("expected auto-detected isolated session to be resumed")
	}
	if !cfgDetect.Isolated {
		t.Fatal("expected cfgDetect.Isolated to be set to true")
	}
	if sDetect.ID() != sIso.ID() {
		t.Fatalf("expected isolated session id %s, got %s", sIso.ID(), sDetect.ID())
	}
}

func TestStartupBannerTemporal(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:      "llama3.2:3b",
		OllamaHost: "http://localhost:11434",
		Temporal:   true,
	}
	// With ANSI (color terminal)
	banner := startupBanner(cfg, "session-123", false, tui.NewStyleForTest(true), nil)
	if !strings.Contains(banner, "\x1b[31m(temporal)\x1b[0m") {
		t.Fatalf("expected banner to contain red '(temporal)', got:\n%s", banner)
	}
	// Without ANSI (plain terminal)
	bannerPlain := startupBanner(cfg, "session-123", false, tui.Style{}, nil)
	if !strings.Contains(bannerPlain, "(temporal)") {
		t.Fatalf("expected plain banner to contain '(temporal)', got:\n%s", bannerPlain)
	}
}

func TestStartupBannerIsolated(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Model:      "llama3.2:3b",
		OllamaHost: "http://localhost:11434",
		Isolated:   true,
	}
	// With ANSI (color terminal)
	banner := startupBanner(cfg, "session-123", false, tui.NewStyleForTest(true), nil)
	if !strings.Contains(banner, "\x1b[33m(isolated)\x1b[0m") {
		t.Fatalf("expected banner to contain yellow '(isolated)', got:\n%s", banner)
	}
	// Without ANSI (plain terminal)
	bannerPlain := startupBanner(cfg, "session-123", false, tui.Style{}, nil)
	if !strings.Contains(bannerPlain, "(isolated)") {
		t.Fatalf("expected plain banner to contain '(isolated)', got:\n%s", bannerPlain)
	}
}

func TestHandleLegacyJevstyle(t *testing.T) {
	tests := []struct {
		name           string
		initial        string
		args           []string
		env            map[string]string
		wantOutSubstr  []string
		wantFileSubstr []string
		wantFileOmit   []string
		wantSecondRun  string
	}{
		{
			name:           "normal run auto-migrates once and stays silent on second load",
			initial:        "JEVSTYLE_V3_ENDPOINT=http://legacy:8765\nJEVSTYLE_MODEL=old-model\n",
			wantOutSubstr:  []string{"notice: migrated JEVSTYLE_V3_ENDPOINT to DECISION_ENDPOINT", "removed unsupported legacy keys (JEVSTYLE_MODEL)"},
			wantFileSubstr: []string{"DECISION_ENDPOINT=http://legacy:8765"},
			wantFileOmit:   []string{"JEVSTYLE_V3_ENDPOINT", "JEVSTYLE_MODEL"},
			wantSecondRun:  "",
		},
		{
			name:           "temporal run warns without modifying file",
			initial:        "JEVSTYLE_V3_ENDPOINT=http://legacy:8765\n",
			args:           []string{"--temporal"},
			wantOutSubstr:  []string{"warning: legacy JEVSTYLE_* keys (JEVSTYLE_V3_ENDPOINT)", "skipped in temporal mode"},
			wantFileSubstr: []string{"JEVSTYLE_V3_ENDPOINT=http://legacy:8765"},
			wantFileOmit:   []string{"DECISION_ENDPOINT"},
		},
		{
			name:          "legacy env var reports exact var name",
			initial:       "MODEL=qwen3:8b\n",
			env:           map[string]string{"JEVSTYLE_MODEL": "old-env"},
			wantOutSubstr: []string{"warning: legacy env var(s) JEVSTYLE_MODEL are no longer supported"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("HOME", tmp)
			t.Setenv("LOCALAPPDATA", tmp)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			cfgPath := filepath.Join(tmp, "vibe-coder.env")
			if err := os.WriteFile(cfgPath, []byte(tt.initial), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("VIBE_CODER_CONFIG", cfgPath)

			cfg, err := config.Load(tt.args)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			var buf bytes.Buffer
			handleLegacyJevstyle(cfg, &buf)
			got := buf.String()
			for _, sub := range tt.wantOutSubstr {
				if !strings.Contains(got, sub) {
					t.Fatalf("expected output to contain %q, got:\n%s", sub, got)
				}
			}

			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			content := string(raw)
			for _, sub := range tt.wantFileSubstr {
				if !strings.Contains(content, sub) {
					t.Fatalf("expected config file to contain %q, got:\n%s", sub, content)
				}
			}
			for _, omit := range tt.wantFileOmit {
				if strings.Contains(content, omit) {
					t.Fatalf("unexpected %q in config file:\n%s", omit, content)
				}
			}

			if len(tt.env) == 0 && len(tt.args) == 0 {
				cfg2, err := config.Load(tt.args)
				if err != nil {
					t.Fatalf("second Load: %v", err)
				}
				var buf2 bytes.Buffer
				handleLegacyJevstyle(cfg2, &buf2)
				if buf2.String() != tt.wantSecondRun {
					t.Fatalf("expected second run output %q, got %q", tt.wantSecondRun, buf2.String())
				}
			}
		})
	}
}
