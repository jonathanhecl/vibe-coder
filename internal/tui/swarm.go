package tui

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
)

var (
	swarmColsMu   sync.Mutex
	swarmLastCols = map[*HybridUI]int{}
)

// ShowSwarm renders a compact, one-line-per-worker overview of a swarm run.
// Raw worker token streams are never printed here; use /swarm inspect <id> to
// read a specific worker's full output.
func (u *PlainUI) ShowSwarm(snap SwarmSnapshot) {
	if u == nil {
		return
	}
	if snap.Active && snap.Total > 0 {
		u.capture.setTaskLabel(fmt.Sprintf("swarm %d/%d", snap.Done, snap.Total))
	} else {
		u.capture.setTaskLabel("")
	}
	if len(snap.Workers) == 0 {
		return
	}
	// Only print plain lines on the initial queued snapshot and once the swarm
	// finishes so non-TTY logs are not spammed on intermediate activity ticks.
	if snap.Active && !u.outIsTTY && !isAllSwarmQueued(snap) {
		return
	}
	u.stopSpinner()
	u.mu.Lock()
	defer u.mu.Unlock()
	u.flushPendingToolLocked()
	renderSwarmPlain(u.out, u.style, snap)
}

func isAllSwarmQueued(snap SwarmSnapshot) bool {
	if snap.Done > 0 || snap.Failed > 0 {
		return false
	}
	for _, wk := range snap.Workers {
		if strings.ToLower(strings.TrimSpace(wk.State)) != "queued" {
			return false
		}
	}
	return len(snap.Workers) > 0
}

func swarmProfileBadge(snap SwarmSnapshot) string {
	profile := strings.TrimSpace(snap.Profile)
	if profile == "" {
		return ""
	}
	if snap.TotalPhases > 1 && snap.Phase > 0 {
		return fmt.Sprintf("[%s P%d/%d]", profile, snap.Phase, snap.TotalPhases)
	}
	return fmt.Sprintf("[%s]", profile)
}

func isSwarmDowngradedProfile(profile string) bool {
	switch strings.ToLower(strings.TrimSpace(profile)) {
	case "phased", "single-model", "sequential":
		return true
	default:
		return false
	}
}

func clampSwarmBar(done, total, barWidth int) int {
	if total <= 0 || barWidth <= 0 || done <= 0 {
		return 0
	}
	filled := done * barWidth / total
	if filled > barWidth {
		return barWidth
	}
	if filled < 0 {
		return 0
	}
	return filled
}

func renderSwarmPlain(w io.Writer, st Style, snap SwarmSnapshot) {
	header := "Swarm"
	if badge := swarmProfileBadge(snap); badge != "" {
		header += " " + badge
	}
	header += fmt.Sprintf(" %d/%d done", snap.Done, snap.Total)
	if snap.Failed > 0 {
		header += fmt.Sprintf(", %d failed", snap.Failed)
	}
	if snap.Elapsed > 0 {
		header += fmt.Sprintf(" (%s)", snap.Elapsed.Round(100*time.Millisecond))
	}
	if st.Enabled() {
		fmt.Fprintf(w, "\n%s %s\n", st.BoldBlue("◆"), st.BoldBlue(header))
	} else {
		fmt.Fprintf(w, "\n%s\n", header)
	}
	if note := strings.TrimSpace(snap.PlanNote); note != "" {
		line := "  Plan: " + truncateInline(note, 100)
		if st.Enabled() {
			fmt.Fprintf(w, "%s\n", st.Dim(line))
		} else {
			fmt.Fprintf(w, "%s\n", line)
		}
	}
	for _, wk := range snap.Workers {
		glyph, color := swarmGlyph(st, wk.State)
		tag := wk.ModelTag
		if tag == "" {
			tag = wk.Role
		}
		meta := ""
		if wk.Isolated {
			meta = " · worktree"
		}
		dur := ""
		if wk.Elapsed > 0 {
			dur = fmt.Sprintf(" (%s)", wk.Elapsed.Round(100*time.Millisecond))
		}
		line := fmt.Sprintf("%-12s [%-5s] %s%s", wk.ID, tag, truncateInline(wk.Title, 44), meta)
		if wk.Activity != "" && wk.State == "running" {
			line += " — " + truncateInline(wk.Activity, 32)
		}
		line += dur
		if st.Enabled() {
			fmt.Fprintf(w, "  %s  %s\n", color(glyph), line)
		} else {
			fmt.Fprintf(w, "  %s  %s\n", glyph, line)
		}
	}
}

func (h *HybridUI) showSwarm(snap SwarmSnapshot) {
	if h == nil || h.plain == nil {
		return
	}
	if snap.Active && snap.Total > 0 {
		h.plain.capture.setTaskLabel(fmt.Sprintf("swarm %d/%d", snap.Done, snap.Total))
	} else {
		h.plain.capture.setTaskLabel("")
	}
	if len(snap.Workers) == 0 {
		h.resetSwarmRenderState()
		return
	}
	if !h.plain.style.Enabled() {
		h.resetSwarmRenderState()
		h.plain.ShowSwarm(snap)
		return
	}

	h.plain.stopSpinner()
	h.plain.mu.Lock()
	defer h.plain.mu.Unlock()

	hadInterleaved := h.plain.pendingActive || h.plain.streamingAssistant || h.thinkActive
	h.plain.flushPendingToolLocked()
	h.plain.endAssistantLineLocked()
	h.closeHybridThinkingLocked(false)

	cols := h.terminalCols()
	prevRows := h.swarmRenderedRows
	prevCols, hasPrevCols := getSwarmLastCols(h)
	// Skip cursor-up overwrite when interleaved output was flushed above,
	// when the terminal was resized since the last paint, or on ultra-narrow
	// terminals where wrapping can diverge from strings.Count.
	if hadInterleaved || (cols > 0 && cols < 12) || (hasPrevCols && cols != prevCols) {
		prevRows = 0
	}

	box, rows := h.renderSwarmBox(snap)
	if rows == 0 {
		return
	}
	paint := func() {
		if prevRows > 0 {
			_, _ = fmt.Fprintf(h.plain.out, "\x1b[%dA\r\x1b[J%s\n", prevRows, box)
		} else {
			_, _ = fmt.Fprintf(h.plain.out, "%s\n", box)
		}
	}
	if h.plain.capture.live() {
		h.plain.capture.withFooterHidden(paint)
	} else {
		paint()
	}
	if snap.Active {
		h.swarmRenderedRows = rows
		setSwarmLastCols(h, cols)
	} else {
		h.swarmRenderedRows = 0
		clearSwarmLastCols(h)
	}
}

func (h *HybridUI) resetSwarmRenderState() {
	h.plain.mu.Lock()
	h.swarmRenderedRows = 0
	h.plain.mu.Unlock()
	clearSwarmLastCols(h)
}

func getSwarmLastCols(h *HybridUI) (int, bool) {
	swarmColsMu.Lock()
	defer swarmColsMu.Unlock()
	cols, ok := swarmLastCols[h]
	return cols, ok
}

func setSwarmLastCols(h *HybridUI, cols int) {
	swarmColsMu.Lock()
	swarmLastCols[h] = cols
	swarmColsMu.Unlock()
}

func clearSwarmLastCols(h *HybridUI) {
	swarmColsMu.Lock()
	delete(swarmLastCols, h)
	swarmColsMu.Unlock()
}

func (h *HybridUI) renderSwarmBox(snap SwarmSnapshot) (string, int) {
	width := h.hybridBoxWidth()
	if width < 6 {
		width = 6
	}
	innerWidth := width - 2

	const barWidth = 10
	filled := clampSwarmBar(snap.Done, snap.Total, barWidth)
	bar := lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Render(strings.Repeat("█", filled)) +
		lipgloss.NewStyle().Foreground(lipgloss.Color("239")).Render(strings.Repeat("░", barWidth-filled))

	title := lipgloss.NewStyle().Foreground(lipgloss.Color("81")).Bold(true).Render("Swarm")
	badge := ""
	if rawBadge := swarmProfileBadge(snap); rawBadge != "" {
		if isSwarmDowngradedProfile(snap.Profile) {
			badge = " " + lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Render(rawBadge)
		} else {
			badge = " " + lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Render(rawBadge)
		}
	}
	count := fmt.Sprintf("%d/%d done", snap.Done, snap.Total)
	if snap.Failed > 0 {
		count += fmt.Sprintf(" · %d failed", snap.Failed)
	}
	if snap.Elapsed > 0 {
		count += fmt.Sprintf(" · %s", snap.Elapsed.Round(100*time.Millisecond))
	}
	header := fmt.Sprintf("%s%s  %s  %s", title, badge, lipgloss.NewStyle().Foreground(lipgloss.Color("250")).Render(count), bar)

	lines := []string{header}
	tagStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	speedTagStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("81"))
	mainTagStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("220"))
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("245"))

	if note := strings.TrimSpace(snap.PlanNote); note != "" {
		maxNote := width - 10 // border(2) + padding(2) + "Plan: "(6)
		if maxNote < 4 {
			maxNote = 4
		}
		lines = append(lines, dimStyle.Render("Plan: "+truncateInline(note, maxNote)))
	}

	for _, wk := range snap.Workers {
		glyph, color := swarmGlyph(h.plain.style, wk.State)
		tag := wk.ModelTag
		if tag == "" {
			tag = wk.Role
		}
		renderedTag := tagStyle.Render(fmt.Sprintf("[%s]", tag))
		switch strings.ToLower(tag) {
		case "speed":
			renderedTag = speedTagStyle.Render("[speed]")
		case "main":
			renderedTag = mainTagStyle.Render("[main ]")
		}
		meta := ""
		if wk.Isolated {
			meta = dimStyle.Render(" · worktree")
		}
		activity := ""
		if wk.Activity != "" && wk.State == "running" {
			activity = dimStyle.Render(" — " + truncateInline(wk.Activity, 32))
		}
		dur := ""
		if wk.Elapsed > 0 {
			dur = dimStyle.Render(fmt.Sprintf(" (%s)", wk.Elapsed.Round(100*time.Millisecond)))
		}
		label := truncateInline(wk.Title, 40)
		if wk.State == "done" {
			label = dimStyle.Render(label)
		}
		lines = append(lines, fmt.Sprintf("%s %-12s %s %s%s%s%s", color(glyph), wk.ID, renderedTag, label, meta, activity, dur))
	}

	border := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("74")).
		Padding(0, 1).
		Width(innerWidth)
	rendered := border.Render(strings.Join(lines, "\n"))
	return rendered, strings.Count(rendered, "\n") + 1
}

func swarmGlyph(st Style, state string) (string, func(string) string) {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "running":
		return "◐", st.BoldCyan
	case "done":
		return "✓", st.Green
	case "failed":
		return "✗", st.Red
	case "cancelled":
		return "⊘", st.Yellow
	default:
		return "○", st.Dim
	}
}
