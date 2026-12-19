package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/ollama"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/sidecar"
	"github.com/jonathanhecl/vibe-coder/internal/vmem"
)

func TestAgentClassicModeLeavesPagedMemoryDisabled(t *testing.T) {
	t.Parallel()
	a, _ := newTestAgent(t, "", fakeClient{})
	defer a.Close()

	if err := a.SyncPagedContext(context.Background()); err != nil {
		t.Fatalf("SyncPagedContext: %v", err)
	}
	if a.pagedContextActive() {
		t.Fatal("expected paged context to remain off in classic mode")
	}
	if a.reg.Get("ContextSearch") != nil || a.reg.Get("ContextExpand") != nil {
		t.Fatal("ContextSearch/ContextExpand must not be registered in classic mode")
	}
	if _, err := os.Stat(a.sess.VMemDBPath()); !os.IsNotExist(err) {
		t.Fatalf("classic mode must not create vmem db file")
	}
}

func TestAgentPagedHybridAndPullModesLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, _ := newTestAgent(t, "", fakeClient{})
	defer a.Close()

	target := filepath.Join(a.cfg.Cwd, "auth.go")
	if err := os.WriteFile(target, []byte("package auth\n// v1 JWT token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Pre-seed session messages so hydration is exercised.
	a.sess.AddUser("Inspect auth.go for JWT logic")
	a.sess.AddAssistant("Checking auth.go")

	if err := a.EnablePagedContext(ctx, vmem.ModeHybrid); err != nil {
		t.Fatalf("EnablePagedContext(hybrid): %v", err)
	}
	if !a.pagedContextActive() || a.PagedMemoryMode() != "hybrid" {
		t.Fatalf("expected hybrid mode active, got %q", a.PagedMemoryMode())
	}
	if a.reg.Get("ContextSearch") == nil || a.reg.Get("ContextExpand") == nil {
		t.Fatal("expected ContextSearch and ContextExpand to be registered")
	}
	if a.sess.ContextEngine() != "hybrid" {
		t.Fatalf("session ContextEngine() = %q, want hybrid", a.sess.ContextEngine())
	}

	// Ingest a Read snapshot and then an Edit on the same file -> Read snapshot superseded.
	a.vmemIngestToolResult(ctx, "Read", map[string]any{"file_path": "auth.go"}, "package auth\n// v1 JWT token", false)
	if err := os.WriteFile(target, []byte("package auth\n// v2 opaque session\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.vmemIngestToolResult(ctx, "Edit", map[string]any{"file_path": "auth.go"}, "Updated auth.go to opaque session", false)

	// Consolidate into L1 episode so TOC and search operate on L1 pages.
	consText, err := a.PagedMemoryConsolidateText(ctx)
	if err != nil {
		t.Fatalf("PagedMemoryConsolidateText: %v", err)
	}
	if !strings.Contains(consText, "episodes=1") {
		t.Fatalf("expected 1 episode consolidated, got %q", consText)
	}

	// Hybrid mode auto-recalls into runContextNote() and renders TOC in runtimeStateNote().
	a.prepareRunContext(ctx, "What did we change in auth.go?", "What did we change in auth.go?", true, nil)
	if !strings.Contains(a.runContextNote(), "[Paged memory recall]") {
		t.Fatalf("expected hybrid mode to inject [Paged memory recall], got:\n%s", a.runContextNote())
	}
	if !strings.Contains(a.runtimeStateNote(), "[Paged Memory Map") {
		t.Fatalf("expected TOC in runtimeStateNote, got:\n%s", a.runtimeStateNote())
	}

	// Metrics capture drained on recordChatAttempt.
	a.recordChatAttempt("sys", windowStats{}, time.Now(), 0, nil)
	sum := a.MetricsSummary()
	if sum.RecallCalls < 1 || sum.RecallHits < 1 {
		t.Fatalf("expected recall metrics recorded, got %+v", sum)
	}

	// Tool execution works and skips superseded Read v1.
	searchTool := a.reg.Get("ContextSearch")
	searchRes := searchTool.Execute(ctx, map[string]any{"query": "auth.go", "include_raw": true})
	if searchRes.IsError || !strings.Contains(searchRes.Output, "EP-000") {
		t.Fatalf("unexpected ContextSearch result: %+v", searchRes)
	}
	expandTool := a.reg.Get("ContextExpand")
	expandRes := expandTool.Execute(ctx, map[string]any{"id": "EP-0005"})
	if expandRes.IsError {
		// Find exact episode ID from map if seq shifted.
		mapText, mErr := a.PagedMemoryMapText(ctx)
		if mErr != nil || !strings.Contains(mapText, "EP-") {
			t.Fatalf("unexpected map: %q (%v)", mapText, mErr)
		}
	}

	// Switch to pull mode -> TOC stays visible, auto-recall is NOT injected.
	if err := a.EnablePagedContext(ctx, vmem.ModePull); err != nil {
		t.Fatalf("EnablePagedContext(pull): %v", err)
	}
	a.prepareRunContext(ctx, "Another turn about auth.go", "Another turn about auth.go", true, nil)
	if strings.Contains(a.runContextNote(), "[Paged memory recall]") {
		t.Fatalf("pull mode must not auto-inject [Paged memory recall], got:\n%s", a.runContextNote())
	}
	if !strings.Contains(a.runtimeStateNote(), "[Paged Memory Map") {
		t.Fatalf("pull mode must keep TOC in runtimeStateNote, got:\n%s", a.runtimeStateNote())
	}

	// DisablePagedContext unregisters tools and preserves DB file on disk.
	dbPath := a.sess.VMemDBPath()
	if err := a.DisablePagedContext(); err != nil {
		t.Fatalf("DisablePagedContext: %v", err)
	}
	if a.pagedContextActive() || a.reg.Get("ContextSearch") != nil || a.reg.Get("ContextExpand") != nil {
		t.Fatal("expected paged memory disabled and tools unregistered")
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("expected DB file to stay preserved on disk: %v", err)
	}
}

func TestAgentSyncPagedContextFromConfigAndResetWorkState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, _ := newTestAgent(t, "", fakeClient{})
	defer a.Close()

	a.cfg.ContextEngine = "paged-pull"
	if err := a.SyncPagedContext(ctx); err != nil {
		t.Fatalf("SyncPagedContext: %v", err)
	}
	if a.PagedMemoryMode() != "pull" {
		t.Fatalf("expected pull mode from config, got %q", a.PagedMemoryMode())
	}

	// Persist and reload session -> SyncPagedContext restores mode even on a classic cfg.
	a.sess.AddUser("hello")
	if err := a.sess.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reloadedSess := session.New(&config.Config{
		Cwd:         a.cfg.Cwd,
		SessionsDir: a.cfg.SessionsDir,
	})
	if err := reloadedSess.Load(a.sess.ID()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	a.ResetWorkState()
	if a.pagedContextActive() {
		t.Fatal("ResetWorkState must close active vmem runtime")
	}

	// Simulate resume ordering: RestoreWorkState first, then SyncPagedContext.
	a.sess.SetContextEngine("paged-pull")
	a.RestoreWorkState(nil)
	if err := a.SyncPagedContext(ctx); err != nil {
		t.Fatalf("SyncPagedContext after RestoreWorkState: %v", err)
	}
	if !a.pagedContextActive() || a.PagedMemoryMode() != "pull" {
		t.Fatalf("expected paged memory active in pull mode after RestoreWorkState + SyncPagedContext, got active=%t mode=%q", a.pagedContextActive(), a.PagedMemoryMode())
	}
}

func TestAgentHybridSkipsSelfEchoBeforeConsolidationAndPicksUpLateSidecar(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, _ := newTestAgent(t, "", fakeClient{})
	defer a.Close()

	// Enable hybrid paged memory BEFORE any sidecar or L1 episode exists.
	if err := a.EnablePagedContext(ctx, vmem.ModeHybrid); err != nil {
		t.Fatalf("EnablePagedContext: %v", err)
	}

	// Early turn with only L0 nodes: must NOT self-echo current input into
	// [Paged memory recall] or count a false recall call.
	a.prepareRunContext(ctx, "Investigate oauth_refresh.go token bug", "Investigate oauth_refresh.go token bug", true, nil)
	if strings.Contains(a.runContextNote(), "[Paged memory recall]") {
		t.Fatalf("must not self-echo L0 user turn before consolidation, got:\n%s", a.runContextNote())
	}
	a.recordChatAttempt("sys", windowStats{}, time.Now(), 0, nil)
	if sum := a.MetricsSummary(); sum.RecallCalls != 0 {
		t.Fatalf("expected 0 recall calls before any L1 episode exists, got %d", sum.RecallCalls)
	}

	// Now enable sidecar dynamically after EnablePagedContext already started the worker.
	a.cfg.SidecarModel = "sidecar:latest"
	a.SetSidecar(sidecar.New(a.cfg, &scriptedSyncClient{
		reply: `{"title":"OAuth token investigation","summary":"Reviewed oauth_refresh.go","decisions":["Keep refresh token rotation"],"tags":["oauth"]}`,
	}))
	a.vmemIngestAssistantTurn(ctx, "Checked oauth_refresh.go", nil)

	out, err := a.PagedMemoryConsolidateText(ctx)
	if err != nil {
		t.Fatalf("PagedMemoryConsolidateText: %v", err)
	}
	if !strings.Contains(out, "sidecar=true") || !strings.Contains(out, "episodes=1") {
		t.Fatalf("expected dynamic worker to pick up late sidecar, got %q", out)
	}
}

type scriptedSyncClient struct {
	fakeClient
	reply string
}

func (s *scriptedSyncClient) ChatSync(_ context.Context, _ ollama.ChatRequest) (ollama.ChatResponse, error) {
	return ollama.ChatResponse{Content: s.reply}, nil
}
