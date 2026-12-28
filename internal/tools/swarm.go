package tools

import (
	"context"
	"fmt"
	"strings"
)

// SwarmTaskSpec is the tool-boundary description of one worker task passed to
// a SwarmExecutor (implemented by internal/swarm.Manager).
type SwarmTaskSpec struct {
	ID       string
	Role     string
	Title    string
	Prompt   string
	Tier     string
	MaxTurns int
}

// SwarmRequest bundles a swarm batch goal, tasks, and optional per-call tool
// authorization callback bridged from the parent agent's executor context.
type SwarmRequest struct {
	Goal     string
	Tasks    []SwarmTaskSpec
	ToolExec func(ctx context.Context, name string, params map[string]any) (string, error)
}

// SwarmExecutor executes a batch of swarm tasks and returns a concise
// coordinator-facing Markdown summary. Kept as an interface in internal/tools
// so internal/swarm can import internal/tools without an import cycle.
type SwarmExecutor interface {
	RunBatchSummary(ctx context.Context, goal string, specs []SwarmTaskSpec) (string, error)
}

// SwarmRequestExecutor is an optional extension of SwarmExecutor that accepts
// a full SwarmRequest including the parent authorization callback.
type SwarmRequestExecutor interface {
	RunBatchRequest(ctx context.Context, req SwarmRequest) (string, error)
}

// SwarmTool exposes local-first swarm orchestration to the coordinator model.
type SwarmTool struct {
	exec SwarmExecutor
}

// NewSwarmTool builds a Swarm tool backed by exec.
func NewSwarmTool(exec SwarmExecutor) *SwarmTool {
	return &SwarmTool{exec: exec}
}

func (t *SwarmTool) Name() string { return "Swarm" }

func (t *SwarmTool) Description() string {
	return "Run 1-6 specialized workers (reader, author, verifier) coordinated under one goal. Readers and verifiers default to the fast/sidecar model tier; authors default to the main model in isolated git worktrees (when inside a git repo) and apply changes cleanly on completion. Inference is scheduled per endpoint to avoid local GPU thrashing."
}

func (t *SwarmTool) Schema() Schema {
	return Schema{
		Type: "function",
		Function: FunctionSchema{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"goal": map[string]any{
						"type":        "string",
						"description": "High-level objective for the swarm.",
					},
					"tasks": map[string]any{
						"type":        "array",
						"description": "1 to 6 bounded tasks to execute.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"id":        map[string]any{"type": "string", "description": "Optional short worker id (e.g. reader-auth)."},
								"role":      map[string]any{"type": "string", "enum": []string{"reader", "author", "verifier"}, "description": "Worker role (reader: read-only, author: edits files in isolated worktree, verifier: reads + runs sandboxed Bash)."},
								"title":     map[string]any{"type": "string", "description": "Short 3-6 word label shown in the swarm overview card."},
								"prompt":    map[string]any{"type": "string", "description": "Self-contained instructions for this worker."},
								"tier":      map[string]any{"type": "string", "enum": []string{"auto", "speed", "main"}, "description": "Model tier (auto routes reader/verifier to speed/sidecar and author to main)."},
								"max_turns": map[string]any{"type": "integer", "description": "Maximum turns for this worker (1-12, default 6)."},
							},
							"required": []string{"role", "prompt"},
						},
					},
				},
				"required": []string{"goal", "tasks"},
			},
		},
	}
}

func (t *SwarmTool) Execute(ctx context.Context, params map[string]any) Result {
	if t == nil || t.exec == nil {
		return errResult("swarm manager is not available")
	}
	goal := strings.TrimSpace(asStringParam(params, "goal"))
	if goal == "" {
		return errResult("goal is required")
	}
	rawTasks, ok := params["tasks"].([]any)
	if !ok || len(rawTasks) == 0 {
		return errResult("tasks must be a non-empty array of 1 to 6 items")
	}
	if len(rawTasks) > 6 {
		return errResult("tasks must contain at most 6 items")
	}
	specs := make([]SwarmTaskSpec, 0, len(rawTasks))
	for _, item := range rawTasks {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		promptText := strings.TrimSpace(asStringParam(m, "prompt"))
		if promptText == "" {
			continue
		}
		role := strings.TrimSpace(asStringParam(m, "role"))
		if role == "" {
			role = "reader"
		}
		maxTurns := 0
		switch v := m["max_turns"].(type) {
		case float64:
			maxTurns = int(v)
		case int:
			maxTurns = v
		case int64:
			maxTurns = int(v)
		}
		specs = append(specs, SwarmTaskSpec{
			ID:       strings.TrimSpace(asStringParam(m, "id")),
			Role:     role,
			Title:    strings.TrimSpace(asStringParam(m, "title")),
			Prompt:   promptText,
			Tier:     strings.TrimSpace(asStringParam(m, "tier")),
			MaxTurns: maxTurns,
		})
	}
	if len(specs) == 0 {
		return errResult("at least one valid task with a prompt is required")
	}
	req := SwarmRequest{
		Goal:     goal,
		Tasks:    specs,
		ToolExec: swarmToolExecFromContext(ctx),
	}
	var summary string
	var err error
	if re, ok := t.exec.(SwarmRequestExecutor); ok {
		summary, err = re.RunBatchRequest(ctx, req)
	} else {
		summary, err = t.exec.RunBatchSummary(ctx, req.Goal, req.Tasks)
	}
	if err != nil {
		if summary != "" {
			return Result{Output: summary + "\n\n(swarm error: " + err.Error() + ")", IsError: true}
		}
		return errResult(fmt.Sprintf("swarm failed: %v", err))
	}
	return Result{Output: summary}
}

func swarmToolExecFromContext(ctx context.Context) func(ctx context.Context, name string, params map[string]any) (string, error) {
	exec := executorFromContext(ctx)
	if exec == nil {
		return nil
	}
	return func(callCtx context.Context, name string, params map[string]any) (string, error) {
		tool := swarmNamedTool(name)
		if tool == nil {
			return "", fmt.Errorf("tool %q is not available to swarm workers", name)
		}
		res, err := exec(callCtx, tool, params)
		if err != nil {
			return res.Output, err
		}
		return res.Output, nil
	}
}

func swarmNamedTool(name string) Tool {
	switch name {
	case "Read":
		return NewReadTool()
	case "ReadMany":
		return NewReadManyTool()
	case "Glob":
		return NewGlobTool()
	case "Grep":
		return NewGrepTool()
	case "Write":
		return NewWriteTool()
	case "Edit":
		return NewEditTool()
	case "Bash":
		return NewBashTool()
	default:
		return nil
	}
}
