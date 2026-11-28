package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/logger"
	"github.com/jonathanhecl/vibe-coder/internal/ollama"
)

// anomalyRecentCalls is how many tool calls the report lists: enough to see the
// shape of the loop, short enough to stay readable.
const anomalyRecentCalls = 12

// anomalyReportDir is where reports land, under the state directory.
const anomalyReportDir = "reports"

// anomalyEvent is one tool call in the report, already anonymized: the tool
// name, an opaque path id, its extension and whether the call failed. Commands
// and arguments are never included.
type anomalyEvent struct {
	Tool    string
	PathID  string
	Ext     string
	Sig     string
	Range   string
	Cached  bool
	Failed  bool
	HasPath bool
}

// writeAnomalyReport records what the agent was doing when an anti-loop guard
// fired. It is best effort and never breaks the turn. The task and every path are
// anonymized: the goal becomes a hash and each file an opaque path#N, so the
// report can be shared without leaking the project or the request.
//
// Temporal and isolated runs write nothing anywhere: their promise is that the
// run leaves no trace outside the session, so the report is returned for the
// chat only.
func (a *Agent) writeAnomalyReport(kind, detail string) (path, report string) {
	if a == nil || a.cfg == nil {
		return "", ""
	}
	report = a.buildAnomalyReport(kind, detail)
	if a.cfg.Temporal || a.cfg.Isolated {
		return "", report
	}
	if strings.TrimSpace(a.cfg.StateDir) == "" {
		return "", report
	}
	dir := filepath.Join(a.cfg.StateDir, anomalyReportDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		logger.Errorf("anomaly report: create dir: %v", err)
		return "", report
	}
	name := fmt.Sprintf("%s-%s.md", time.Now().UTC().Format("20060102-150405"), sanitizeReportKind(kind))
	path = filepath.Join(dir, name)
	for i := 2; ; i++ {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			break
		}
		path = filepath.Join(dir, fmt.Sprintf("%s-%s-%d.md", time.Now().UTC().Format("20060102-150405"), sanitizeReportKind(kind), i))
	}
	if err := os.WriteFile(path, []byte(report), 0o600); err != nil {
		logger.Errorf("anomaly report: write %s: %v", path, err)
		return "", report
	}
	logger.Infof("anomaly report written: %s", path)
	return path, report
}

// anomalyRecoveryMessage is what the RECOVERY card shows: the reason on its own
// line, the file path next, and then the whole anonymized report so it can be
// copied straight out of the chat (the card summary truncates, so the path alone
// left nothing readable).
func anomalyRecoveryMessage(reason, path, report string) string {
	lines := []string{oneLine(reason)}
	if path != "" {
		lines = append(lines, "report: "+path)
	}
	if trimmed := strings.TrimRight(report, "\n"); trimmed != "" {
		lines = append(lines, strings.Split(trimmed, "\n")...)
	}
	return strings.Join(lines, "\n")
}

func sanitizeReportKind(kind string) string {
	kind = strings.ToLower(strings.TrimSpace(kind))
	var b strings.Builder
	for _, r := range kind {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "anomaly"
	}
	return out
}

// buildAnomalyReport renders the Markdown body. Everything it prints is derived
// from counts, hashes and opaque ids.
func (a *Agent) buildAnomalyReport(kind, detail string) string {
	var b strings.Builder
	now := time.Now().UTC()

	window := a.cfg.ContextWindow
	if window <= 0 {
		window = 0
	}
	sessionID := ""
	messages := 0
	estimated := 0
	if a.sess != nil {
		sessionID = shortHash(a.sess.ID())
		messages = a.sess.MessageCount()
		estimated = a.sess.TokenEstimate()
	}

	goal := a.currentGoalSnapshot()
	hash := sha256.Sum256([]byte(goal))
	goalHash := hex.EncodeToString(hash[:6])

	b.WriteString("# vibe anomaly report\n\n")
	fmt.Fprintf(&b, "- timestamp: %s\n", now.Format(time.RFC3339))
	fmt.Fprintf(&b, "- kind: %s\n", kind)
	if detail != "" {
		fmt.Fprintf(&b, "- detail: %s\n", oneLine(detail))
	}
	fmt.Fprintf(&b, "- model: %s\n", strings.TrimSpace(a.cfg.Model))
	fmt.Fprintf(&b, "- provider kind: %s\n", providerKindForReport(a.cfg))
	fmt.Fprintf(&b, "- context window: %d, max tokens: %d, keep tool results: %d\n", window, a.cfg.MaxTokens, a.keepToolResults())
	fmt.Fprintf(&b, "- session: %s, messages: %d, estimated tokens: %d, tool calls this turn: %d\n", sessionID, messages, estimated, a.ToolCallsThisTurn())
	if a.side != nil {
		fmt.Fprintf(&b, "- sidecar: %t\n", a.side.Enabled())
	}
	if compactions, lastErr := a.compactionSnapshot(); compactions > 0 || lastErr != "" {
		fmt.Fprintf(&b, "- compactions: %d, last error: %s\n", compactions, lastErr)
	}
	budget := a.computeBudget(a.buildSystemPrompt())
	if budget.Transcript > 0 {
		fmt.Fprintf(&b, "- transcript budget: %d, compacts at: %d\n", budget.Transcript, a.transcriptFullAt(budget.Transcript))
		if a.sess != nil {
			hist := a.sess.MessagesReadOnly()
			masked, maskedCount := maskToolResults(hist, a.maskBeforeForState(hist, a.sess.Generation(), budget.Transcript))
			elided := 0
			for i := range masked {
				if i < len(hist) && len(hist[i].Content) > len(masked[i].Content) {
					elided += len(hist[i].Content) - len(masked[i].Content)
				}
			}
			fmt.Fprintf(&b, "- wire masking: %d results elided, %d bytes hidden\n", maskedCount, elided)
		}
	}
	fmt.Fprintf(&b, "- goal: sha256:%s (%d chars, %d words)\n", goalHash, len([]rune(goal)), len(strings.Fields(goal)))
	if inProgress, pending := a.openTodoItems(); len(inProgress)+len(pending) > 0 {
		fmt.Fprintf(&b, "- checklist: %d in progress, %d pending\n", len(inProgress), len(pending))
	}

	tools, exts, events, resultBytes, failures, distinctPaths := a.collectAnomalyStats()
	if len(tools) > 0 {
		b.WriteString("\n## tool calls\n")
		names := make([]string, 0, len(tools))
		for name := range tools {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			fmt.Fprintf(&b, "- %s: %d\n", name, tools[name])
		}
		fmt.Fprintf(&b, "- distinct paths: %d, tool-result bytes: %d, results with an error marker: %d\n", distinctPaths, resultBytes, failures)
	}
	if len(exts) > 0 {
		b.WriteString("\n## file kinds (extension only)\n")
		names := make([]string, 0, len(exts))
		for ext := range exts {
			names = append(names, ext)
		}
		sort.Strings(names)
		for _, ext := range names {
			fmt.Fprintf(&b, "- %s: %d\n", ext, exts[ext])
		}
	}
	if len(events) > 0 {
		b.WriteString("\n## recent calls\n")
		for _, ev := range events {
			target := "no path"
			if ev.HasPath {
				target = ev.PathID
				if ev.Ext != "" {
					target += " " + ev.Ext
				}
			}
			outcome := "ok"
			if ev.Failed {
				outcome = "failed"
			}
			if ev.Cached {
				outcome += " cached"
			}
			extra := ""
			if ev.Sig != "" {
				extra = " " + ev.Sig
			}
			if ev.Range != "" {
				extra += " " + ev.Range
			}
			fmt.Fprintf(&b, "- %s%s %s %s\n", ev.Tool, extra, target, outcome)
		}
	}
	if repeats := repeatedSignatures(events); len(repeats) > 0 {
		b.WriteString("\n## repeated calls\n")
		for _, line := range repeats {
			fmt.Fprintf(&b, "- %s\n", line)
		}
	}
	b.WriteString("\nNo task text, file name, command or output is included in this report.\n")
	return b.String()
}

// collectAnomalyStats walks the session transcript and returns anonymized
// counters plus the last calls. Paths are replaced by stable per-report ids.
func (a *Agent) collectAnomalyStats() (map[string]int, map[string]int, []anomalyEvent, int, int, int) {
	tools := map[string]int{}
	exts := map[string]int{}
	pathIDs := map[string]string{}
	var events []anomalyEvent
	resultBytes := 0
	failures := 0
	if a == nil || a.sess == nil {
		return tools, exts, events, 0, 0, 0
	}
	nextPathID := func(path string) string {
		clean := filepath.Clean(strings.TrimSpace(path))
		if id, ok := pathIDs[clean]; ok {
			return id
		}
		id := fmt.Sprintf("path#%d", len(pathIDs)+1)
		pathIDs[clean] = id
		return id
	}
	hist := a.sess.MessagesReadOnly()
	lastEvent := -1
	for _, m := range hist {
		if m.Role == "tool" {
			resultBytes += len(m.Content)
			if strings.HasPrefix(strings.TrimSpace(m.Content), "[already in context]") && lastEvent >= 0 {
				events[lastEvent].Cached = true
			}
			if looksLikeToolError(m.Content) {
				failures++
				if lastEvent >= 0 {
					events[lastEvent].Failed = true
				}
			}
			continue
		}
		for _, call := range m.ToolCalls {
			name := strings.TrimSpace(call.Function.Name)
			if name == "" {
				name = "unknown"
			}
			tools[name]++
			ev := anomalyEvent{Tool: name, Sig: reportCallSignature(call, nextPathID), Range: reportCallRange(call)}
			if path := toolCallPath(call); path != "" {
				ev.HasPath = true
				ev.PathID = nextPathID(path)
				ev.Ext = reportExtension(path)
				if ev.Ext != "" {
					exts[ev.Ext]++
				}
			}
			events = append(events, ev)
			lastEvent = len(events) - 1
		}
	}
	if len(events) > anomalyRecentCalls {
		events = events[len(events)-anomalyRecentCalls:]
	}
	return tools, exts, events, resultBytes, failures, len(pathIDs)
}

// toolCallPath extracts the only argument that names a location, for the
// report's path ids. Command text and free-form values are never read.
func toolCallPath(call ollama.MessageToolCall) string {
	args := call.Function.Arguments
	if len(args) == 0 {
		return ""
	}
	for _, key := range []string{"file_path", "path", "notebook_path", "target_directory"} {
		if value, ok := args[key].(string); ok && strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// toolCallSignature fingerprints a call: the tool plus every argument, with
// paths replaced by their report id and free text by a short hash. Two identical
// inspections look identical, which is exactly what a loop needs to show.
func reportCallSignature(call ollama.MessageToolCall, pathID func(string) string) string {
	args := call.Function.Arguments
	if len(args) == 0 {
		return "sig#" + shortHash(call.Function.Name)
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys)+1)
	parts = append(parts, strings.ToLower(call.Function.Name))
	for _, k := range keys {
		switch v := args[k].(type) {
		case string:
			if isReportPathKey(k) {
				parts = append(parts, k+"="+pathID(v))
			} else {
				parts = append(parts, k+"=#"+shortHash(v))
			}
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				continue
			}
			parts = append(parts, k+"="+string(raw))
		}
	}
	return "sig#" + shortHash(strings.Join(parts, "\x1f"))
}

func isReportPathKey(key string) bool {
	switch key {
	case "file_path", "path", "notebook_path", "target_directory":
		return true
	}
	return false
}

// toolCallRange names the slice of a file a Read asked for; line numbers are not
// identifying and tell a chunked scan from a repeated single range.
func reportCallRange(call ollama.MessageToolCall) string {
	args := call.Function.Arguments
	if len(args) == 0 {
		return ""
	}
	start := intFromArg(args["start_line"])
	end := intFromArg(args["end_line"])
	limit := intFromArg(args["limit"])
	switch {
	case start > 0 || end > 0:
		if end > 0 {
			return fmt.Sprintf("lines %d-%d", start, end)
		}
		return fmt.Sprintf("lines %d-", start)
	case limit > 0:
		return fmt.Sprintf("limit %d", limit)
	}
	if maxBytes := intFromArg(args["max_bytes"]); maxBytes > 0 {
		return fmt.Sprintf("max %dB", maxBytes)
	}
	return ""
}

func intFromArg(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	}
	return 0
}

// repeatedSignatures reports calls that repeated exactly, most frequent first.
func repeatedSignatures(events []anomalyEvent) []string {
	counts := map[string]int{}
	labels := map[string]string{}
	for _, ev := range events {
		if ev.Sig == "" {
			continue
		}
		counts[ev.Sig]++
		if labels[ev.Sig] == "" {
			labels[ev.Sig] = ev.Tool
			if ev.HasPath {
				labels[ev.Sig] += " " + ev.PathID
			}
		}
	}
	type row struct {
		sig   string
		count int
	}
	rows := make([]row, 0, len(counts))
	for sig, count := range counts {
		if count > 1 {
			rows = append(rows, row{sig, count})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].count != rows[j].count {
			return rows[i].count > rows[j].count
		}
		return rows[i].sig < rows[j].sig
	})
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s ×%d (%s)", r.sig, r.count, labels[r.sig]))
	}
	return out
}

func reportExtension(path string) string {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	if ext == "" {
		return ""
	}
	return ext
}

// looksLikeToolError is a content-free heuristic: it only inspects the first
// bytes of a result for the markers the tools themselves write.
func looksLikeToolError(content string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(content))
	if trimmed == "" {
		return false
	}
	return strings.HasPrefix(trimmed, "error") ||
		strings.Contains(trimmed, "(exit error") ||
		strings.Contains(trimmed, "not valid json") ||
		strings.HasPrefix(trimmed, "blocked")
}

func (a *Agent) currentGoalSnapshot() string {
	if a == nil {
		return ""
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return strings.TrimSpace(a.currentGoal)
}

// providerKindForReport names the protocol, never the endpoint: a hostname can
// identify a machine or a person.
func providerKindForReport(cfg *config.Config) string {
	if cfg == nil {
		return "unknown"
	}
	if cfg.IsModelOpenAI() {
		return "openai-compatible"
	}
	return "ollama"
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
