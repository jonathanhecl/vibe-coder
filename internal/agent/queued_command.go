package agent

// queuedCommandSource is implemented by a UI that holds slash commands typed
// while the turn ran. Kept local so alternate UIs and test fakes stay untouched.
type queuedCommandSource interface {
	TakeQueuedCommand() (string, bool)
}

// footerHider is implemented by a UI that can erase its live footer while a
// command writes to the transcript.
type footerHider interface {
	RunWithFooterHidden(func())
}

// SetCommandRunner installs the function that executes slash commands typed
// while a turn is running. The composition root wires it to the slash
// dispatcher.
func (a *Agent) SetCommandRunner(fn func(string) error) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.commandRunner = fn
	a.mu.Unlock()
}

// DrainQueuedCommands runs any slash command typed during the turn that is
// still waiting when the loop ends, so none is stranded until the next prompt.
func (a *Agent) DrainQueuedCommands() {
	a.runQueuedCommands()
}

// runQueuedCommands executes the slash commands typed while the turn was
// running. The loop calls it at the top of every iteration, so commands run
// between model calls instead of waiting for the turn to end, and never reach
// the model as a prompt. The command surface decides which ones are safe.
func (a *Agent) runQueuedCommands() {
	if a == nil || a.ui == nil {
		return
	}
	a.mu.RLock()
	runner := a.commandRunner
	a.mu.RUnlock()
	if runner == nil {
		return
	}
	source, ok := a.ui.(queuedCommandSource)
	if !ok {
		return
	}
	run := func() {
		// Bounded so a flood of commands cannot starve the turn.
		for i := 0; i < 16; i++ {
			line, ok := source.TakeQueuedCommand()
			if !ok {
				return
			}
			if err := runner(line); err != nil {
				continue
			}
		}
	}
	if hider, ok := a.ui.(footerHider); ok {
		hider.RunWithFooterHidden(run)
		return
	}
	run()
}
