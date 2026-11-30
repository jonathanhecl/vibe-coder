package slash

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/metrics"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// runSessionAnalysisCommand implements /session: a read-only analysis of the
// current session (messages, tokens, speed, tools). It never resumes or mutates
// anything.
func runSessionAnalysisCommand(c *Ctx, _ []string) error {
	if c.Session == nil {
		fmt.Fprintln(c.Out, "No active session.")
		return nil
	}
	st := tui.NewStyle(c.Out)
	tui.WriteBlock(c.Out, st, "session", sessionAnalysisRows(c))
	return nil
}

// sessionAnalysisRows builds the analytics shown by /session. Metrics are
// optional: a fresh session and a run without metrics still get the message,
// token and tool breakdown.
func sessionAnalysisRows(c *Ctx) []tui.Row {
	rows := make([]tui.Row, 0, 28)

	model := ""
	window := 0
	project := strings.TrimSpace(c.Session.ProjectPath())
	if c.Cfg != nil {
		model = strings.TrimSpace(c.Cfg.Model)
		window = c.Cfg.ContextWindow
		if project == "" {
			project = c.Cfg.Cwd
		}
	}
	mode := "permanent"
	if c.Cfg.Mode() != "" {
		mode = c.Cfg.Mode()
	}
	rows = append(rows,
		tui.Row{Label: "ID", Plain: c.Session.ID()},
		tui.Row{Label: "Mode", Plain: mode},
		tui.Row{Label: "Project", Plain: project},
		tui.Row{Label: "Model", Plain: model},
	)

	transcript := c.Session.FullTranscript()
	users, assistants, toolResults := 0, 0, 0
	toolCounts := map[string]int{}
	toolMessages := 0
	var first, last time.Time
	for _, m := range transcript {
		if m.Anchor {
			continue
		}
		switch m.Role {
		case "user":
			users++
		case "assistant":
			assistants++
		case "tool":
			toolResults++
			if strings.TrimSpace(m.ToolName) != "" {
				toolCounts[m.ToolName]++
				toolMessages++
			}
		}
		if !m.Timestamp.IsZero() {
			if first.IsZero() || m.Timestamp.Before(first) {
				first = m.Timestamp
			}
			if last.IsZero() || m.Timestamp.After(last) {
				last = m.Timestamp
			}
		}
	}
	if toolMessages == 0 {
		// No tool results (an interrupted run): count the calls the model
		// emitted instead, without double-counting results.
		for _, m := range transcript {
			for _, call := range m.ToolCalls {
				name := strings.TrimSpace(call.Function.Name)
				if name != "" {
					toolCounts[name]++
				}
			}
		}
	}

	rows = append(rows,
		tui.Row{Label: "Working", Plain: fmt.Sprintf("%d", c.Session.MessageCount()), Section: "Messages"},
		tui.Row{Label: "Archived", Plain: fmt.Sprintf("%d", c.Session.ArchivedCount()), Section: "Messages"},
		tui.Row{Label: "Total", Plain: fmt.Sprintf("%d", len(transcript)-countAnchors(transcript)), Section: "Messages"},
		tui.Row{Label: "User", Plain: fmt.Sprintf("%d", users), Section: "Messages"},
		tui.Row{Label: "Assistant", Plain: fmt.Sprintf("%d", assistants), Section: "Messages"},
		tui.Row{Label: "Tool results", Plain: fmt.Sprintf("%d", toolResults), Section: "Messages"},
	)

	tokens := c.Session.TokenEstimate()
	pct := 0
	if window > 0 {
		pct = min(100, tokens*100/window)
	}
	fill := fmt.Sprintf("%d%%", pct)
	detail := fmt.Sprintf("%s / %s tokens", formatTokenCount(tokens), formatTokenCount(window))
	rows = append(rows,
		tui.Row{Label: "Context", Plain: detail, Section: "Tokens"},
		tui.Row{Label: "Fill", Plain: fill + " " + renderTokenBar(pct, 20), Section: "Tokens"},
	)

	summary := metrics.Summary{}
	if reporter, ok := c.Agent.(statsReporter); ok && reporter != nil {
		summary = reporter.MetricsSummary()
	}
	rows = append(rows,
		tui.Row{Label: "Prompt", Plain: fmt.Sprintf("%d", summary.PromptTokens), Section: "Tokens"},
		tui.Row{Label: "Completion", Plain: fmt.Sprintf("%d", summary.CompletionTokens), Section: "Tokens"},
	)

	rows = append(rows, tui.Row{Label: "Requests", Plain: fmt.Sprintf("%d", summary.Requests), Section: "Performance"})
	if summary.Requests > 0 {
		rows = append(rows,
			tui.Row{Label: "Speed", Plain: formatGenerationSpeed(summary), Section: "Performance"},
			tui.Row{Label: "Eval time", Plain: formatMS(summary.EvalMS), Section: "Performance"},
			tui.Row{Label: "Prompt eval", Plain: formatMS(summary.PromptEvalMS), Section: "Performance"},
			tui.Row{Label: "Wall time", Plain: formatMS(summary.WallMS), Section: "Performance"},
			tui.Row{Label: "Avg wall", Plain: fmt.Sprintf("%d ms/request", summary.WallMS/int64(summary.Requests)), Section: "Performance"},
		)
		if summary.Errors > 0 {
			rows = append(rows, tui.Row{Label: "Errors", Plain: fmt.Sprintf("%d", summary.Errors), Section: "Performance"})
		}
		if summary.Compactions > 0 {
			rows = append(rows, tui.Row{Label: "Compactions", Plain: fmt.Sprintf("%d", summary.Compactions), Section: "Performance"})
		}
		if summary.ToolResultsMasked > 0 {
			rows = append(rows, tui.Row{Label: "Results masked", Plain: fmt.Sprintf("%d", summary.ToolResultsMasked), Section: "Performance"})
		}
	} else {
		rows = append(rows, tui.Row{Label: "Speed", Plain: "n/a (no requests yet)", Section: "Performance"})
	}

	rows = append(rows, tui.Row{Label: "Calls", Plain: fmt.Sprintf("%d", sumToolCounts(toolCounts)), Section: "Tools"})
	top := topToolCounts(toolCounts, 8)
	for _, tc := range top {
		rows = append(rows, tui.Row{Label: tc.name, Plain: fmt.Sprintf("%d", tc.count), Section: "Tools"})
	}
	if rest := sumToolCounts(toolCounts) - sumToolTop(top); rest > 0 {
		rows = append(rows, tui.Row{Label: "other", Plain: fmt.Sprintf("%d", rest), Section: "Tools"})
	}

	if !first.IsZero() && !last.IsZero() {
		rows = append(rows,
			tui.Row{Label: "First message", Plain: first.Local().Format("2006-01-02 15:04"), Section: "Activity"},
			tui.Row{Label: "Last message", Plain: last.Local().Format("2006-01-02 15:04"), Section: "Activity"},
			tui.Row{Label: "Duration", Plain: formatSessionDuration(last.Sub(first)), Section: "Activity"},
		)
	}

	return rows
}

func countAnchors(msgs []session.Message) int {
	count := 0
	for _, m := range msgs {
		if m.Anchor {
			count++
		}
	}
	return count
}

type toolCount struct {
	name  string
	count int
}

func topToolCounts(counts map[string]int, limit int) []toolCount {
	out := make([]toolCount, 0, len(counts))
	for name, count := range counts {
		out = append(out, toolCount{name: name, count: count})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].count != out[j].count {
			return out[i].count > out[j].count
		}
		return out[i].name < out[j].name
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func sumToolCounts(counts map[string]int) int {
	total := 0
	for _, count := range counts {
		total += count
	}
	return total
}

func sumToolTop(top []toolCount) int {
	total := 0
	for _, tc := range top {
		total += tc.count
	}
	return total
}

func formatGenerationSpeed(summary metrics.Summary) string {
	if summary.CompletionTokens <= 0 {
		return "n/a"
	}
	if summary.EvalMS > 0 {
		return fmt.Sprintf("%.1f tok/s", float64(summary.CompletionTokens)/(float64(summary.EvalMS)/1000))
	}
	// OpenAI-compatible providers report token counts without timings; wall
	// time is a coarser throughput, but better than dropping the number.
	if summary.WallMS > 0 {
		return fmt.Sprintf("%.1f tok/s (wall)", float64(summary.CompletionTokens)/(float64(summary.WallMS)/1000))
	}
	return "n/a"
}

func formatMS(ms int64) string {
	if ms <= 0 {
		return "n/a"
	}
	return fmt.Sprintf("%d ms", ms)
}

func formatSessionDuration(d time.Duration) string {
	if d < time.Minute {
		return d.Round(time.Second).String()
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
}
