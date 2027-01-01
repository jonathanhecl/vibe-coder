package slash

import (
	"fmt"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

type helpGroup struct {
	title string
	items [][2]string
}

func helpGroups() []helpGroup {
	return []helpGroup{
		{"Session", [][2]string{
			{"/save [--global]", "save settings globally + session (in isolated mode, /save is session-only; use /save --global for global settings)"},
			{"/soul", "show the current persona prompt"},
			{"/soul <texto>", "set a system-level persona (max 1024 chars)"},
			{"/soul clear", "remove the persona"},
			{"/promote", "keep a temporal session (promote to permanent)"},
			{"/new", "save the current session and start a brand new one"},
			{"/clear", "show clear options (session, sessions, context)"},
			{"/clear session", "discard the current session without saving and start fresh"},
			{"/clear sessions", "delete ALL saved sessions (asks Y/n)"},
			{"/clear context", "unpin all persistent context files"},
			{"/sessions", "list saved sessions (* = current project)"},
			{"/session", "show a read-only analysis of this session (messages, tokens, speed, tools)"},
			{"/sessions delete <id>", "delete a specific session"},
			{"/sessions delete --all", "delete every saved session"},
			{"/resume", "resume the last session for this project path"},
			{"/resume <id>", "resume a specific session (unique id prefix)"},
			{"/resume last", "resume the most recently modified session"},
			{"/redo", "re-print the last assistant response (handy to recover context)"},
			{"/compact", "force a sidecar-summarized compaction"},
			{"/tokens", "show token usage vs the context window"},
			{"/status, /info", "show the current configuration (banner-style)"},
			{"/stats", "show session metrics (requests, tokens, timings)"},
			{"/context <file>", "pin a .md/.txt guide as persistent session instruction"},
			{"/context list", "show pinned context files"},
			{"/memory [status|on|off|map|search|inspect|consolidate]", "manage experimental per-session paged context memory"},
			{"/skills", "list discovered skills (name, source, description)"},
			{"/skills set", "choose extra skill folders (SKILLS_DIRS) interactively"},
			{"/tasks, /bg", "list background tasks (/tasks kill <id> to stop)"},
		}},
		{"Model", [][2]string{
			{"/models", "list every configured provider's models, numbered and tagged"},
			{"/models [PROVIDER]", "list one provider's models, numbered and tagged"},
			{"/think", "show the thinking level and model capability"},
			{"/think off|low|medium|high|max|on", "set thinking effort for this session"},
			{"/sidecar on|off", "toggle the sidecar for this session"},
			{"/sidecar status", "show current sidecar state"},
			{"/sidecar perm-on|perm-off", "persist sidecar state to vibe-coder.env"},
			{"/autocontinue on|off", "keep sending continue after a turn stops with pending work (session only)"},
			{"/cancel <n>", "cancel the n-th queued prompt (no-op when nothing is queued)"},
			{"/cancel all", "cancel every queued prompt"},
			{"/top <n>", "move the n-th queued prompt to the top"},
			{"/push <n>", "run the n-th queued prompt at the next step, before the turn ends"},
			{"/edit <n>", "pull the n-th queued prompt into the input for editing"},
			{"/autocontinue", "show the auto-continue state"},
			{"/settimeout", "show how long a permission prompt waits before denying"},
			{"/settimeout 3m|90s|45|off", "set the permission timeout (bare number = seconds, off waits forever)"},
			{"/decision status", "show the decision backend and assisted mode"},
			{"/decision test", "test the decision model on a sample decision"},
			{"/decision assisted on|off", "toggle assisted execution mode"},
			{"/hide-think", "hide model thinking blocks in CLI output"},
			{"/show-think", "show model thinking blocks in CLI output (default)"},
		}},
		{"Providers & roles", [][2]string{
			{"/providers", "list providers, the model bound to each role, and unassigned fallbacks"},
			{"/provider add <NAME> [endpoint]", "register a new provider"},
			{"/provider <NAME> endpoint <url>", "set a provider endpoint (creates it when new)"},
			{"/provider <NAME> key <api-key>", "store a provider API key"},
			{"/provider <NAME> kind <ollama|openai>", "override the protocol detected from the endpoint"},
			{"/provider <NAME> test", "check a provider endpoint and count its models"},
			{"/provider <NAME> remove", "delete a provider no role is using"},
			{"/setmodel [PROVIDER] <role> <number|name>", "assign a model to main|sidecar|decision|embedding|vision"},
			{"/setmodel [PROVIDER] <role> off", "unbind a role"},
		}},
		{"Mode", [][2]string{
			{"/ui [tui|cli]", "show or switch UI mode in-place and save to settings"},
			{"/yes", "auto-approve subsequent permission prompts"},
			{"/allow_all true|false", "toggle auto-approve (same as /yes and /no)"},
			{"/no", "require manual approval (default)"},
			{"/offline [on|off]", "toggle offline mode (blocks network tools & external commands)"},
			{"/webguard [on|off]", "toggle experimental web-content prompt-injection guard (default on)"},
			{"/sandbox", "start a NEW EMPTY virtual sandbox session (asks first; copies folder files one-way; no host disk access; cannot exit except closing vibe)"},
			{"/sandbox [auto|on|off|status]", "control OS-level shell sandbox mode before starting a virtual session (Seatbelt/bwrap)"},
			{"/plan", "enter plan mode (yellow prompt, writes restricted to .vibe-coder/plans)"},
			{"/plan <goal>", "enter plan mode and immediately start planning that goal"},
			{"/code", "exit plan mode and return to coding mode"},
			{"/approve", "exit plan mode and resume act mode in the same chat"},
			{"/goal <objective>", "start autonomous goal mode (unattended, continues until done)"},
			{"/swarm <objective>", "run a local-first worker swarm (speed for read/verify, worktrees for authors)"},
			{"/swarm status|inspect <id>", "inspect the latest swarm overview or one worker's output"},
			{"/mission", "show active autonomous goal status (alias for /goal status/control)"},
			{"/mission start <goal>", "start autonomous goal mode (alias for /goal)"},
			{"/mission done [summary]", "mark the active goal complete (e.g. you did the work yourself)"},
			{"/mission cancel [reason]", "stop the active goal without completing it"},
			{"/review <prompt>", "ask the model in read-only mode (no edits, no commands)"},
		}},
		{"Git", [][2]string{
			{"/commit", "stage + commit current changes (LLM-suggested message)"},
		}},
		{"Clipboard", [][2]string{
			{"/paste <prompt>", "send clipboard content (text, image, or file) to the agent"},
			{"/image <prompt>", "alias for /paste (same behavior); Ctrl+G (or Ctrl+V) attaches an image to the prompt"},
		}},
		{"Misc", [][2]string{
			{"/mcp [tools]", "show MCP server status (add 'tools' for the wrapped tool names)"},
			{"/help, /commands", "show this help"},
			{"/exit, /quit, /q, bye", "save and exit (Ctrl+D also exits)"},
			{"ESC ESC (double-tap)", "stop the running agent and return to prompt"},
		}},
	}
}

// CommandCatalog returns primary slash command names and descriptions for
// interactive autocomplete.
func CommandCatalog() [][2]string {
	seen := map[string]bool{}
	var out [][2]string
	for _, g := range helpGroups() {
		for _, it := range g.items {
			head := strings.Split(it[0], ",")[0]
			fields := strings.Fields(head)
			if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
				continue
			}
			cmd := fields[0]
			if seen[cmd] {
				continue
			}
			seen[cmd] = true
			out = append(out, [2]string{cmd, it[1]})
		}
	}
	return out
}

func printHelp(c *Ctx) {
	st := tui.NewStyle(c.Out)
	fmt.Fprintln(c.Out, st.BoldCyan("vibe-coder commands"))
	groups := helpGroups()
	maxCmd := 0
	for _, g := range groups {
		for _, it := range g.items {
			if l := len(it[0]); l > maxCmd {
				maxCmd = l
			}
		}
	}
	for i, g := range groups {
		if i > 0 {
			fmt.Fprintln(c.Out)
		}
		fmt.Fprintln(c.Out, st.BoldYellow(g.title))
		for _, it := range g.items {
			pad := strings.Repeat(" ", maxCmd-len(it[0]))
			fmt.Fprintf(c.Out, "  %s%s  %s\n",
				st.Green(it[0]),
				pad,
				st.Dim(it[1]),
			)
		}
	}
}
