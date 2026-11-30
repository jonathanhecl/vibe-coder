package tui

import (
	"fmt"
	"io"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// WriteCommandBox renders a slash command's output inside a gray rounded box,
// so a response reads as the answer to the command instead of chat. The title
// is the command name (for example "/session"). A non-terminal writer gets the
// plain body, with no border, so pipes and logs stay parseable.
func WriteCommandBox(w io.Writer, st Style, title, body string) {
	body = strings.TrimRight(body, "\n")
	if strings.TrimSpace(body) == "" {
		return
	}
	cols := terminalColumns(w)
	if cols <= 0 {
		fmt.Fprintln(w, body)
		return
	}

	border := lipgloss.NewStyle()
	label := lipgloss.NewStyle()
	if st.Enabled() {
		border = border.Foreground(lipgloss.Color("240"))
		label = label.Foreground(lipgloss.Color("245")).Bold(true)
	}
	title = strings.TrimSpace(title)
	if title != "" {
		title = label.Render(title)
	}
	fmt.Fprintln(w, renderBoxWithTitle(strings.Split(body, "\n"), border, fitBoxWidth(cols), title))
}
