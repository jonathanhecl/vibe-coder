package onboarding

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/ollama"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

const (
	defaultOllamaHost = "http://localhost:11434"
)

var ErrInterrupted = errors.New("first-run setup interrupted")

// recommendedModel is the model the runtime would auto-detect for this machine.
// The wizard offers it as the default main model so the first run matches what
// Load would pick when no main model is configured.
func recommendedModel() string {
	return config.RecommendedModel()
}

type wizard struct {
	reader *bufio.Reader
	out    io.Writer
	style  tui.Style
	// localHost is the Ollama host the runtime resolved before the wizard ran
	// (environment or CLI), so the local preset keeps pointing at it.
	localHost string
	// secretFD is the terminal file descriptor used for masked input, or -1
	// when the wizard reads from a pipe or a buffer.
	secretFD int
}

func RunFirstRun(ctx context.Context, cfg *config.Config, buildVersion string, in io.Reader, out io.Writer) error {
	if cfg == nil {
		return fmt.Errorf("nil config")
	}
	localHost := defaultOllamaHost
	if host := normalizeHost(cfg.OllamaHost); host != "" {
		localHost = host
	}
	w := &wizard{
		reader:    bufio.NewReader(in),
		out:       out,
		style:     tui.NewStyle(out),
		localHost: localHost,
		secretFD:  -1,
	}
	if file, ok := in.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		w.secretFD = int(file.Fd())
	}
	sigCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	w.printIntro(buildVersion)
	server, client, models, err := w.selectProvider(sigCtx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return ErrInterrupted
		}
		return err
	}

	main, err := w.chooseMainModel(sigCtx, client, models, server)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return ErrInterrupted
		}
		return err
	}

	server, err = bindProvider(cfg, server)
	if err != nil {
		return fmt.Errorf("configure provider: %w", err)
	}
	if err := cfg.SetRoleModel(config.RoleMain, server.Provider, main); err != nil {
		return fmt.Errorf("bind main model: %w", err)
	}

	if err := config.SaveModelSettings(cfg); err != nil {
		return fmt.Errorf("save first-run settings: %w", err)
	}
	w.printFinal(cfg, server)
	return nil
}

func (w *wizard) resolveModelCapabilities(ctx context.Context, client ollama.Client, models []ollama.Model) []ollama.Model {
	timeoutCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return ollama.ResolveModelCapabilities(timeoutCtx, client, models)
}
