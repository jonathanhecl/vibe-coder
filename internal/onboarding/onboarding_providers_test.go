package onboarding

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
)

// openAIModelsBody is the /v1/models payload every OpenAI-compatible server
// returns; names are arbitrary ids the server reports.
func openAIModelsBody(ids ...string) string {
	models := make([]string, 0, len(ids))
	for _, id := range ids {
		models = append(models, `{"id":"`+id+`","object":"model"}`)
	}
	return `{"object":"list","data":[` + strings.Join(models, ",") + `]}`
}

// TestRunFirstRunDetectsOpenAICompatibleServer checks the pasted-URL path: a URL
// without /v1 is probed as Ollama first, then retried as an OpenAI-compatible
// API, and the server is registered as a named provider bound to the main role.
func TestRunFirstRunDetectsOpenAICompatibleServer(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(openAIModelsBody("qwen3.5-4b-instruct", "llama-3.2-3b")))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	cfg := &config.Config{
		ConfigDir:  tmp,
		ConfigFile: filepath.Join(tmp, "vibe-coder.env"),
	}
	in := bytes.NewBufferString(strings.Join([]string{
		srv.URL, // pasted URL, no /v1: the wizard has to detect the protocol
		"",      // main model: the default (first reported)
	}, "\n") + "\n")
	out := &bytes.Buffer{}

	if err := RunFirstRun(context.Background(), cfg, "test", in, out); err != nil {
		t.Fatalf("RunFirstRun: %v", err)
	}

	binding := cfg.RoleModels[config.RoleMain]
	if binding.Provider == config.DefaultProviderName || binding.Provider == "" {
		t.Fatalf("expected a named provider, got %q", binding.Provider)
	}
	if cfg.Model != "qwen3.5-4b-instruct" {
		t.Fatalf("model mismatch: got %q", cfg.Model)
	}
	if !cfg.IsModelOpenAI() {
		t.Fatalf("expected the main model on an OpenAI-compatible endpoint, got %q", cfg.ModelProvider)
	}
	if want := srv.URL + "/v1"; cfg.ModelEndpoint != want {
		t.Fatalf("endpoint mismatch: got %q, want %q", cfg.ModelEndpoint, want)
	}
	if rendered := out.String(); !strings.Contains(rendered, "OpenAI-compatible") {
		t.Fatalf("expected the detected protocol in the output, got:\n%s", rendered)
	}

	saved := readSavedConfig(t, cfg)
	for _, want := range []string{
		"ROLE_MAIN_PROVIDER=" + binding.Provider,
		"ROLE_MAIN_MODEL=qwen3.5-4b-instruct",
		"PROVIDER_" + strings.ToUpper(binding.Provider) + "_KIND=openai",
		"PROVIDER_" + strings.ToUpper(binding.Provider) + "_ENDPOINT=" + srv.URL + "/v1",
	} {
		if !strings.Contains(saved, want) {
			t.Fatalf("expected %q in saved config, got:\n%s", want, saved)
		}
	}
	if strings.Contains(saved, "SIDECAR_MODEL") || strings.Contains(saved, "DECISION_MODEL") {
		t.Fatalf("first run must not bind other roles, got:\n%s", saved)
	}
}

// TestRunFirstRunOpenAIEndpointAsksForAPIKey covers a protected server: the
// probe fails with 401, the wizard asks for the key once, and the key is stored
// with the provider instead of being written into the transcript.
func TestRunFirstRunOpenAIEndpointAsksForAPIKey(t *testing.T) {
	t.Parallel()

	const key = "sk-local-test"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"missing api key"}}`))
			return
		}
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(openAIModelsBody("gpt-oss-20b")))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	tmp := t.TempDir()
	cfg := &config.Config{
		ConfigDir:  tmp,
		ConfigFile: filepath.Join(tmp, "vibe-coder.env"),
	}
	in := bytes.NewBufferString(strings.Join([]string{
		srv.URL + "/v1",
		key,
		"1",
	}, "\n") + "\n")
	out := &bytes.Buffer{}

	if err := RunFirstRun(context.Background(), cfg, "test", in, out); err != nil {
		t.Fatalf("RunFirstRun: %v", err)
	}
	if cfg.Model != "gpt-oss-20b" {
		t.Fatalf("model mismatch: got %q", cfg.Model)
	}
	binding := cfg.RoleModels[config.RoleMain]
	provider, ok := cfg.Provider(binding.Provider)
	if !ok {
		t.Fatalf("provider %q not registered", binding.Provider)
	}
	if provider.APIKey != key {
		t.Fatalf("expected the key stored with the provider, got %q", provider.APIKey)
	}
	if strings.Contains(out.String(), key) {
		t.Fatalf("the wizard must not echo the API key, got:\n%s", out.String())
	}
}

// TestRunFirstRunBackToMenuAfterBadURL exercises the recovery path: a dead URL,
// "m" to return to the list, then a working native Ollama host.
func TestRunFirstRunBackToMenuAfterBadURL(t *testing.T) {
	t.Setenv("VIBE_CODER_RAM_GB", "12")
	recommended := recommendedModel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/version":
			_, _ = w.Write([]byte(`{"version":"0.8.0"}`))
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"` + recommended + `","capabilities":["tools"]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	deadURL := dead.URL
	dead.Close()

	tmp := t.TempDir()
	cfg := &config.Config{
		ConfigDir:  tmp,
		ConfigFile: filepath.Join(tmp, "vibe-coder.env"),
	}
	in := bytes.NewBufferString(strings.Join([]string{
		deadURL, // dead server
		"m",     // back to the server list
		srv.URL, // working native Ollama
		"",      // main model: recommended
	}, "\n") + "\n")

	if err := RunFirstRun(context.Background(), cfg, "test", in, &bytes.Buffer{}); err != nil {
		t.Fatalf("RunFirstRun: %v", err)
	}
	if cfg.OllamaHost != srv.URL {
		t.Fatalf("host mismatch: got %q", cfg.OllamaHost)
	}
	if cfg.Model != recommended {
		t.Fatalf("model mismatch: got %q, want %q", cfg.Model, recommended)
	}
	if providers := cfg.ProviderNames(); len(providers) != 1 || providers[0] != config.DefaultProviderName {
		t.Fatalf("expected only the default provider, got %v", providers)
	}
}

// TestRunFirstRunLocalPresetKeepsConfiguredHost checks that Enter on the first
// menu entry connects to the Ollama host already resolved from env or CLI
// instead of forcing the built-in localhost back on the user.
func TestRunFirstRunLocalPresetKeepsConfiguredHost(t *testing.T) {
	t.Setenv("VIBE_CODER_RAM_GB", "12")
	recommended := recommendedModel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/version":
			_, _ = w.Write([]byte(`{"version":"0.8.0"}`))
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"` + recommended + `","capabilities":["tools"]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := &config.Config{
		ConfigDir:  t.TempDir(),
		ConfigFile: filepath.Join(t.TempDir(), "vibe-coder.env"),
		OllamaHost: srv.URL,
	}
	in := bytes.NewBufferString("\n\n") // local preset, then the recommended model

	if err := RunFirstRun(context.Background(), cfg, "test", in, &bytes.Buffer{}); err != nil {
		t.Fatalf("RunFirstRun: %v", err)
	}
	if cfg.OllamaHost != srv.URL {
		t.Fatalf("host mismatch: got %q", cfg.OllamaHost)
	}
	if cfg.Model != recommended {
		t.Fatalf("model mismatch: got %q, want %q", cfg.Model, recommended)
	}
	if binding := cfg.RoleModels[config.RoleMain]; binding.Provider != config.DefaultProviderName {
		t.Fatalf("expected the main role on the default provider, got %q", binding.Provider)
	}
}

func TestProviderPresetsAndLookup(t *testing.T) {
	t.Parallel()

	for _, p := range providerPresets {
		if p.Key == "" || p.Name == "" || p.Endpoint == "" || p.Provider == "" {
			t.Fatalf("incomplete preset: %+v", p)
		}
		if p.Kind == config.ProviderOpenAI && !config.IsOpenAIEndpoint(p.Endpoint) {
			t.Fatalf("openai preset %s needs a /v1 endpoint, got %q", p.Name, p.Endpoint)
		}
		if p.Kind == config.ProviderOllama && config.IsOpenAIEndpoint(p.Endpoint) {
			t.Fatalf("native preset %s must not use /v1, got %q", p.Name, p.Endpoint)
		}
	}

	cases := map[string]string{
		"2":         "LM Studio",
		"lm studio": "LM Studio",
		"lmstudio":  "LM Studio",
		"vllm":      "vLLM",
		"vLLM":      "vLLM",
		"llama.cpp": "llama.cpp",
		"omlx":      "oMLX",
		"strata":    "Strata",
		"ollama":    "Ollama",
	}
	for input, want := range cases {
		p, ok := findPreset(input)
		if !ok {
			t.Fatalf("findPreset(%q) found nothing", input)
		}
		if p.Name != want {
			t.Fatalf("findPreset(%q) = %q, want %q", input, p.Name, want)
		}
	}
	if _, ok := findPreset("http://localhost:8080/v1"); ok {
		t.Fatal("a URL must not be resolved as a preset")
	}
}

func TestEndpointForKind(t *testing.T) {
	t.Parallel()

	cases := []struct {
		endpoint string
		kind     config.ProviderKind
		want     string
	}{
		{"http://localhost:8000", config.ProviderOpenAI, "http://localhost:8000/v1"},
		{"http://localhost:8000/", config.ProviderOpenAI, "http://localhost:8000/v1"},
		{"http://localhost:8000/v1", config.ProviderOpenAI, "http://localhost:8000/v1"},
		{"http://localhost:8000/v1", config.ProviderOllama, "http://localhost:8000"},
		{"http://localhost:11434", config.ProviderOllama, "http://localhost:11434"},
	}
	for _, tc := range cases {
		if got := endpointForKind(tc.endpoint, tc.kind); got != tc.want {
			t.Fatalf("endpointForKind(%q, %s) = %q, want %q", tc.endpoint, tc.kind, got, tc.want)
		}
	}
}

func TestIsAuthFailure(t *testing.T) {
	t.Parallel()

	for _, msg := range []string{
		"openai server responded with status 401 Unauthorized",
		"openai list models failed (403 Forbidden): no",
		"missing API key",
	} {
		if !isAuthFailure(errors.New(msg)) {
			t.Fatalf("expected %q to be an auth failure", msg)
		}
	}
	if isAuthFailure(errors.New("dial tcp 127.0.0.1:8000: connect: connection refused")) {
		t.Fatal("a connection error is not an auth failure")
	}
}

func readSavedConfig(t *testing.T, cfg *config.Config) string {
	t.Helper()
	data, err := os.ReadFile(cfg.ConfigFile)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	return string(data)
}
