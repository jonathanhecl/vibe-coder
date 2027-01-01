package swarm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

const (
	defaultWorkerTurns     = 6
	maxWorkerTurns         = 12
	maxWorkerInvokes       = 4
	maxWorkerObsChars      = 6000
	defaultWorkerNumCtx    = 8192
	authorWorkerNumCtx     = 16384
	cpuReaderNumCtx        = 4096
	cpuOtherNumCtx         = 8192
	minWorkerNumCtx        = 2048
	readerWorkerNumPred    = 1024
	verifierWorkerNumPred  = 1536
	authorWorkerNumPred    = 4096
	workerTemperature      = 0.1
	defaultWorkerIdleLimit = 90 * time.Second
	workerChatRetries      = 1
	workerNoProgressLimit  = 3
)

var (
	workerInvokeRe = regexp.MustCompile(`(?is)<invoke[^>]*name=["']([A-Za-z0-9_:-]+)["'][^>]*>`)
	// Overridable in tests for deterministic timeout/retry checks.
	workerTurnTimeoutOverride time.Duration
	workerIdleTimeoutOverride time.Duration
	workerRetryDelayOverride  time.Duration
)

// workerRunOptions passes per-worker scheduling, probe, permission delegation,
// and root-synchronization settings from Manager into runWorker.
type workerRunOptions struct {
	HostKey   string
	HostLimit int
	Probe     ModelProbe
	HasProbe  bool
	Prober    ProbeProvider
	ToolExec  func(ctx context.Context, name string, params map[string]any) (string, error)
	RootLock  *sync.RWMutex
}

type workerCall struct {
	name   string
	params map[string]any
}

type workerNoProgressGuard struct {
	call   string
	output string
	streak int
}

func (g *workerNoProgressGuard) observe(toolName string, params map[string]any, output string) (int, bool) {
	pbytes, _ := json.Marshal(params)
	csum := sha256.Sum256(append([]byte(toolName+"\x00"), pbytes...))
	osum := sha256.Sum256([]byte(output))
	ckey := hex.EncodeToString(csum[:8])
	okey := hex.EncodeToString(osum[:8])
	if ckey == g.call && okey == g.output {
		g.streak++
	} else {
		g.call, g.output, g.streak = ckey, okey, 1
	}
	return g.streak, g.streak >= workerNoProgressLimit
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
	if strings.TrimSpace(workDir) == "" {
		return params, nil
	}
	copied := make(map[string]any, len(params))
	for k, v := range params {
		copied[k] = v
	}
	tools.NormalizeToolParams(toolName, copied)

	switch toolName {
	case "Read", "Write", "Edit":
		if fp, ok := copied["file_path"].(string); ok && strings.TrimSpace(fp) != "" {
			scoped, err := tools.ValidatePathWithinRoot(workDir, fp)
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
				scoped, err := tools.ValidatePathWithinRoot(workDir, s)
				if err != nil {
					return nil, err
				}
				out = append(out, scoped)
			}
			copied["paths"] = out
		}
	case "Glob", "Grep":
		raw, _ := copied["path"].(string)
		scoped, err := tools.ValidatePathWithinRoot(workDir, raw)
		if err != nil {
			return nil, err
		}
		copied["path"] = scoped
	}
	return copied, nil
}

func resolveWorkerNumCtx(appCfg *config.Config, role Role, opts workerRunOptions) int {
	numCtx := defaultWorkerNumCtx
	if role == RoleAuthor {
		numCtx = authorWorkerNumCtx
	}
	if appCfg != nil && appCfg.ContextWindow > 0 && appCfg.ContextWindow < numCtx {
		numCtx = appCfg.ContextWindow
	}
	if opts.HasProbe {
		if opts.Probe.Residency == ResidencyCPU || opts.Probe.Residency == ResidencyMixed {
			capCtx := cpuOtherNumCtx
			if role == RoleReader {
				capCtx = cpuReaderNumCtx
			}
			if numCtx > capCtx {
				numCtx = capCtx
			}
		}
		if opts.Probe.Caps.TrainedCtxLength > 0 && numCtx > opts.Probe.Caps.TrainedCtxLength {
			numCtx = opts.Probe.Caps.TrainedCtxLength
		}
		// Never shrink below the currently loaded Ollama context length, which
		// would force an expensive KV-cache reload mid-swarm.
		if opts.Probe.Caps.LiveCtxLength > numCtx {
			numCtx = opts.Probe.Caps.LiveCtxLength
		}
	}
	if numCtx < minWorkerNumCtx {
		numCtx = minWorkerNumCtx
	}
	return numCtx
}

func resolveWorkerNumPredict(appCfg *config.Config, role Role) int {
	if appCfg != nil && appCfg.MaxTokens > 0 {
		return appCfg.MaxTokens
	}
	switch role {
	case RoleAuthor:
		return authorWorkerNumPred
	case RoleVerifier:
		return verifierWorkerNumPred
	default:
		return readerWorkerNumPred
	}
}

func resolveWorkerThink(appCfg *config.Config, role Role, ep ModelEndpoint, opts workerRunOptions) *llm.ThinkSetting {
	if role == RoleReader || (role == RoleVerifier && strings.EqualFold(ep.Label, "speed")) {
		return llm.ThinkOff()
	}
	level := ""
	noThink := false
	known := false
	supported := false
	if appCfg != nil {
		level = appCfg.OllamaThinkLevel
		noThink = appCfg.OllamaNoThink
	}
	if opts.HasProbe && opts.Probe.Caps.Thinking != "" && opts.Probe.Caps.Thinking != CapUnknown {
		known = true
		supported = opts.Probe.Caps.Thinking == CapConfirmed || opts.Probe.Caps.Thinking == CapInferred
	} else if appCfg != nil && appCfg.ThinkingKnown {
		known = true
		supported = appCfg.ThinkingSupported
	}
	if known && !supported {
		return nil
	}
	return llm.ResolveThinkSetting(level, noThink, known, supported)
}

func workerToolsSupported(appCfg *config.Config, ep ModelEndpoint, opts workerRunOptions) bool {
	if u, ok := ep.Client.(llm.ToolSupportChecker); ok && u.ToolsUnsupported(ep.Model) {
		return false
	}
	if opts.HasProbe && (opts.Probe.Caps.RuntimeToolsOff || opts.Probe.Caps.Tools == CapUnsupported) {
		return false
	}
	if appCfg != nil && appCfg.ToolsByModel != nil {
		model := strings.TrimSpace(ep.Model)
		if supported, ok := appCfg.ToolsByModel[model]; ok && !supported {
			return false
		}
		if supported, ok := appCfg.ToolsByModel[strings.ToLower(model)]; ok && !supported {
			return false
		}
	}
	if appCfg != nil && appCfg.Model == ep.Model && appCfg.ToolsKnown && !appCfg.ToolsSupported {
		return false
	}
	return true
}

func resolveWorkerKeepAlive(appCfg *config.Config, ep ModelEndpoint) int {
	if appCfg == nil {
		return 300
	}
	role := config.RoleSidecar
	if strings.EqualFold(ep.Label, "main") {
		role = config.RoleMain
	}
	ka := appCfg.KeepAliveFor(role)
	if role != config.RoleMain && ka < 0 {
		return 300
	}
	return ka
}

func resolveWorkerTurnTimeout(appCfg *config.Config) time.Duration {
	if workerTurnTimeoutOverride > 0 {
		return workerTurnTimeoutOverride
	}
	if appCfg != nil {
		return appCfg.EffectiveChatTimeout()
	}
	return 15 * time.Minute
}

func resolveWorkerIdleTimeout(turnTimeout time.Duration, opts workerRunOptions) time.Duration {
	if workerIdleTimeoutOverride > 0 {
		return workerIdleTimeoutOverride
	}
	idle := defaultWorkerIdleLimit
	if opts.HasProbe && opts.Probe.Healthy && opts.Probe.TTFT > 0 {
		if scaled := opts.Probe.TTFT * 10; scaled > idle {
			idle = scaled
		}
	}
	if idle > turnTimeout && turnTimeout > 0 {
		idle = turnTimeout
	}
	return idle
}

func isWorkerTransientError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		switch {
		case errors.Is(e, syscall.ECONNREFUSED),
			errors.Is(e, syscall.ECONNRESET),
			errors.Is(e, syscall.ETIMEDOUT),
			errors.Is(e, syscall.EHOSTUNREACH):
			return true
		}
		msg := strings.ToLower(e.Error())
		if strings.Contains(msg, "connection refused") ||
			strings.Contains(msg, "connection reset") ||
			strings.Contains(msg, "broken pipe") ||
			strings.Contains(msg, "temporary") ||
			strings.Contains(msg, "busy") ||
			strings.Contains(msg, "503") ||
			strings.Contains(msg, "502") ||
			strings.Contains(msg, "429") {
			return true
		}
	}
	return false
}

func (m *Manager) runWorker(
	ctx context.Context,
	spec TaskSpec,
	ep ModelEndpoint,
	workDir string,
	opts workerRunOptions,
	onProgress func(activity string, turns int),
) (string, error) {
	if ep.Client == nil || strings.TrimSpace(ep.Model) == "" {
		return "", fmt.Errorf("no model endpoint configured for worker %s", spec.ID)
	}
	appCfg := m.appCfg()
	allowed := buildWorkerTools(appCfg, spec.Role, workDir)
	chatTools := buildWorkerChatTools(allowed)
	if !workerToolsSupported(appCfg, ep, opts) {
		chatTools = nil
	}

	messages := []llm.Message{
		{Role: "system", Content: buildWorkerSystemPrompt(spec.Role, workDir, allowed)},
		{Role: "user", Content: spec.Prompt},
	}

	numCtx := resolveWorkerNumCtx(appCfg, spec.Role, opts)
	numPredict := resolveWorkerNumPredict(appCfg, spec.Role)
	think := resolveWorkerThink(appCfg, spec.Role, ep, opts)
	keepAlive := resolveWorkerKeepAlive(appCfg, ep)
	turnTimeout := resolveWorkerTurnTimeout(appCfg)
	idleTimeout := resolveWorkerIdleTimeout(turnTimeout, opts)

	hostKey := strings.TrimSpace(opts.HostKey)
	if hostKey == "" {
		hostKey = CanonicalHostKey(ep.EndpointKey)
	}

	var guard workerNoProgressGuard
	lastReply := ""
	lastHadCalls := false
	for turn := 0; turn < spec.MaxTurns; turn++ {
		if ctx.Err() != nil {
			return lastReply, ctx.Err()
		}

		var reply string
		var nativeCalls []workerCall
		var err error
		emptyRetried := false
		for attempt := 0; attempt <= workerChatRetries; attempt++ {
			reply, nativeCalls, err = m.workerChat(ctx, ep, hostKey, opts, messages, chatTools, numCtx, numPredict, keepAlive, think, turnTimeout, idleTimeout, func(activity string) {
				if onProgress != nil {
					onProgress(activity, turn+1)
				}
			})
			if err != nil {
				if attempt < workerChatRetries && isWorkerTransientError(err) && ctx.Err() == nil {
					delay := workerRetryDelayOverride
					if delay <= 0 {
						delay = 250 * time.Millisecond
					}
					select {
					case <-ctx.Done():
						return lastReply, ctx.Err()
					case <-time.After(delay):
					}
					continue
				}
				return lastReply, err
			}
			if strings.TrimSpace(reply) == "" && len(nativeCalls) == 0 {
				if !emptyRetried && attempt < workerChatRetries {
					emptyRetried = true
					messages = append(messages, llm.Message{
						Role:    "user",
						Content: "Your previous response was empty. Reply with a concise factual summary or call an available tool.",
					})
					continue
				}
				return lastReply, fmt.Errorf("worker %s returned empty response", spec.ID)
			}
			break
		}

		lastReply = strings.TrimSpace(reply)

		var calls []workerCall
		isNative := len(nativeCalls) > 0
		if isNative {
			calls = nativeCalls
		} else {
			calls = parseWorkerInvokes(reply, maxWorkerInvokes)
		}
		lastHadCalls = len(calls) > 0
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
			if onProgress != nil {
				onProgress(formatWorkerActivity(c.name, c.params), turn+1)
			}
			t, ok := allowed[c.name]
			var out string
			if !ok {
				out = fmt.Sprintf("Error: tool %q is not available to %s workers", c.name, spec.Role)
			} else if scoped, scopeErr := scopeWorkerParams(c.name, c.params, workDir); scopeErr != nil {
				out = "Error: " + scopeErr.Error()
			} else {
				execTool := func() string {
					if opts.ToolExec != nil {
						resOut, execErr := opts.ToolExec(ctx, c.name, scoped)
						if execErr != nil {
							if strings.TrimSpace(resOut) != "" {
								return truncateWorkerOutput(resOut)
							}
							return "Error: " + execErr.Error()
						}
						return truncateWorkerOutput(resOut)
					}
					res := t.Execute(ctx, scoped)
					resOut := truncateWorkerOutput(res.Output)
					if res.IsError && res.HintsForModel != "" {
						resOut += "\nHint: " + res.HintsForModel
					}
					return resOut
				}
				if spec.Role == RoleVerifier && c.name == "Bash" && opts.RootLock != nil {
					opts.RootLock.RLock()
					out = execTool()
					opts.RootLock.RUnlock()
				} else {
					out = execTool()
				}
			}
			if streak, looped := guard.observe(c.name, c.params, out); looped {
				return lastReply, fmt.Errorf("worker %s stopped: no progress (%s repeated %d times with identical output)", spec.ID, c.name, streak)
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
	if lastHadCalls {
		return lastReply + "\n\n[Worker reached its turn limit before producing a final summary.]", nil
	}
	return lastReply, nil
}

func (m *Manager) workerChat(
	ctx context.Context,
	ep ModelEndpoint,
	hostKey string,
	opts workerRunOptions,
	messages []llm.Message,
	chatTools []llm.ChatTool,
	numCtx, numPredict, keepAlive int,
	think *llm.ThinkSetting,
	turnTimeout, idleTimeout time.Duration,
	onActivity func(string),
) (string, []workerCall, error) {
	if onActivity != nil {
		onActivity("waiting (gpu)")
	}
	release, err := m.scheduler().AcquireModel(ctx, hostKey, ep.Model, opts.HostLimit)
	if err != nil {
		return "", nil, err
	}
	defer release()

	if onActivity != nil {
		onActivity(fmt.Sprintf("thinking (%s)", ep.Label))
	}

	turnCtx := ctx
	var cancel context.CancelFunc
	if turnTimeout > 0 {
		turnCtx, cancel = context.WithTimeout(ctx, turnTimeout)
	} else {
		turnCtx, cancel = context.WithCancel(ctx)
	}
	// Cancel the provider stream before release() frees the GPU slot (LIFO defers).
	defer cancel()

	start := time.Now()
	stream, err := ep.Client.Chat(turnCtx, llm.ChatRequest{
		Model:     ep.Model,
		Messages:  messages,
		Stream:    true,
		Think:     think,
		Tools:     chatTools,
		KeepAlive: keepAlive,
		Options: llm.ChatOptions{
			NumCtx:      numCtx,
			NumPredict:  numPredict,
			Temperature: workerTemperature,
		},
	})
	if err != nil {
		return "", nil, err
	}

	var b strings.Builder
	var rawCalls []llm.MessageToolCall
	var ttft time.Duration
	var lastUsage *llm.Usage

	var timer *time.Timer
	var timerCh <-chan time.Time
	if idleTimeout > 0 {
		timer = time.NewTimer(idleTimeout)
		defer timer.Stop()
		timerCh = timer.C
	}
	resetIdle := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(idleTimeout)
	}

	for {
		select {
		case <-turnCtx.Done():
			return "", nil, turnCtx.Err()
		case <-timerCh:
			return "", nil, fmt.Errorf("worker stream stalled (no chunk for %s): %w", idleTimeout, context.DeadlineExceeded)
		case chunk, ok := <-stream:
			if !ok {
				goto streamDone
			}
			resetIdle()
			if chunk.Err != nil {
				return "", nil, chunk.Err
			}
			if ttft == 0 && (chunk.Delta != "" || chunk.Thinking != "" || len(chunk.ToolCalls) > 0) {
				ttft = time.Since(start)
			}
			if chunk.Usage != nil {
				u := *chunk.Usage
				lastUsage = &u
			}
			rawCalls = llm.MergeToolCalls(rawCalls, chunk.ToolCalls)
			b.WriteString(chunk.Delta)
			if chunk.Done {
				goto streamDone
			}
		}
	}

streamDone:
	if opts.Prober != nil && lastUsage != nil {
		opts.Prober.RecordUsage(hostKey, ep.Model, ttft, *lastUsage)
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
	if maxCalls <= 0 || !strings.Contains(strings.ToLower(reply), "<invoke") {
		return nil
	}
	var out []workerCall
	for _, loc := range workerInvokeRe.FindAllStringSubmatchIndex(reply, -1) {
		if len(loc) < 4 || len(out) >= maxCalls {
			break
		}
		name := strings.TrimSpace(reply[loc[2]:loc[3]])
		if name == "" {
			continue
		}
		body, _, ok := scanWorkerBalancedJSON(reply, loc[1])
		if !ok {
			continue
		}
		var params map[string]any
		if decoded, err := llm.ParseToolArguments(body); err == nil {
			params = decoded
		} else if err := json.Unmarshal([]byte(body), &params); err != nil {
			continue
		}
		out = append(out, workerCall{name: name, params: params})
	}
	return out
}

func scanWorkerBalancedJSON(s string, start int) (string, int, bool) {
	i := start
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	if i >= len(s) || s[i] != '{' {
		return "", i, false
	}
	depth := 0
	inString := false
	escaped := false
	for j := i; j < len(s); j++ {
		c := s[j]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			switch c {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[i : j+1], j + 1, true
			}
		}
	}
	return "", len(s), false
}

func formatWorkerActivity(toolName string, params map[string]any) string {
	target := ""
	for _, k := range []string{"file_path", "path", "pattern", "command"} {
		if s, ok := params[k].(string); ok && strings.TrimSpace(s) != "" {
			target = strings.Join(strings.Fields(s), " ")
			break
		}
	}
	target = truncateRunes(target, 40)
	if target == "" {
		return toolName
	}
	return toolName + " " + target
}

func truncateWorkerOutput(out string) string {
	runes := []rune(out)
	if len(runes) <= maxWorkerObsChars {
		return out
	}
	return string(runes[:maxWorkerObsChars]) + "\n...[truncated]..."
}
