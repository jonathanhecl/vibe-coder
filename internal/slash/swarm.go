package slash

import (
	"fmt"
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/swarm"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

// SwarmTaskFromSlash extracts the objective from "/swarm <objective>",
// excluding read-only control subcommands (status, inspect, help).
func SwarmTaskFromSlash(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	fields := strings.Fields(trimmed)
	if len(fields) < 2 || !strings.EqualFold(fields[0], "/swarm") {
		return "", false
	}
	switch strings.ToLower(fields[1]) {
	case "status", "inspect", "help":
		return "", false
	}
	task := strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
	return task, task != ""
}

// FormatSwarmPrompt builds the coordinator instruction for the main model.
func FormatSwarmPrompt(objective string) string {
	return fmt.Sprintf(`[swarm] %s

Act as the swarm coordinator:
- Decompose this objective into 2 to 5 focused, non-overlapping tasks for the Swarm tool.
- Use role="reader" (tier="auto", routed to speed/sidecar) for exploration and mapping.
- Use role="author" (tier="auto", routed to main in isolated git worktrees) for independent file edits; avoid assigning the same file to two authors.
- Use role="verifier" (tier="auto", routed to speed/sidecar) for targeted checks when useful.
- Call the Swarm tool once with clear titles and self-contained prompts, then synthesize a concise final summary from its results (and fix any conflict or failure reported).`, objective)
}

func runSwarmCommand(c *Ctx, args []string) error {
	st := tui.NewStyle(c.Out)
	if c.Swarm == nil {
		fmt.Fprintln(c.Out, st.Dim("Swarm orchestration is unavailable in this session."))
		return nil
	}
	if len(args) == 0 || strings.EqualFold(args[0], "status") {
		printSwarmStatus(c, c.Swarm.LastSnapshot())
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "help":
		printSwarmUsage(c)
		return nil
	case "inspect":
		if len(args) < 2 {
			fmt.Fprintln(c.Out, "Usage: /swarm inspect <worker-id>")
			return nil
		}
		wk, ok := c.Swarm.Inspect(args[1])
		if !ok {
			fmt.Fprintf(c.Out, "Worker %q not found in the latest swarm run.\n", args[1])
			return nil
		}
		printSwarmWorkerDetail(c, wk)
		return nil
	default:
		objective := strings.TrimSpace(strings.Join(args, " "))
		fmt.Fprintf(c.Out, "%s %s\n", st.BoldCyan("[swarm] Coordinator starting:"), st.BrightWhite(objective))
		fmt.Fprintln(c.Out, st.Dim("Planning swarm execution..."))
		return nil
	}
}

func printSwarmStatus(c *Ctx, snap swarm.Snapshot) {
	st := tui.NewStyle(c.Out)
	if snap.TotalCount == 0 {
		fmt.Fprintln(c.Out, st.Dim("No swarm run recorded yet."))
		printSwarmUsage(c)
		return
	}
	state := "finished"
	if snap.Active {
		state = "active"
	}
	profileTag := ""
	if p := strings.TrimSpace(snap.Profile); p != "" {
		if snap.TotalPhases > 1 && snap.Phase > 0 {
			profileTag = fmt.Sprintf(" [%s P%d/%d]", p, snap.Phase, snap.TotalPhases)
		} else {
			profileTag = fmt.Sprintf(" [%s]", p)
		}
	}
	fmt.Fprintf(c.Out, "Swarm (%s)%s: %d/%d done", state, profileTag, snap.DoneCount, snap.TotalCount)
	if snap.FailedCount > 0 {
		fmt.Fprintf(c.Out, ", %d failed", snap.FailedCount)
	}
	if d := snap.Elapsed(time.Now()); d > 0 {
		fmt.Fprintf(c.Out, " (%s)", d.Round(100*time.Millisecond))
	}
	fmt.Fprintln(c.Out)
	if snap.Goal != "" {
		fmt.Fprintf(c.Out, "Goal: %s\n", snap.Goal)
	}
	if note := strings.TrimSpace(snap.PlanNote); note != "" {
		fmt.Fprintf(c.Out, "Plan: %s\n", note)
	}
	for _, w := range snap.Workers {
		iso := ""
		if w.Isolated {
			iso = " · worktree"
		}
		tag := w.ModelName
		if w.OrigTier != "" && w.OrigTier != swarm.TierAuto && !strings.EqualFold(string(w.OrigTier), w.ModelName) {
			tag = fmt.Sprintf("%s->%s", w.OrigTier, w.ModelName)
		}
		fmt.Fprintf(c.Out, "  - %-12s [%-5s] %-9s %s%s\n", w.ID, tag, w.State, w.Title, iso)
	}
	fmt.Fprintln(c.Out, st.Dim("Use /swarm inspect <worker-id> to view a worker's full output."))
}

func printSwarmWorkerDetail(c *Ctx, w swarm.WorkerStatus) {
	st := tui.NewStyle(c.Out)
	fmt.Fprintf(c.Out, "%s %s (%s/%s, %s)\n", st.BoldCyan("Worker"), st.BrightWhite(w.ID), w.Role, w.ModelName, w.State)
	if w.Title != "" {
		fmt.Fprintf(c.Out, "Task: %s\n", w.Title)
	}
	if w.Turns > 0 {
		fmt.Fprintf(c.Out, "Turns: %d\n", w.Turns)
	}
	if d := w.Elapsed(time.Now()); d > 0 {
		fmt.Fprintf(c.Out, "Elapsed: %s\n", d.Round(100*time.Millisecond))
	}
	if len(w.ChangedFiles) > 0 {
		fmt.Fprintf(c.Out, "Changed files: %s\n", strings.Join(w.ChangedFiles, ", "))
	}
	if w.Err != "" {
		fmt.Fprintf(c.Out, "%s %s\n", st.Red("Error:"), w.Err)
	}
	if strings.TrimSpace(w.Output) != "" {
		fmt.Fprintf(c.Out, "\n%s\n", strings.TrimSpace(w.Output))
	} else {
		fmt.Fprintln(c.Out, st.Dim("\n(no output recorded)"))
	}
}

func printSwarmUsage(c *Ctx) {
	fmt.Fprintln(c.Out, "Usage:")
	fmt.Fprintln(c.Out, "  /swarm <objective>          Decompose and run a local-first worker swarm")
	fmt.Fprintln(c.Out, "  /swarm status               Show the latest swarm overview")
	fmt.Fprintln(c.Out, "  /swarm inspect <worker-id>  Show full output for one worker")
}
