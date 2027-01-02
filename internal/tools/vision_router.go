package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/sidecar"
	"github.com/jonathanhecl/vibe-coder/internal/vision"
	"github.com/jonathanhecl/vibe-coder/internal/visionrole"
)

// visionInput is one image to look at: either a file on disk (path set, so
// the sidecar and vision-role caches apply) or an in-memory base64 payload
// with a human-readable label (screenshots).
type visionInput struct {
	path    string
	payload string
	label   string
}

// visionRouter shares the vision call routing between DescribeImage (file
// inputs) and Screenshot (in-memory inputs). Order: a model bound to the
// vision role answers first; then the sidecar when it may see, so the main
// model stays focused; then the main model itself; then a Rabbit/Fast model
// with verified vision capability. Every stage falls through to the next on
// runtime failure instead of stopping at the first error.
type visionRouter struct {
	mu         sync.RWMutex
	cfg        *config.Config
	client     llm.Client
	pool       *sidecar.Pool
	visionRole *visionrole.Describer
	fastClient llm.Client
	fastModel  string
}

func (r *visionRouter) rewire(client llm.Client, pool *sidecar.Pool, visionRole *visionrole.Describer) {
	r.mu.Lock()
	r.client = client
	r.pool = pool
	r.visionRole = visionRole
	r.mu.Unlock()
}

func (r *visionRouter) setVisionRole(d *visionrole.Describer) {
	r.mu.Lock()
	r.visionRole = d
	r.mu.Unlock()
}

func (r *visionRouter) setFastVision(c llm.Client, model string) {
	r.mu.Lock()
	r.fastClient = c
	r.fastModel = strings.TrimSpace(model)
	r.mu.Unlock()
}

func (r *visionRouter) snapshot() (llm.Client, *sidecar.Pool, *visionrole.Describer, llm.Client, string) {
	r.mu.RLock()
	client, pool, vr, fc, fm := r.client, r.pool, r.visionRole, r.fastClient, r.fastModel
	r.mu.RUnlock()
	return client, pool, vr, fc, fm
}

// ask routes the image through the first capable model that actually succeeds
// and returns the answering model's name with its answer.
func (r *visionRouter) ask(ctx context.Context, in visionInput, question string) (string, string, error) {
	if strings.TrimSpace(question) == "" {
		question = sidecar.DefaultDescribeQuestion
	}
	client, pool, vr, fastClient, fastModel := r.snapshot()

	var sources []vision.ChainSource
	if vr.Enabled() {
		sources = append(sources, vision.ChainSource{
			Name: vr.Model(),
			Describe: func(c context.Context, q string) (string, error) {
				return describeWithRole(c, vr, in, question)
			},
		})
	}
	if r.sidecarMaySeePool(pool) {
		sources = append(sources, vision.ChainSource{
			Name: r.cfg.SidecarTargetModel(),
			Describe: func(c context.Context, q string) (string, error) {
				return describeWithSidecar(c, pool, in, question)
			},
		})
	}
	if r.mainMaySeeClient(client) {
		sources = append(sources, vision.ChainSource{
			Name: r.cfg.Model,
			Describe: func(c context.Context, q string) (string, error) {
				return r.describeWithMainClient(c, client, in, question)
			},
		})
	}
	if r.fastMaySee(fastClient, fastModel) {
		sources = append(sources, vision.ChainSource{
			Name: fastModel,
			Describe: func(c context.Context, q string) (string, error) {
				payload := in.payload
				if in.path != "" {
					encoded, err := vision.EncodeFile(in.path)
					if err != nil {
						return "", err
					}
					payload = encoded
				}
				label := in.label
				if label == "" && in.path != "" {
					label = filepath.Base(in.path)
				}
				numCtx := llm.VisionNumCtxFor(fastModel, r.cfg.Model, r.cfg.ContextWindow, 4096, sidecar.DescribeNumPredict)
				return sidecar.DescribeWithModel(c, fastClient, fastModel, r.cfg.KeepAliveFor(config.RoleRabbit), numCtx, payload, label, question)
			},
		})
	}

	if len(sources) == 0 {
		if r.cfg.SidecarUsesMain() {
			return "", "", fmt.Errorf("the main model (%s) has no vision capability; bind a vision model with /setmodel vision <number|name>", r.cfg.Model)
		}
		return "", "", fmt.Errorf("neither the main model (%s) nor the sidecar (%s) has vision capability; bind one with /setmodel vision <number|name>", r.cfg.Model, r.cfg.SidecarTargetModel())
	}
	name, desc, err := vision.RunChain(ctx, question, sources)
	if err != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		return "", "", fmt.Errorf("vision routing failed: %v; bind a working vision model with /setmodel vision <number|name>", err)
	}
	return name, desc, nil
}

func describeWithRole(ctx context.Context, vr *visionrole.Describer, in visionInput, question string) (string, error) {
	if in.path != "" {
		return vr.Describe(ctx, in.path, question)
	}
	return vr.DescribePayload(ctx, in.payload, in.label, question)
}

func describeWithSidecar(ctx context.Context, pool *sidecar.Pool, in visionInput, question string) (string, error) {
	if in.path != "" {
		return pool.DescribeImage(ctx, in.path, question)
	}
	return pool.DescribePayload(ctx, in.payload, in.label, question)
}

// sidecarMaySeePool reports whether the sidecar route is worth trying: enabled
// and known-capable, or enabled with unknown capability (honest attempt).
func (r *visionRouter) sidecarMaySeePool(pool *sidecar.Pool) bool {
	if r == nil || r.cfg == nil || pool == nil || !pool.Enabled() || r.cfg.SidecarUsesMain() {
		return false
	}
	return r.cfg.SidecarVisionAvailable || !r.cfg.SidecarVisionKnown
}

func (r *visionRouter) mainMaySeeClient(client llm.Client) bool {
	if r == nil || r.cfg == nil || client == nil {
		return false
	}
	return r.cfg.VisionAvailable || !r.cfg.VisionKnown
}

// fastMaySee reports whether Rabbit/Fast can be used as a vision fallback:
// only when explicitly wired and its vision capability is verified.
func (r *visionRouter) fastMaySee(client llm.Client, model string) bool {
	if r == nil || r.cfg == nil || client == nil || strings.TrimSpace(model) == "" {
		return false
	}
	return r.cfg.ModelHasVisionForRole(config.RoleRabbit, model)
}

// describeWithMainClient is the main-model route: the main model looks itself.
// It uses the main model's exact num_ctx so Ollama reuses the warm KV cache.
func (r *visionRouter) describeWithMainClient(ctx context.Context, client llm.Client, in visionInput, question string) (string, error) {
	payload := in.payload
	label := in.label
	if in.path != "" {
		encoded, err := vision.EncodeFile(in.path)
		if err != nil {
			return "", err
		}
		payload = encoded
		if label == "" {
			label = filepath.Base(in.path)
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, sidecar.CallTimeout)
	defer cancel()
	resp, err := client.ChatSync(callCtx, llm.ChatRequest{
		Model: r.cfg.Model,
		Messages: []llm.Message{
			{Role: "system", Content: sidecar.VisualSystemFor(question)},
			{Role: "user", Content: fmt.Sprintf("%s\n\n[image: %s]", question, label), Images: []string{payload}},
		},
		// Thinking must be off, not merely omitted: Ollama enables it by default
		// on capable models. OpenAI-compatible servers ignore this flag, so the
		// budget is generous and ExtractAnswer recovers the observations from
		// reasoning output when Content comes back empty.
		Think:     llm.ThinkOff(),
		KeepAlive: r.cfg.KeepAliveFor(config.RoleMain),
		Options: llm.ChatOptions{
			Temperature: 0,
			NumPredict:  sidecar.DescribeNumPredict,
			NumCtx: llm.VisionNumCtxFor(
				r.cfg.Model, r.cfg.Model, r.cfg.ContextWindow,
				len(sidecar.VisualSystemFor(question))+len(question)+len(label)+16,
				sidecar.DescribeNumPredict,
			),
		},
	})
	if err != nil {
		return "", err
	}
	answer := sidecar.ExtractAnswer(resp)
	if answer == "" {
		return "", fmt.Errorf("model returned empty description")
	}
	return answer, nil
}
