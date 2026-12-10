package slash

import (
	"context"
	"fmt"
	"strings"
)

// pagedMemoryAgent is the optional slice of the agent runtime that manages the
// experimental per-session paged context graph. Kept as a local interface so
// fakes without it continue compiling.
type pagedMemoryAgent interface {
	SetPagedMemoryMode(ctx context.Context, rawMode string) error
	PagedMemoryMode() string
	PagedMemoryStatusText(ctx context.Context) (string, error)
	PagedMemoryMapText(ctx context.Context) (string, error)
	PagedMemorySearchText(ctx context.Context, query string, includeStale bool) (string, error)
	PagedMemoryInspectText(ctx context.Context, id string) (string, error)
	PagedMemoryConsolidateText(ctx context.Context) (string, error)
	SyncPagedContext(ctx context.Context) error
}

func runMemoryCommand(c *Ctx, args []string) error {
	pm, ok := c.Agent.(pagedMemoryAgent)
	if !ok || pm == nil {
		fmt.Fprintln(c.Out, "Paged context memory is not available in this runtime.")
		return nil
	}
	ctx := context.Background()
	if len(args) == 0 {
		out, err := pm.PagedMemoryStatusText(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.Out, out)
		return nil
	}

	sub := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]
	switch sub {
	case "status":
		out, err := pm.PagedMemoryStatusText(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.Out, out)
		return nil
	case "on":
		mode := "hybrid"
		if len(rest) > 0 {
			mode = strings.ToLower(strings.TrimSpace(rest[0]))
		}
		if mode != "pull" && mode != "hybrid" && mode != "paged" && mode != "paged-pull" && mode != "paged-hybrid" {
			fmt.Fprintln(c.Out, "Usage: /memory on [pull|hybrid]")
			return nil
		}
		if err := pm.SetPagedMemoryMode(ctx, mode); err != nil {
			return err
		}
		if c.Session != nil && c.Session.MessageCount() > 0 {
			if err := c.Session.Save(); err != nil {
				fmt.Fprintf(c.Out, "warning: failed to persist session context engine: %v\n", err)
			}
		}
		out, err := pm.PagedMemoryStatusText(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.Out, out)
		return nil
	case "off":
		if err := pm.SetPagedMemoryMode(ctx, "off"); err != nil {
			return err
		}
		if c.Session != nil && c.Session.MessageCount() > 0 {
			if err := c.Session.Save(); err != nil {
				fmt.Fprintf(c.Out, "warning: failed to persist session context engine: %v\n", err)
			}
		}
		fmt.Fprintln(c.Out, "Paged context memory disabled for this session (classic mode; DB preserved on disk).")
		return nil
	case "map":
		out, err := pm.PagedMemoryMapText(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.Out, out)
		return nil
	case "search":
		includeStale := false
		var terms []string
		for _, tok := range rest {
			if tok == "--all" {
				includeStale = true
				continue
			}
			terms = append(terms, tok)
		}
		query := strings.TrimSpace(strings.Join(terms, " "))
		if query == "" {
			fmt.Fprintln(c.Out, "Usage: /memory search [--all] <query>")
			return nil
		}
		out, err := pm.PagedMemorySearchText(ctx, query, includeStale)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.Out, out)
		return nil
	case "inspect":
		if len(rest) == 0 || strings.TrimSpace(rest[0]) == "" {
			fmt.Fprintln(c.Out, "Usage: /memory inspect <node-id>")
			return nil
		}
		out, err := pm.PagedMemoryInspectText(ctx, rest[0])
		if err != nil {
			return err
		}
		fmt.Fprintln(c.Out, out)
		return nil
	case "consolidate":
		out, err := pm.PagedMemoryConsolidateText(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.Out, out)
		return nil
	default:
		printMemoryUsage(c)
		return nil
	}
}

func printMemoryUsage(c *Ctx) {
	fmt.Fprintln(c.Out, "Usage:")
	fmt.Fprintln(c.Out, "  /memory status             Show paged context memory status and DB stats")
	fmt.Fprintln(c.Out, "  /memory on [pull|hybrid]   Enable experimental paged context for this session")
	fmt.Fprintln(c.Out, "  /memory off                Return this session to classic context mode")
	fmt.Fprintln(c.Out, "  /memory map                Show the compact episode/decision TOC")
	fmt.Fprintln(c.Out, "  /memory search [--all] <q> Search active (or all) memory nodes")
	fmt.Fprintln(c.Out, "  /memory inspect <id>       Inspect a node, its children, and graph edges")
	fmt.Fprintln(c.Out, "  /memory consolidate        Consolidate pending turns into episodes now")
}

// syncPagedContext aligns the agent's paged context runtime after a session
// switch (/new, /clear session, /resume).
func syncPagedContext(c *Ctx) {
	if c == nil || c.Agent == nil {
		return
	}
	pm, ok := c.Agent.(pagedMemoryAgent)
	if !ok || pm == nil {
		return
	}
	if err := pm.SyncPagedContext(context.Background()); err != nil {
		fmt.Fprintf(c.Out, "warning: failed to sync paged context memory: %v\n", err)
	}
}
