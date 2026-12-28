package slash

import (
	"fmt"
	"strings"
)

// midTurnCommands are the slash commands safe to run while a turn is in
// progress: they read state or change settings for the next model call. Session
// and turn control is excluded because it would fight the running turn; those
// wait for the user to stop the turn (Ctrl+C) or for it to finish.
var midTurnCommands = map[string]bool{
	"/soul":         true,
	"/save":         true,
	"/session":      true,
	"/autocontinue": true,
	"/think":        true,
	"/sidecar":      true,
	"/decision":     true,
	"/hide-think":   true,
	"/show-think":   true,
	"/settimeout":   true,
	"/status":       true,
	"/info":         true,
	"/stats":        true,
	"/tokens":       true,
	"/help":         true,
	"/models":       true,
	"/providers":    true,
	"/tasks":        true,
	"/mcp":          true,
	"/yes":          true,
	"/no":           true,
	"/offline":      true,
	"/webguard":     true,
	"/sandbox":      true,
}

// DispatchMidTurn runs a slash command typed while the agent was working. The
// agent loop calls it at a safe point, between model calls. Commands that would
// change the session or start another turn are refused with a clear message
// instead of being sent to the model.
func DispatchMidTurn(c *Ctx, line string) (bool, error) {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) == 0 {
		return true, nil
	}
	cmd := strings.ToLower(fields[0])
	if !midTurnCommands[cmd] {
		fmt.Fprintf(c.Out, "%s is not available while the agent is working; press Ctrl+C to stop the turn, then run it.\n", cmd)
		return true, nil
	}
	handled, _, err := Dispatch(c, line)
	return handled, err
}
