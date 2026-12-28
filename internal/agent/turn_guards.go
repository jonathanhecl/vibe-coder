package agent

import (
	"sync/atomic"
	"time"
)

// turnGuards owns per-turn anti-loop guards and inspection accounting state so
// Agent does not carry a flat list of unrelated loop/telemetry fields.
type turnGuards struct {
	noProgress       noProgressGuard
	inspection       inspectionGuard
	replyRepeat      replyRepeatGuard
	seen             map[string]struct{}
	coverage         map[string][]coveredRange
	resultMsg        map[string]int
	records          []inspectionRecord
	totals           inspectionTotals
	toolCalls        atomic.Int32
	concreteCalls    atomic.Int32
	lastConcreteCall int
	startMessage     int
	started          time.Time
}

func (g *turnGuards) resetTurn(startMsg int, now time.Time) {
	g.toolCalls.Store(0)
	g.concreteCalls.Store(0)
	g.lastConcreteCall = 0
	g.startMessage = startMsg
	g.started = now
	g.noProgress.reset()
	g.inspection.reset()
	g.resetEvidence()
	g.replyRepeat.reset()
}

func (g *turnGuards) clearEvidence() {
	g.seen = nil
	g.coverage = nil
	g.resultMsg = nil
}

func (g *turnGuards) resetEvidence() {
	g.clearEvidence()
	g.records = nil
	g.totals = inspectionTotals{}
}

func (g *turnGuards) markEvidence(sig string) bool {
	if g.seen == nil {
		g.seen = make(map[string]struct{})
	}
	if _, ok := g.seen[sig]; ok {
		return false
	}
	g.seen[sig] = struct{}{}
	return true
}

func (g *turnGuards) noteToolExecuted() {
	g.toolCalls.Add(1)
}

func (g *turnGuards) noteConcreteAction() {
	g.concreteCalls.Add(1)
	g.lastConcreteCall = int(g.toolCalls.Load())
}

func (g *turnGuards) toolCallsCount() int {
	return int(g.toolCalls.Load())
}

func (g *turnGuards) countInspection(verdict string) {
	switch verdict {
	case inspectionVerdictNovel:
		g.totals.Novel++
	case inspectionVerdictRefetch:
		g.totals.Refetch++
	case inspectionVerdictCommand:
		g.totals.Commands++
	default:
		g.totals.Repeat++
	}
}

func (g *turnGuards) summarySnapshot() inspectionSummary {
	var s inspectionSummary
	s.Novel = g.totals.Novel
	s.Repeat = g.totals.Repeat
	s.Refetch = g.totals.Refetch
	s.Commands = g.totals.Commands
	s.Inspections = s.Novel + s.Repeat + s.Refetch + s.Commands
	s.Streak, s.Distinct = g.inspection.snapshot()
	return s
}
