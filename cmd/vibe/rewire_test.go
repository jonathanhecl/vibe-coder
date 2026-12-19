package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/agent"
	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/slash"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

func newOpenAIStub(t *testing.T, reply string) (*httptest.Server, *[]string, *[]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var models []string
	var authHeaders []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"id": "gpt-live"}},
			})
		case "/v1/chat/completions":
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			models = append(models, body.Model)
			authHeaders = append(authHeaders, r.Header.Get("Authorization"))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			chunk := map[string]any{
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{"content": reply},
				}},
			}
			data, _ := json.Marshal(chunk)
			_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &models, &authHeaders, &mu
}

func newOllamaTagsStub(t *testing.T, modelName string) (*httptest.Server, *int, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	chatHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []map[string]any{
					{"name": modelName, "capabilities": []string{"completion", "tools"}},
				},
			})
		case "/api/show":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []string{"completion", "tools"},
			})
		case "/api/chat":
			mu.Lock()
			chatHits++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message": map[string]any{"role": "assistant", "content": "old ollama"},
				"done":    true,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &chatHits, &mu
}

func TestProviderRewireHotSwapsMainAndEdits(t *testing.T) {
	oldOllama, oldHits, oldMu := newOllamaTagsStub(t, "old-model:7b")
	newOllama, _, _ := newOllamaTagsStub(t, "new-local:7b")
	openaiSrv, seenModels, seenAuth, openaiMu := newOpenAIStub(t, "hello from live openai")

	tmp := t.TempDir()
	cfg := &config.Config{
		OllamaHost:    oldOllama.URL,
		Model:         "old-model:7b",
		ContextWindow: 4096,
		MaxTokens:     128,
		Temperature:   0.2,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
		StateDir:      filepath.Join(tmp, "state"),
		ConfigDir:     tmp,
		ConfigFile:    filepath.Join(tmp, "vibe-coder.env"),
		Providers: map[string]config.Provider{
			config.DefaultProviderName: {
				Name:     config.DefaultProviderName,
				Kind:     config.ProviderOllama,
				Endpoint: oldOllama.URL,
			},
		},
		RoleModels: map[config.Role]config.RoleModel{
			config.RoleMain: {Provider: config.DefaultProviderName, Model: "old-model:7b"},
		},
	}

	mainClient := createLLMClient(cfg.EffectiveModelEndpoint(), cfg.ModelApiKey, cfg.IsModelOpenAI())
	sess := session.New(cfg)
	sess.SetClient(mainClient)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	sub := tools.NewSubAgentTool(cfg, mainClient)
	reg.Register(sub)
	reg.Register(tools.NewDescribeImageTool(cfg, mainClient, nil))
	reg.Register(tools.NewScreenshotTool(cfg, mainClient, nil))
	perm := permissions.NewManager(cfg)
	ui := tui.NewPlain()
	t.Cleanup(ui.Stop)
	uiBox := newUIHolder(ui)
	ag := agent.New(cfg, mainClient, reg, perm, sess, ui)
	t.Cleanup(ag.Close)

	var out bytes.Buffer
	slashCtx := &slash.Ctx{
		Cfg:           cfg,
		Session:       sess,
		Perm:          perm,
		Agent:         ag,
		Client:        mainClient,
		Models:        mainClient,
		DefaultLister: mainClient,
		Out:           &out,
	}
	slashCtx.OnProvidersChange = makeProviderRewirer(cfg, ag, sess, perm, reg, uiBox, slashCtx)

	// Switch main to a brand-new OpenAI-compatible provider mid-session.
	for _, cmd := range []string{
		"/provider add custom " + openaiSrv.URL + "/v1",
		"/provider custom key sk-live",
		"/setmodel custom main gpt-live",
	} {
		if _, _, err := slash.Dispatch(slashCtx, cmd); err != nil {
			t.Fatalf("%s failed: %v", cmd, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := ag.Run(ctx, "hi"); err != nil {
		t.Fatalf("ag.Run after live switch failed: %v", err)
	}

	oldMu.Lock()
	gotOldHits := *oldHits
	oldMu.Unlock()
	if gotOldHits != 0 {
		t.Fatalf("expected 0 chat requests to original ollama server, got %d", gotOldHits)
	}

	openaiMu.Lock()
	modelsCopy := append([]string(nil), (*seenModels)...)
	authCopy := append([]string(nil), (*seenAuth)...)
	openaiMu.Unlock()
	if len(modelsCopy) == 0 || modelsCopy[0] != "gpt-live" {
		t.Fatalf("expected new openai server to receive gpt-live, got %v", modelsCopy)
	}
	if len(authCopy) == 0 || authCopy[0] != "Bearer sk-live" {
		t.Fatalf("expected Bearer sk-live header, got %v", authCopy)
	}

	// Update API key in place and confirm the next request uses the new key.
	if _, _, err := slash.Dispatch(slashCtx, "/provider custom key sk-updated"); err != nil {
		t.Fatalf("update key failed: %v", err)
	}
	if err := ag.Run(ctx, "again"); err != nil {
		t.Fatalf("ag.Run after key update failed: %v", err)
	}
	openaiMu.Lock()
	lastAuth := (*seenAuth)[len(*seenAuth)-1]
	openaiMu.Unlock()
	if lastAuth != "Bearer sk-updated" {
		t.Fatalf("expected updated Bearer key, got %q", lastAuth)
	}

	// Edit the default ollama endpoint and confirm /models hits the new server.
	out.Reset()
	if _, _, err := slash.Dispatch(slashCtx, "/provider ollama endpoint "+newOllama.URL); err != nil {
		t.Fatalf("update ollama endpoint failed: %v", err)
	}
	out.Reset()
	if _, _, err := slash.Dispatch(slashCtx, "/models ollama"); err != nil {
		t.Fatalf("/models ollama failed: %v", err)
	}
	if !strings.Contains(out.String(), "new-local:7b") {
		t.Fatalf("expected /models ollama to hit new server, got:\n%s", out.String())
	}
}

func TestProviderRewireSecondaryRolesAndTypedNilClear(t *testing.T) {
	ollamaSrv, _, _ := newOllamaTagsStub(t, "main:7b")
	decSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer decSrv.Close()

	tmp := t.TempDir()
	cfg := &config.Config{
		OllamaHost:    ollamaSrv.URL,
		Model:         "main:7b",
		ContextWindow: 4096,
		Cwd:           tmp,
		SessionsDir:   filepath.Join(tmp, "sessions"),
		StateDir:      filepath.Join(tmp, "state"),
		ConfigDir:     tmp,
		ConfigFile:    filepath.Join(tmp, "vibe-coder.env"),
		Providers: map[string]config.Provider{
			config.DefaultProviderName: {
				Name:     config.DefaultProviderName,
				Kind:     config.ProviderOllama,
				Endpoint: ollamaSrv.URL,
			},
			"dec": {
				Name:     "dec",
				Kind:     config.ProviderOpenAI,
				Endpoint: decSrv.URL + "/v1",
				APIKey:   "dec-key",
			},
		},
		RoleModels: map[config.Role]config.RoleModel{
			config.RoleMain: {Provider: config.DefaultProviderName, Model: "main:7b"},
		},
	}

	mainClient := createLLMClient(cfg.EffectiveModelEndpoint(), cfg.ModelApiKey, cfg.IsModelOpenAI())
	sess := session.New(cfg)
	reg := tools.NewRegistry()
	reg.RegisterDefaults()
	reg.Register(tools.NewSubAgentTool(cfg, mainClient))
	reg.Register(tools.NewDescribeImageTool(cfg, mainClient, nil))
	reg.Register(tools.NewScreenshotTool(cfg, mainClient, nil))
	perm := permissions.NewManager(cfg)
	ui := tui.NewPlain()
	t.Cleanup(ui.Stop)
	uiBox := newUIHolder(ui)
	ag := agent.New(cfg, mainClient, reg, perm, sess, ui)
	t.Cleanup(ag.Close)

	var out bytes.Buffer
	slashCtx := &slash.Ctx{
		Cfg:           cfg,
		Session:       sess,
		Perm:          perm,
		Agent:         ag,
		Client:        mainClient,
		Models:        mainClient,
		DefaultLister: mainClient,
		Out:           &out,
	}
	slashCtx.OnProvidersChange = makeProviderRewirer(cfg, ag, sess, perm, reg, uiBox, slashCtx)

	for _, cmd := range []string{
		"/setmodel dec decision judge-1",
		"/setmodel dec vision see-1",
		"/setmodel dec sidecar small-1",
		"/setmodel dec rabbit fast-1",
	} {
		if _, _, err := slash.Dispatch(slashCtx, cmd); err != nil {
			t.Fatalf("%s failed: %v", cmd, err)
		}
	}
	if ag.Decider() == nil {
		t.Fatal("expected ag.Decider() to be wired after binding decision")
	}
	if perm.SafetyDecider() == nil {
		t.Fatal("expected perm.SafetyDecider() to be wired after binding decision")
	}

	// Clearing decision must install an untyped nil (never a typed (*decision.Client)(nil)).
	if _, _, err := slash.Dispatch(slashCtx, "/setmodel decision off"); err != nil {
		t.Fatalf("clear decision failed: %v", err)
	}
	if ag.Decider() != nil {
		t.Fatalf("expected ag.Decider() == nil after clearing decision, got %#v", ag.Decider())
	}
	if perm.SafetyDecider() != nil {
		t.Fatalf("expected perm.SafetyDecider() == nil after clearing decision, got %#v", perm.SafetyDecider())
	}
}
