package tui

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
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
	// Only print plain lines once a swarm finishes (or on first queued snapshot)
	// to avoid spamming non-TTY logs on every intermediate activity tick.
	if snap.Active && !u.outIsTTY {
		return
	}
	u.stopSpinner()
	u.mu.Lock()
	defer u.mu.Unlock()
	u.flushPendingToolLocked()
	renderSwarmPlain(u.out, u.style, snap)
}

func renderSwarmPlain(w io.Writer, st Style, snap SwarmSnapshot) {
	header := fmt.Sprintf("Swarm %d/%d done", snap.Done, snap.Total)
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
	if h == nil {
		return
	}
	if snap.Active && snap.Total > 0 {
		h.plain.capture.setTaskLabel(fmt.Sprintf("swarm %d/%d", snap.Done, snap.Total))
	} else {
		h.plain.capture.setTaskLabel("")
	}
	if len(snap.Workers) == 0 {
		return
	}
	if !h.plain.style.Enabled() {
		h.plain.ShowSwarm(snap)
		return
	}

	h.plain.stopSpinner()
	h.plain.mu.Lock()
	defer h.plain.mu.Unlock()

	h.plain.flushPendingToolLocked()
	h.plain.endAssistantLineLocked()
	h.closeHybridThinkingLocked(false)

	box, rows := h.renderSwarmBox(snap)
	if rows == 0 {
		return
	}
	prevRows := h.swarmRenderedRows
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
	} else {
		h.swarmRenderedRows = 0
	}
}

func (h *HybridUI) renderSwarmBox(snap SwarmSnapshot) (string, int) {
	const barWidth = 10
	filled := 0
	if snap.Total > 0 {
		filled = snap.Done * barWidth / snap.Total
	}
	bar := lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Render(strings.Repeat("█", filled)) +
		lipgloss.NewStyle().Foreground(lipgloss.Color("239")).Render(strings.Repeat("░", barWidth-filled))

	title := lipgloss.NewStyle().Foreground(lipgloss.Color("81")).Bold(true).Render("Swarm")
	count := fmt.Sprintf("%d/%d done", snap.Done, snap.Total)
	if snap.Failed > 0 {
		count += fmt.Sprintf(" · %d failed", snap.Failed)
	}
	if snap.Elapsed > 0 {
		count += fmt.Sprintf(" · %s", snap.Elapsed.Round(100*time.Millisecond))
	}
	header := fmt.Sprintf("%s  %s  %s", title, lipgloss.NewStyle().Foreground(lipgloss.Color("250")).Render(count), bar)

	lines := []string{header}
	tagStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	speedTagStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("81"))
	mainTagStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("220"))
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("245"))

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

	width := h.hybridBoxWidth()
	border := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("74")).
		Padding(0, 1).
		Width(width - 2)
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
