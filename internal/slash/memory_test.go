package slash

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/agent"
	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// Ensure *agent.Agent always satisfies pagedMemoryAgent at compile time.
var _ pagedMemoryAgent = (*agent.Agent)(nil)

func newRealMemorySlashCtx(t *testing.T) (*Ctx, *bytes.Buffer, *agent.Agent) {
	t.Helper()
	tmp := t.TempDir()
	cfg := &config.Config{
		Model:         "llama3.2:3b",
		ContextWindow: 32768,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
		PermFile:      filepath.Join(tmp, "permissions.json"),
		UI:            "plain",
	}
	if err := os.MkdirAll(cfg.SessionsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	perm := permissions.NewManager(cfg)
	out := &bytes.Buffer{}
	ag := agent.New(cfg, nil, reg, perm, sess, tui.NewPlain(cfg))
	t.Cleanup(func() { ag.Close() })
	return &Ctx{
		Cfg:     cfg,
		Session: sess,
		Perm:    perm,
		Agent:   ag,
		Out:     out,
	}, out, ag
}

func TestMemorySlashCommandsAndResumeSync(t *testing.T) {
	t.Parallel()
	ctx, out, ag := newRealMemorySlashCtx(t)

	// 1. Default status is classic.
	handled, shouldExit, err := Dispatch(ctx, "/memory status")
	if err != nil || !handled || shouldExit {
		t.Fatalf("/memory status: handled=%t exit=%t err=%v", handled, shouldExit, err)
	}
	if !strings.Contains(out.String(), "classic") {
		t.Fatalf("expected classic status, got:\n%s", out.String())
	}

	// Seed conversation so enabling /memory hydrates nodes and saves metadata.
	ctx.Session.AddUser("Fix authentication token leak in auth.go")
	ctx.Session.AddAssistant("Investigating auth.go")

	out.Reset()
	if _, _, err := Dispatch(ctx, "/memory on pull"); err != nil {
		t.Fatalf("/memory on pull: %v", err)
	}
	if !strings.Contains(out.String(), "paged (pull)") {
		t.Fatalf("expected paged (pull) status, got:\n%s", out.String())
	}

	// /status reflects active context engine.
	out.Reset()
	if _, _, err := Dispatch(ctx, "/status"); err != nil {
		t.Fatalf("/status: %v", err)
	}
	if !strings.Contains(out.String(), "Context engine: paged (pull)") {
		t.Fatalf("expected Context engine row in /status, got:\n%s", out.String())
	}

	// /memory consolidate + /memory map + /memory search + /memory inspect.
	out.Reset()
	if _, _, err := Dispatch(ctx, "/memory consolidate"); err != nil {
		t.Fatalf("/memory consolidate: %v", err)
	}
	if !strings.Contains(out.String(), "episodes=1") {
		t.Fatalf("expected 1 consolidated episode, got:\n%s", out.String())
	}

	out.Reset()
	if _, _, err := Dispatch(ctx, "/memory map"); err != nil {
		t.Fatalf("/memory map: %v", err)
	}
	if !strings.Contains(out.String(), "EP-") {
		t.Fatalf("expected episode in /memory map, got:\n%s", out.String())
	}

	out.Reset()
	if _, _, err := Dispatch(ctx, "/memory search --all auth.go"); err != nil {
		t.Fatalf("/memory search: %v", err)
	}
	if !strings.Contains(out.String(), "EP-") {
		t.Fatalf("expected hit in /memory search, got:\n%s", out.String())
	}

	out.Reset()
	if _, _, err := Dispatch(ctx, "/memory inspect EP-0003"); err != nil {
		// Fall back to N-0001 if sequence differs.
		out.Reset()
		if _, _, err2 := Dispatch(ctx, "/memory inspect N-0001"); err2 != nil {
			t.Fatalf("/memory inspect failed: %v / %v", err, err2)
		}
	}
	if !strings.Contains(out.String(), "level=") {
		t.Fatalf("expected node details in /memory inspect, got:\n%s", out.String())
	}

	// Save session, start /new (returns to classic), then /resume back to paged session.
	savedID := ctx.Session.ID()
	out.Reset()
	if _, _, err := Dispatch(ctx, "/new"); err != nil {
		t.Fatalf("/new: %v", err)
	}
	if ag.PagedMemoryMode() != "classic" {
		t.Fatalf("expected /new to reset paged mode to classic, got %q", ag.PagedMemoryMode())
	}

	out.Reset()
	if _, _, err := Dispatch(ctx, "/resume "+savedID); err != nil {
		t.Fatalf("/resume %s: %v", savedID, err)
	}
	if ag.PagedMemoryMode() != "pull" {
		t.Fatalf("expected /resume to restore paged pull mode, got %q", ag.PagedMemoryMode())
	}

	// /memory off disables paged mode while preserving DB file.
	dbPath := ctx.Session.VMemDBPath()
	out.Reset()
	if _, _, err := Dispatch(ctx, "/memory off"); err != nil {
		t.Fatalf("/memory off: %v", err)
	}
	if ag.PagedMemoryMode() != "classic" {
		t.Fatalf("expected classic mode after /memory off, got %q", ag.PagedMemoryMode())
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("expected DB preserved after /memory off: %v", err)
	}

	// Verify SyncPagedContext error handling on non-paged mock doesn't panic.
	_ = ag.SyncPagedContext(context.Background())
}

func TestPromoteSyncsVMemFromMemoryToDisk(t *testing.T) {
	t.Parallel()
	ctx, out, ag := newRealMemorySlashCtx(t)
	ctx.Cfg.Temporal = true
	ctx.Session.AddUser("remember this temporal note")
	ctx.Session.AddAssistant("saved in memory for now")

	if _, _, err := Dispatch(ctx, "/memory on hybrid"); err != nil {
		t.Fatalf("/memory on hybrid: %v", err)
	}
	if got := ctx.Session.VMemDBPath(); got != ":memory:" {
		t.Fatalf("expected :memory: before promote, got %q", got)
	}

	out.Reset()
	if _, _, err := Dispatch(ctx, "/promote"); err != nil {
		t.Fatalf("/promote: %v", err)
	}
	if ctx.Cfg.Temporal {
		t.Fatal("expected Temporal to be false after /promote")
	}
	dbPath := ctx.Session.VMemDBPath()
	if dbPath == "" || dbPath == ":memory:" {
		t.Fatalf("expected on-disk vmem DB path after /promote, got %q", dbPath)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("expected promoted vmem DB file at %s: %v", dbPath, err)
	}
	out.Reset()
	if _, _, err := Dispatch(ctx, "/memory status"); err != nil {
		t.Fatalf("/memory status: %v", err)
	}
	if !strings.Contains(out.String(), dbPath) {
		t.Fatalf("expected /memory status to report promoted DB path %s, got:\n%s", dbPath, out.String())
	}
	if ag.PagedMemoryMode() != "hybrid" {
		t.Fatalf("expected hybrid mode preserved after /promote, got %q", ag.PagedMemoryMode())
	}
}
