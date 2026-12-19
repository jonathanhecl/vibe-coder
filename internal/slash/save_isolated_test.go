package slash

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/session"
)

// TestSaveInIsolatedSessionStaysInTheFolder pins the behaviour of /save inside
// an isolated run: the transcript (and the soul riding in its metadata) lands
// in the working directory, the shared config file is left untouched, and
// /save --global is the explicit escape hatch for settings.
func TestSaveInIsolatedSessionStaysInTheFolder(t *testing.T) {
	home := t.TempDir()
	projectDir := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("VIBE_CODER_ISOLATED", "")
	t.Setenv("ISOLATED", "")
	t.Setenv("OLLAMA_HOST", "http://127.0.0.1:1")
	configPath := filepath.Join(home, "cfg.env")
	t.Setenv("VIBE_CODER_CONFIG", configPath)
	t.Chdir(projectDir)

	cfg, err := config.Load([]string{"--isolated"})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.Isolated {
		t.Fatal("expected an isolated config")
	}
	cfg.Soul = "Eres feliz y entusiasta."

	s := session.New(cfg)
	s.AddUser("hello")
	var out bytes.Buffer
	ctx := &Ctx{Cfg: cfg, Session: s, Agent: &fakePlanAgent{}, Out: &out}

	handled, shouldExit, err := Dispatch(ctx, "/save")
	if err != nil || !handled || shouldExit {
		t.Fatalf("unexpected /save result: handled=%t exit=%t err=%v", handled, shouldExit, err)
	}
	if !strings.Contains(out.String(), "Saved isolated session") {
		t.Errorf("expected the message to name the isolated session, got %q", out.String())
	}
	if !strings.Contains(out.String(), "Global settings untouched") {
		t.Errorf("expected the message to say the global settings stay untouched, got %q", out.String())
	}

	sessionPath := filepath.Join(projectDir, config.IsolatedSessionFileName)
	info, err := os.Stat(sessionPath)
	if err != nil {
		t.Fatalf("expected the transcript at %s: %v", sessionPath, err)
	}
	if info.Size() == 0 {
		t.Errorf("expected a non-empty transcript at %s", sessionPath)
	}
	if !session.HasIsolatedSession(projectDir) {
		t.Error("expected the folder to keep detecting the isolated session")
	}
	if _, err := os.Stat(configPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("isolated /save must not write the shared config file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectDir, ".vibe-isolated.env")); !errors.Is(err, os.ErrNotExist) {
		t.Error("an isolated run must not keep a settings file in the folder")
	}
	if !cfg.Isolated {
		t.Error("saving must not leave the isolated mode")
	}
	for _, name := range []string{".config", ".local"} {
		if _, err := os.Stat(filepath.Join(home, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("isolated /save must not create %s under the home directory", name)
		}
	}

	// /save --global is the explicit escape hatch: it writes the shared config
	// (soul included) and still keeps the transcript in the folder.
	out.Reset()
	handled, shouldExit, err = Dispatch(ctx, "/save --global")
	if err != nil || !handled || shouldExit {
		t.Fatalf("unexpected /save --global result: handled=%t exit=%t err=%v", handled, shouldExit, err)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("expected the shared config after /save --global: %v", err)
	}
	if !strings.Contains(string(raw), "SOUL="+cfg.Soul) {
		t.Errorf("expected the soul in the shared config, got:\n%s", raw)
	}
	if !strings.Contains(out.String(), "still isolated in "+projectDir) {
		t.Errorf("expected the message to say where the session stays isolated, got %q", out.String())
	}
}

func TestSaveScopeMessages(t *testing.T) {
	cases := []struct {
		name     string
		isolated bool
		temporal bool
		messages bool
		cmd      string
		wants    []string
	}{
		{
			name:     "permanent with messages",
			messages: true,
			cmd:      "/save",
			wants:    []string{"Saved session", "global settings", "cfg.env"},
		},
		{
			name:  "permanent without messages",
			cmd:   "/save",
			wants: []string{"Saved global settings", "cfg.env"},
		},
		{
			name:     "temporal",
			temporal: true,
			messages: true,
			cmd:      "/save",
			wants:    []string{"Saved global settings", "cfg.env", "Temporal session not saved"},
		},
		{
			name:     "isolated session-only with messages",
			isolated: true,
			messages: true,
			cmd:      "/save",
			wants:    []string{"Saved isolated session", "Session-only save", "Global settings untouched", "/save --global", "cfg.env"},
		},
		{
			name:     "isolated session-only empty",
			isolated: true,
			cmd:      "/save",
			wants:    []string{"Isolated session has no messages yet", "Session-only save", "Global settings untouched", "/save --global", "cfg.env"},
		},
		{
			name:     "isolated global with messages",
			isolated: true,
			messages: true,
			cmd:      "/save --global",
			wants:    []string{"Saved isolated session", "global settings", "cfg.env", "still isolated in"},
		},
		{
			name:     "isolated global empty",
			isolated: true,
			cmd:      "/save --global",
			wants:    []string{"Saved global settings", "cfg.env", "still isolated in"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			projectDir := t.TempDir()
			sessionsDir := filepath.Join(home, "sessions")
			if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(home, "cfg.env")
			cfg := &config.Config{
				Cwd:         projectDir,
				ConfigDir:   home,
				ConfigFile:  configPath,
				SessionsDir: sessionsDir,
				Isolated:    tc.isolated,
				Temporal:    tc.temporal,
				OllamaHost:  "http://localhost:11434",
				Model:       "qwen3.5:4b",
				Providers: map[string]config.Provider{
					config.DefaultProviderName: {
						Name:     config.DefaultProviderName,
						Kind:     config.ProviderOllama,
						Endpoint: "http://localhost:11434",
					},
				},
				RoleModels: map[config.Role]config.RoleModel{
					config.RoleMain: {Provider: config.DefaultProviderName, Model: "qwen3.5:4b"},
				},
			}
			s := session.New(cfg)
			if tc.messages {
				s.AddUser("hello")
			}
			var out bytes.Buffer
			ctx := &Ctx{Cfg: cfg, Session: s, Agent: &fakePlanAgent{}, Out: &out}

			if _, _, err := Dispatch(ctx, tc.cmd); err != nil {
				t.Fatalf("%s returned error: %v", tc.cmd, err)
			}
			got := out.String()
			for _, want := range tc.wants {
				if !strings.Contains(got, want) {
					t.Errorf("%s output missing %q: %q", tc.cmd, want, got)
				}
			}
		})
	}
}
