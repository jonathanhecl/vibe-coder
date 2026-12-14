package onboarding

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/ollama"
)

// chooseMainModel lists the models the server reports once and asks for the
// primary model. It is the only model the first run configures: the sidecar,
// decision, embedding and vision roles are bound later from inside vibe with
// /setmodel.
func (w *wizard) chooseMainModel(ctx context.Context, client ollama.Client, models []ollama.Model, server serverChoice) (string, error) {
	recommended := recommendedModel()
	def := ""
	source := "/api/tags"
	if !server.native() {
		source = "/v1/models"
		def = defaultModel(models, recommended)
	}

	w.section(2, 2, "Choose the main model")
	w.printModelList(models, recommended, source)
	if server.native() {
		w.option("Enter", "Use recommended "+recommended, "main")
		w.option("c", "Pull and use another model now", "no tools validation")
	} else if def != "" {
		w.option("Enter", "Use "+def, "main")
		w.option("c", "Type another model id", "no tools validation")
	} else {
		w.option("c", "Type the model id", "no tools validation")
	}
	if server.native() {
		w.hint("Enter a number from the list, or press Enter for the default.")
	} else {
		w.hint("Enter a number, press Enter for the default, or type a model id.")
		w.hint("Ids come from the server's /v1/models; nothing is downloaded.")
	}
	w.hint("Bind the other roles later with /providers, /models and /setmodel.")

	return w.choosePrimaryModel(ctx, client, models, recommended, def, server.native())
}

// printModelList renders the numbered list of models. The capability tags let
// the user pick a tool-capable main model without a second listing.
func (w *wizard) printModelList(models []ollama.Model, recommended, source string) {
	if len(models) == 0 {
		w.warn(fmt.Sprintf("No models were reported by %s.", source))
		return
	}
	w.label(fmt.Sprintf("Installed models (%d)", len(models)))
	for i, model := range models {
		w.option(fmt.Sprintf("%d", i+1), model.Name, modelTags(model, recommended)...)
	}
}

func modelTags(model ollama.Model, recommended string) []string {
	var tags []string
	if strings.EqualFold(strings.TrimSpace(model.Name), recommended) {
		tags = append(tags, "recommended")
	}
	if tools := modelCapabilityLabel(model); tools != "" {
		tags = append(tags, tools)
	}
	if model.SupportsVision() {
		tags = append(tags, "vision")
	}
	if model.SupportsThinking() && model.CapabilitiesKnown {
		tags = append(tags, "thinking")
	}
	return tags
}

// modelCapabilityLabel hides the assumed "tools" tag for OpenAI-compatible
// servers: they have no per-model metadata, so claiming support is misleading
// in a list the user reads before binding the main role.
func modelCapabilityLabel(model ollama.Model) string {
	if !model.SupportsTools() {
		return ""
	}
	if !model.CapabilitiesKnown {
		return ""
	}
	return "tools"
}

// defaultModel is the Enter default for an OpenAI-compatible server, where no
// model can be pulled: the recommended model when it is installed, otherwise a
// tool-capable one, otherwise the first.
func defaultModel(models []ollama.Model, recommended string) string {
	if hasModel(models, recommended) {
		return recommended
	}
	if len(models) == 0 {
		return ""
	}
	for _, model := range models {
		if model.SupportsTools() && model.CapabilitiesKnown {
			return model.Name
		}
	}
	for _, model := range models {
		if model.SupportsTools() {
			return model.Name
		}
	}
	return models[0].Name
}

// choosePrimaryModel resolves the required main model. Enter selects the
// recommended default (pulling it when the server is native Ollama), c takes a
// custom model, and a list number must point at a tool-capable model (when the
// server reported capabilities).
func (w *wizard) choosePrimaryModel(ctx context.Context, client ollama.Client, models []ollama.Model, recommended, def string, native bool) (string, error) {
	for {
		choice, err := w.prompt(ctx, "Main model choice: ")
		if err != nil {
			return "", err
		}
		choice = strings.TrimSpace(choice)
		switch {
		case choice == "" && native:
			if hasModel(models, recommended) {
				w.selected("Using installed recommended model: " + recommended)
				return recommended, nil
			}
			if err := w.pullModel(ctx, client, recommended); err != nil {
				w.warn(fmt.Sprintf("Pull failed for %s: %v", recommended, err))
				continue
			}
			w.selected("Main model selected: " + recommended)
			return recommended, nil
		case choice == "":
			if def != "" {
				w.selected("Main model selected: " + def)
				return def, nil
			}
			custom, err := w.promptModelName(ctx, "Model id to use: ")
			if err != nil {
				return "", err
			}
			w.selected("Main model selected: " + custom)
			return custom, nil
		case strings.EqualFold(choice, "c"):
			label := "Model name to pull and use: "
			if !native {
				label = "Model id to use: "
			}
			custom, err := w.promptModelName(ctx, label)
			if err != nil {
				return "", err
			}
			if native {
				if err := w.pullModel(ctx, client, custom); err != nil {
					w.warn(fmt.Sprintf("Pull failed for %s: %v", custom, err))
					continue
				}
			}
			w.selected("Main model selected: " + custom)
			return custom, nil
		default:
			idx, ok := parseListIndex(choice, len(models))
			if !ok {
				w.warn("Invalid choice. Pick a listed number, Enter, or c.")
				continue
			}
			selected := models[idx]
			if selected.CapabilitiesKnown && !selected.SupportsTools() {
				w.warn(fmt.Sprintf("%s does not report tool support; pick another model for the main role.", selected.Name))
				continue
			}
			w.selected("Main model selected: " + selected.Name)
			return selected.Name, nil
		}
	}
}

// promptModelName reads a non-empty model name for the custom-pull path.
func (w *wizard) promptModelName(ctx context.Context, label string) (string, error) {
	for {
		name, err := w.prompt(ctx, label)
		if err != nil {
			return "", err
		}
		if name = strings.TrimSpace(name); name != "" {
			return name, nil
		}
		w.warn("Model name cannot be empty.")
	}
}

func (w *wizard) pullModel(ctx context.Context, client ollama.Client, model string) error {
	w.label("Pulling " + model + " ...")
	lastStatus := ""
	interactive := w.style.Enabled()
	pullCtx, cancel := context.WithTimeout(ctx, 60*time.Minute)
	defer cancel()
	err := client.Pull(pullCtx, model, func(ev ollama.PullEvent) {
		if ev.Error != "" {
			return
		}
		if interactive && ev.Total > 0 {
			w.pullProgress(model, ev)
			return
		}
		status := strings.TrimSpace(ev.Status)
		if status == "" || status == lastStatus {
			return
		}
		lastStatus = status
		w.subtle("  - " + status)
	})
	if err != nil {
		return err
	}
	if interactive {
		fmt.Fprint(w.out, w.style.ClearPendingLine())
	}
	w.good("Pull complete: " + model)
	return nil
}

func hasModel(models []ollama.Model, target string) bool {
	target = strings.TrimSpace(target)
	for _, model := range models {
		if strings.EqualFold(strings.TrimSpace(model.Name), target) {
			return true
		}
	}
	return false
}

func parseListIndex(raw string, total int) (int, bool) {
	if total <= 0 {
		return 0, false
	}
	raw = strings.TrimSpace(raw)
	n := 0
	for _, r := range raw {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	if n <= 0 || n > total {
		return 0, false
	}
	return n - 1, true
}
