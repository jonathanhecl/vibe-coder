package onboarding

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/ollama"
	"github.com/jonathanhecl/vibe-coder/internal/openai"
)

// errBackToMenu unwinds connect() so the wizard can show the server list again.
var errBackToMenu = errors.New("back to the server list")

// preset is a model server the wizard can configure in one step. Provider is
// the registry name the endpoint is stored under; the default provider keeps
// the native Ollama host.
type preset struct {
	Key      string
	Name     string
	Provider string
	Kind     config.ProviderKind
	Endpoint string
	Detail   string
}

// providerPresets lists the servers most people run locally. Endpoints are the
// documented defaults: llama.cpp moved to 9931 in October 2026, and Strata
// serves its OpenAI-compatible API on 8080 like llama.cpp used to.
var providerPresets = []preset{
	{Key: "1", Name: "Ollama", Provider: config.DefaultProviderName, Kind: config.ProviderOllama, Endpoint: defaultOllamaHost, Detail: "pulls models on demand"},
	{Key: "2", Name: "LM Studio", Provider: "lmstudio", Kind: config.ProviderOpenAI, Endpoint: "http://localhost:1234/v1", Detail: "start the server in the app"},
	{Key: "3", Name: "llama.cpp", Provider: "llamacpp", Kind: config.ProviderOpenAI, Endpoint: "http://127.0.0.1:9931/v1", Detail: "llama-server, port 9931"},
	{Key: "4", Name: "oMLX", Provider: "omlx", Kind: config.ProviderOpenAI, Endpoint: "http://127.0.0.1:8000/v1", Detail: "omlx serve, Apple Silicon"},
	{Key: "5", Name: "Strata", Provider: "strata", Kind: config.ProviderOpenAI, Endpoint: "http://127.0.0.1:8080/v1", Detail: "Strata app or strata launch"},
	{Key: "6", Name: "vLLM", Provider: "vllm", Kind: config.ProviderOpenAI, Endpoint: "http://localhost:8000/v1", Detail: "vllm serve <model>"},
}

// serverChoice is the server the wizard settled on, before it is written to the
// configuration.
type serverChoice struct {
	Name     string
	Provider string
	Kind     config.ProviderKind
	Endpoint string
	APIKey   string
	Version  string
	Custom   bool
}

func (c serverChoice) native() bool {
	return c.Kind != config.ProviderOpenAI
}

func (c serverChoice) protocol() string {
	if c.native() {
		return "Ollama API"
	}
	return "OpenAI-compatible"
}

// selectProvider picks and connects a model server: a numbered preset, the
// local Ollama on Enter, or any pasted URL.
func (w *wizard) selectProvider(ctx context.Context) (serverChoice, llm.Client, []llm.Model, error) {
	for {
		w.section(1, 2, "Connect a model server")
		w.providerTable(w.serverRows())
		w.hint("Pick a number, press Enter for local Ollama, or paste a URL.")
		raw, err := w.prompt(ctx, "Server [Enter/1-6/c or URL]: ")
		if err != nil {
			return serverChoice{}, nil, nil, err
		}
		choice, err := w.resolveServerInput(ctx, raw)
		if err != nil {
			if errors.Is(err, ErrInterrupted) {
				return serverChoice{}, nil, nil, err
			}
			w.warn(err.Error())
			continue
		}
		choice, client, models, err := w.connect(ctx, choice)
		switch {
		case errors.Is(err, errBackToMenu):
			continue
		case err != nil:
			return serverChoice{}, nil, nil, err
		}
		return choice, client, models, nil
	}
}

func (w *wizard) serverRows() []providerRow {
	rows := make([]providerRow, 0, len(providerPresets)+1)
	for _, p := range providerPresets {
		rows = append(rows, providerRow{
			Key:      p.Key,
			Name:     p.Name,
			Endpoint: w.presetEndpoint(p),
			Detail:   p.Detail,
		})
	}
	rows = append(rows, providerRow{
		Key:      "c",
		Name:     "Another URL",
		Endpoint: "http://host:port/v1",
		Detail:   "any Ollama or OpenAI-compatible host",
	})
	return rows
}

// presetEndpoint keeps the local Ollama preset on the host the runtime already
// resolved (env or CLI), instead of forcing the built-in default back on it.
func (w *wizard) presetEndpoint(p preset) string {
	if p.Provider == config.DefaultProviderName && w.localHost != "" {
		return w.localHost
	}
	return p.Endpoint
}

func (w *wizard) resolveServerInput(ctx context.Context, raw string) (serverChoice, error) {
	raw = strings.TrimSpace(raw)
	switch {
	case raw == "":
		return w.presetChoice(providerPresets[0]), nil
	case strings.EqualFold(raw, "c"):
		value, err := w.prompt(ctx, "Server URL (example: http://localhost:8000/v1): ")
		if err != nil {
			return serverChoice{}, err
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return serverChoice{}, fmt.Errorf("server URL cannot be empty")
		}
		return customChoice(value), nil
	}
	if p, ok := findPreset(raw); ok {
		return w.presetChoice(p), nil
	}
	if _, err := strconv.Atoi(raw); err == nil {
		return serverChoice{}, fmt.Errorf("pick a number from 1 to %d, or paste a URL", len(providerPresets))
	}
	// Accept a URL or host:port pasted directly at the choice prompt.
	return customChoice(raw), nil
}

// findPreset matches a preset by key or by name, so "2", "lm studio" and
// "lmstudio" all reach LM Studio.
func findPreset(raw string) (preset, bool) {
	key := strings.TrimSpace(raw)
	name := normalizeChoiceName(key)
	for _, p := range providerPresets {
		if p.Key == key || normalizeChoiceName(p.Name) == name {
			return p, true
		}
	}
	return preset{}, false
}

func normalizeChoiceName(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	replacer := strings.NewReplacer(" ", "", ".", "", "-", "", "_", "")
	return replacer.Replace(value)
}

func (w *wizard) presetChoice(p preset) serverChoice {
	return serverChoice{
		Name:     p.Name,
		Provider: p.Provider,
		Kind:     p.Kind,
		Endpoint: w.presetEndpoint(p),
	}
}

// customChoice accepts a pasted URL. The protocol is only a guess here: connect
// probes it and falls back to the other API when the guess does not answer.
func customChoice(raw string) serverChoice {
	endpoint := normalizeHost(raw)
	return serverChoice{
		Name:     "Custom server",
		Kind:     config.KindForEndpoint(endpoint),
		Endpoint: endpoint,
		Custom:   true,
	}
}

// connect probes the server, asking for an API key when it answers 401/403 and
// switching protocol when a pasted URL speaks the other API.
func (w *wizard) connect(ctx context.Context, choice serverChoice) (serverChoice, llm.Client, []llm.Model, error) {
	authTried := false
	for {
		client := w.clientFor(choice)
		version, models, err := w.probeServer(ctx, client)
		if err == nil {
			choice.Version = version
			if choice.native() {
				models = w.resolveModelCapabilities(ctx, client, models)
			}
			w.good(connectedMessage(choice, version))
			if len(models) == 0 {
				w.warn("The server is up but reports no models. Load one, then pick the main model.")
			}
			return choice, client, models, nil
		}

		if isAuthFailure(err) && !authTried {
			w.warn(fmt.Sprintf("%s wants an API key.", choice.Name))
			key, keyErr := w.promptSecret(ctx, "API key (Enter to skip): ")
			if keyErr != nil {
				return serverChoice{}, nil, nil, keyErr
			}
			if key = strings.TrimSpace(key); key != "" {
				choice.APIKey = key
				authTried = true
				continue
			}
		}

		if alt, altClient, altModels, ok := w.detectOtherProtocol(ctx, choice); ok {
			w.subtle("Detected " + alt.protocol() + ".")
			return alt, altClient, altModels, nil
		}

		w.warn(fmt.Sprintf("Could not reach %s at %s: %s", choice.Name, choice.Endpoint, friendlyError(err)))
		w.hint("Is the server running and listening on that port?")
		next, promptErr := w.prompt(ctx, "Server URL [Enter to retry, m for the menu]: ")
		if promptErr != nil {
			return serverChoice{}, nil, nil, promptErr
		}
		switch next = strings.TrimSpace(next); strings.ToLower(next) {
		case "":
			continue
		case "m":
			return serverChoice{}, nil, nil, errBackToMenu
		default:
			choice = customChoice(next)
			authTried = false
		}
	}
}

// detectOtherProtocol retries a pasted URL against the API it was not guessed
// to speak, which makes "localhost:8000" work for both Ollama and vLLM/oMLX.
func (w *wizard) detectOtherProtocol(ctx context.Context, choice serverChoice) (serverChoice, llm.Client, []llm.Model, bool) {
	if !choice.Custom {
		return serverChoice{}, nil, nil, false
	}
	alt := choice
	alt.Kind = otherKind(choice.Kind)
	alt.Endpoint = endpointForKind(choice.Endpoint, alt.Kind)
	client := w.clientFor(alt)
	version, models, err := w.probeServer(ctx, client)
	if err != nil {
		return serverChoice{}, nil, nil, false
	}
	alt.Version = version
	if alt.native() {
		models = w.resolveModelCapabilities(ctx, client, models)
	}
	return alt, client, models, true
}

func otherKind(kind config.ProviderKind) config.ProviderKind {
	if kind == config.ProviderOpenAI {
		return config.ProviderOllama
	}
	return config.ProviderOpenAI
}

// endpointForKind keeps the stored endpoint in the shape the protocol expects:
// OpenAI-compatible endpoints carry /v1, native Ollama endpoints do not.
func endpointForKind(endpoint string, kind config.ProviderKind) string {
	trimmed := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if kind == config.ProviderOpenAI {
		if strings.HasSuffix(trimmed, "/v1") {
			return trimmed
		}
		return trimmed + "/v1"
	}
	if strings.HasSuffix(trimmed, "/v1") {
		return strings.TrimSuffix(trimmed, "/v1")
	}
	return trimmed
}

func (w *wizard) clientFor(choice serverChoice) llm.Client {
	if choice.native() {
		return ollama.NewHTTPWithAPIKey(ollama.NormalizeURL(choice.Endpoint), choice.APIKey)
	}
	opts := make([]openai.Option, 0, 1)
	if key := strings.TrimSpace(choice.APIKey); key != "" {
		opts = append(opts, openai.WithAPIKey(key))
	}
	return openai.New(choice.Endpoint, opts...)
}

func (w *wizard) probeServer(ctx context.Context, client llm.Client) (string, []llm.Model, error) {
	versionCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	version, err := client.Version(versionCtx)
	cancel()
	if err != nil {
		return "", nil, err
	}
	tagsCtx, cancelTags := context.WithTimeout(ctx, 30*time.Second)
	models, err := client.Tags(tagsCtx)
	cancelTags()
	if err != nil {
		return version, nil, err
	}
	return version, models, nil
}

func connectedMessage(choice serverChoice, version string) string {
	if choice.native() {
		if version = strings.TrimSpace(version); version != "" {
			return fmt.Sprintf("Connected to Ollama %s at %s", version, choice.Endpoint)
		}
		return "Connected to Ollama at " + choice.Endpoint
	}
	return fmt.Sprintf("Connected to %s at %s (%s)", choice.Name, choice.Endpoint, choice.protocol())
}

// isAuthFailure reports whether the probe was rejected for credentials, which
// is the only case where asking for an API key helps.
func isAuthFailure(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{"401", "403", "unauthorized", "forbidden", "api key", "invalid key"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// friendlyError rewrites a probe failure into something a first-time user can
// act on instead of a Go transport string.
func friendlyError(err error) string {
	if err == nil {
		return "unknown error"
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "connection refused"):
		return "nothing is listening on that port"
	case strings.Contains(msg, "no such host"), strings.Contains(msg, "server misbehaving"):
		return "that host name could not be resolved"
	case strings.Contains(msg, "timeout"), strings.Contains(msg, "deadline exceeded"):
		return "no answer before the timeout"
	}
	return err.Error()
}

// bindProvider stores the chosen server. Native Ollama stays the default
// provider so the runtime keeps using OLLAMA_HOST, while every other server
// becomes a named provider bound to the main role.
func bindProvider(cfg *config.Config, choice serverChoice) (serverChoice, error) {
	endpoint := strings.TrimSpace(choice.Endpoint)
	if choice.native() {
		if err := cfg.SetProviderEndpoint(config.DefaultProviderName, endpoint); err != nil {
			return choice, err
		}
		if key := strings.TrimSpace(choice.APIKey); key != "" {
			if err := cfg.SetProviderAPIKey(config.DefaultProviderName, key); err != nil {
				return choice, err
			}
		}
		choice.Provider = config.DefaultProviderName
		return choice, nil
	}
	name, err := cfg.UpsertProvider(config.Provider{
		Name:     choice.Provider,
		Kind:     choice.Kind,
		Endpoint: endpointForKind(endpoint, config.ProviderOpenAI),
		APIKey:   choice.APIKey,
	})
	if err != nil {
		return choice, err
	}
	choice.Provider = name
	choice.Endpoint = endpointForKind(endpoint, config.ProviderOpenAI)
	return choice, nil
}
