package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

const (
	defaultWorkerTurns   = 6
	maxWorkerTurns       = 12
	maxWorkerInvokes     = 4
	maxWorkerObsChars    = 6000
	defaultWorkerNumCtx  = 16384
	defaultWorkerNumPred = 2048
	workerTemperature    = 0.1
)

var workerInvokeRe = regexp.MustCompile(`(?is)<invoke[^>]*name=["']([A-Za-z0-9_:-]+)["'][^>]*>`)

type workerCall struct {
	name   string
	params map[string]any
}

func buildWorkerTools(appCfg *config.Config, role Role, workDir string) map[string]tools.Tool {
	allowed := map[string]tools.Tool{
		"Read":     tools.NewReadTool(),
		"ReadMany": tools.NewReadManyTool(),
		"Glob":     tools.NewGlobTool(),
		"Grep":     tools.NewGrepTool(),
	}
	switch role {
	case RoleAuthor:
		allowed["Write"] = tools.NewWriteTool()
		allowed["Edit"] = tools.NewEditTool()
	case RoleVerifier:
		bash := tools.NewBashTool()
		bash.SetConfig(appCfg)
		if workDir != "" {
			bash.SetWorkDir(workDir)
		}
		allowed["Bash"] = bash
	}
	if appCfg != nil {
		for _, t := range allowed {
			if ct, ok := t.(interface{ SetConfig(*config.Config) }); ok {
				ct.SetConfig(appCfg)
			}
		}
		if limit := tools.OutputLimitBytes(appCfg); limit > 0 {
			for _, t := range allowed {
				if ol, ok := t.(interface{ SetMaxOutputBytes(int) }); ok {
					ol.SetMaxOutputBytes(limit)
				}
			}
		}
	}
	return allowed
}

func buildWorkerChatTools(allowed map[string]tools.Tool) []llm.ChatTool {
	names := make([]string, 0, len(allowed))
	for name := range allowed {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]llm.ChatTool, 0, len(names))
	for _, name := range names {
		s := allowed[name].Schema()
		out = append(out, llm.ChatTool{
			Type: "function",
			Function: llm.ChatToolFunction{
				Name:        s.Function.Name,
				Description: s.Function.Description,
				Parameters:  s.Function.Parameters,
			},
		})
	}
	return out
}

func buildWorkerSystemPrompt(role Role, workDir string, allowed map[string]tools.Tool) string {
	names := make([]string, 0, len(allowed))
	for name := range allowed {
		names = append(names, name)
	}
	sort.Strings(names)
	roleDesc := "read-only researcher"
	switch role {
	case RoleAuthor:
		roleDesc = "focused code author editing inside an isolated workspace"
	case RoleVerifier:
		roleDesc = "verification engineer running checks and inspecting failures"
	}
	return fmt.Sprintf(
		"You are a focused swarm worker acting as a %s.\n"+
			"Workspace root: %s\n"+
			"Available tools: %s\n"+
			"Rules:\n"+
			"- Work strictly within the workspace root; use paths relative to it.\n"+
			"- Complete only your assigned task and return a concise, factual summary.\n"+
			"- Do not narrate plans; call tools directly when you need evidence or edits.",
		roleDesc, workDir, strings.Join(names, ", "),
	)
}

func scopeWorkerParams(toolName string, params map[string]any, workDir string) (map[string]any, error) {
	if workDir == "" {
		return params, nil
	}
	copied := make(map[string]any, len(params))
	for k, v := range params {
		copied[k] = v
	}
	rootAbs, err := filepath.Abs(workDir)
	if err != nil {
		return nil, err
	}
	rootAbs = filepath.Clean(rootAbs)

	scopePath := func(raw string) (string, error) {
		p := strings.TrimSpace(raw)
		if p == "" {
			return rootAbs, nil
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(rootAbs, p)
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", err
		}
		abs = filepath.Clean(abs)
		rel, err := filepath.Rel(rootAbs, abs)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return "", fmt.Errorf("path %q escapes worker workspace %s", raw, rootAbs)
		}
		return abs, nil
	}

	switch toolName {
	case "Read", "Write", "Edit":
		if fp, ok := copied["file_path"].(string); ok && strings.TrimSpace(fp) != "" {
			scoped, err := scopePath(fp)
			if err != nil {
				return nil, err
			}
			copied["file_path"] = scoped
		}
	case "ReadMany":
		if rawList, ok := copied["paths"].([]any); ok {
			out := make([]any, 0, len(rawList))
			for _, item := range rawList {
				s, ok := item.(string)
				if !ok {
					continue
				}
				scoped, err := scopePath(s)
				if err != nil {
					return nil, err
				}
				out = append(out, scoped)
			}
			copied["paths"] = out
		}
	case "Glob", "Grep":
		raw, _ := copied["path"].(string)
		scoped, err := scopePath(raw)
		if err != nil {
			return nil, err
		}
		copied["path"] = scoped
	}
	return copied, nil
}

func (m *Manager) runWorker(
	ctx context.Context,
	spec TaskSpec,
	ep ModelEndpoint,
	workDir string,
	onProgress func(activity string, turns int),
) (string, error) {
	if ep.Client == nil || strings.TrimSpace(ep.Model) == "" {
		return "", fmt.Errorf("no model endpoint configured for worker %s", spec.ID)
	}
	allowed := buildWorkerTools(m.appCfg(), spec.Role, workDir)
	chatTools := buildWorkerChatTools(allowed)
	if u, ok := ep.Client.(llm.ToolSupportChecker); ok && u.ToolsUnsupported(ep.Model) {
		chatTools = nil
	}

	messages := []llm.Message{
		{Role: "system", Content: buildWorkerSystemPrompt(spec.Role, workDir, allowed)},
		{Role: "user", Content: spec.Prompt},
	}

	numCtx := defaultWorkerNumCtx
	if cfg := m.appCfg(); cfg != nil && cfg.ContextWindow > 0 && cfg.ContextWindow < numCtx {
		numCtx = cfg.ContextWindow
	}
	keepAlive := 300
	if cfg := m.appCfg(); cfg != nil {
		role := config.RoleSidecar
		if ep.Label == "main" {
			role = config.RoleMain
		}
		keepAlive = cfg.KeepAliveFor(role)
	}

	lastReply := ""
	for turn := 0; turn < spec.MaxTurns; turn++ {
		if ctx.Err() != nil {
			return lastReply, ctx.Err()
		}
		onProgress(fmt.Sprintf("thinking (%s)", ep.Label), turn+1)

		reply, nativeCalls, err := m.workerChat(ctx, ep, messages, chatTools, numCtx, keepAlive)
		if err != nil {
			return lastReply, err
		}
		lastReply = strings.TrimSpace(reply)

		var calls []workerCall
		isNative := len(nativeCalls) > 0
		if isNative {
			calls = nativeCalls
		} else {
			calls = parseWorkerInvokes(reply, maxWorkerInvokes)
		}
		if len(calls) == 0 {
			return lastReply, nil
		}
		if len(calls) > maxWorkerInvokes {
			calls = calls[:maxWorkerInvokes]
		}

		if isNative {
			wireCalls := make([]llm.MessageToolCall, 0, len(calls))
			for _, c := range calls {
				wireCalls = append(wireCalls, llm.MessageToolCall{
					Function: llm.MessageToolCallFunction{Name: c.name, Arguments: c.params},
				})
			}
			messages = append(messages, llm.Message{Role: "assistant", Content: reply, ToolCalls: wireCalls})
		} else {
			messages = append(messages, llm.Message{Role: "assistant", Content: reply})
		}

		var xmlNotes []string
		for _, c := range calls {
			if ctx.Err() != nil {
				return lastReply, ctx.Err()
			}
			onProgress(formatWorkerActivity(c.name, c.params), turn+1)
			t, ok := allowed[c.name]
			var out string
			if !ok {
				out = fmt.Sprintf("Error: tool %q is not available to %s workers", c.name, spec.Role)
			} else if scoped, err := scopeWorkerParams(c.name, c.params, workDir); err != nil {
				out = "Error: " + err.Error()
			} else {
				res := t.Execute(ctx, scoped)
				out = truncateWorkerOutput(res.Output)
				if res.IsError && res.HintsForModel != "" {
					out += "\nHint: " + res.HintsForModel
				}
			}
			if isNative {
				messages = append(messages, llm.Message{Role: "tool", ToolName: c.name, Content: out})
			} else {
				xmlNotes = append(xmlNotes, fmt.Sprintf("[tool_result name=%s]\n%s\n[/tool_result]", c.name, out))
			}
		}
		if !isNative && len(xmlNotes) > 0 {
			messages = append(messages, llm.Message{Role: "user", Content: strings.Join(xmlNotes, "\n\n")})
		}
	}
	if lastReply == "" {
		return "", fmt.Errorf("worker reached turn limit (%d) without a final answer", spec.MaxTurns)
	}
	return lastReply, nil
}

func (m *Manager) workerChat(
	ctx context.Context,
	ep ModelEndpoint,
	messages []llm.Message,
	chatTools []llm.ChatTool,
	numCtx, keepAlive int,
) (string, []workerCall, error) {
	release, err := m.scheduler().Acquire(ctx, ep.EndpointKey)
	if err != nil {
		return "", nil, err
	}
	defer release()

	stream, err := ep.Client.Chat(ctx, llm.ChatRequest{
		Model:     ep.Model,
		Messages:  messages,
		Stream:    true,
		Tools:     chatTools,
		KeepAlive: keepAlive,
		Options: llm.ChatOptions{
			NumCtx:      numCtx,
			NumPredict:  defaultWorkerNumPred,
			Temperature: workerTemperature,
		},
	})
	if err != nil {
		return "", nil, err
	}
	var b strings.Builder
	var rawCalls []llm.MessageToolCall
	for chunk := range stream {
		if chunk.Err != nil {
			return "", nil, chunk.Err
		}
		rawCalls = llm.MergeToolCalls(rawCalls, chunk.ToolCalls)
		b.WriteString(chunk.Delta)
		if chunk.Done {
			break
		}
	}
	calls := make([]workerCall, 0, len(rawCalls))
	for _, rc := range rawCalls {
		name := strings.TrimSpace(rc.Function.Name)
		if name == "" {
			continue
		}
		params := make(map[string]any, len(rc.Function.Arguments))
		for k, v := range rc.Function.Arguments {
			params[k] = v
		}
		calls = append(calls, workerCall{name: name, params: params})
	}
	return b.String(), calls, nil
}

func parseWorkerInvokes(reply string, maxCalls int) []workerCall {
	var out []workerCall
	remaining := reply
	for len(out) < maxCalls {
		loc := workerInvokeRe.FindStringSubmatchIndex(remaining)
		if loc == nil {
			break
		}
		name := strings.TrimSpace(remaining[loc[2]:loc[3]])
		after := remaining[loc[1]:]
		endIdx := strings.Index(strings.ToLower(after), "</invoke>")
		if endIdx < 0 {
			break
		}
		body := strings.TrimSpace(after[:endIdx])
		remaining = after[endIdx+len("</invoke>"):]
		if body == "" {
			continue
		}
		var params map[string]any
		if decoded, err := llm.ParseToolArguments(body); err == nil {
			params = decoded
		} else if err := json.Unmarshal([]byte(body), &params); err != nil {
			continue
		}
		if name != "" {
			out = append(out, workerCall{name: name, params: params})
		}
	}
	return out
}

func formatWorkerActivity(toolName string, params map[string]any) string {
	target := ""
	for _, k := range []string{"file_path", "path", "pattern", "command"} {
		if s, ok := params[k].(string); ok && strings.TrimSpace(s) != "" {
			target = strings.Join(strings.Fields(s), " ")
			break
		}
	}
	if len(target) > 40 {
		target = target[:39] + "…"
	}
	if target == "" {
		return toolName
	}
	return toolName + " " + target
}

func truncateWorkerOutput(out string) string {
	if len(out) <= maxWorkerObsChars {
		return out
	}
	return out[:maxWorkerObsChars] + "\n...[truncated]..."
}
