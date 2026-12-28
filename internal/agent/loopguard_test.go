package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

const repeatedNoopCall = `<invoke name="Bash">{"command":"true"}</invoke>`

// stuckClient repeats one identical no-op call until the transcript carries the
// recovery reminder, then answers. It proves the agent recovers inside the turn
// instead of ending the run the first time the guard trips.
type stuckClient struct {
	coverageClient
}

func (c *stuckClient) Chat(_ context.Context, req llm.ChatRequest) (<-chan llm.Chunk, error) {
	c.chatCalls.Add(1)
	content := repeatedNoopCall
	for _, m := range req.Messages {
		if strings.Contains(m.Content, "Stop repeating") {
			content = "done: changed approach"
			break
		}
	}
	ch := make(chan llm.Chunk, 1)
	ch <- llm.Chunk{Delta: content, Done: true}
	close(ch)
	return ch, nil
}

// The guard exists to break a loop, not to end the turn: a model that repeats a
// call is told what it repeated and gets to try something else, so the user
// keeps getting an answer instead of landing back at the prompt.
func TestRunRecoversFromRepeatedToolCall(t *testing.T) {
	ag := newCoverageAgent(t, &stuckClient{}, tui.DecisionAllowOnce, true)

	if err := ag.Run(context.Background(), "loop please"); err != nil {
		t.Fatalf("Run returned %v, want the turn to recover and finish", err)
	}
	if !diagnosticsTranscriptHas(ag, "Stop repeating") {
		t.Error("the model was not told what it kept repeating")
	}
	if !diagnosticsTranscriptHas(ag, "done: changed approach") {
		t.Errorf("the recovered answer is missing from the transcript: %v", transcriptOf(ag))
	}
}

// When the reminders do not help, the stop must still be actionable: the caller
// reports it and the user can resume the same session.
func TestRunGivesUpWithResumeHintAfterRepeatedRetries(t *testing.T) {
	c := &coverageClient{reply: repeatedNoopCall}
	ag := newCoverageAgent(t, c, tui.DecisionAllowOnce, true)

	err := ag.Run(context.Background(), "loop please")
	if !IsNoProgressErr(err) {
		t.Fatalf("expected no-progress error, got %v", err)
	}
	if !strings.Contains(err.Error(), "press Enter to continue") {
		t.Errorf("the stop does not say how to resume: %v", err)
	}
	// One budget per retry plus the initial run: the guard cannot spin forever.
	if limit := (maxNoProgressRetries + 1) * noProgressLimit; int(c.chatCalls.Load()) > limit+2 {
		t.Fatalf("recovery kept retrying past its budget: %d chat calls", c.chatCalls.Load())
	}
}

// A streak belongs to the turn that spent it. Left in place, one stuck request
// made every later prompt die on its first identical call.
func TestRunResetsTheNoProgressStreakEachTurn(t *testing.T) {
	c := &coverageClient{reply: "answer"}
	ag := newCoverageAgent(t, c, tui.DecisionAllowOnce, true)
	ag.guards.noProgress.call = "call from the previous turn"
	ag.guards.noProgress.output = "output from the previous turn"
	ag.guards.noProgress.streak = noProgressLimit
	ag.guards.inspection.streak = inspectionLimit

	if err := ag.Run(context.Background(), "hi"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ag.guards.noProgress.streak != 0 {
		t.Fatalf("the new turn inherited a streak of %d", ag.guards.noProgress.streak)
	}
	if ag.guards.inspection.streak != 0 {
		t.Fatalf("the new turn inherited an inspection streak of %d", ag.guards.inspection.streak)
	}
}

func TestNoProgressGuardResetsOnChangedOutput(t *testing.T) {
	g := new(noProgressGuard)
	call := "Read\x00{}"
	for i := 0; i < noProgressLimit-1; i++ {
		if _, loop := g.observe(call, "same"); loop {
			t.Fatalf("tripped early at %d", i)
		}
	}
	if _, loop := g.observe(call, "changed"); loop {
		t.Fatal("a changed output must reset the streak")
	}
}

// inspectionLoopClient varies both the command and its output. The original
// identical-call guard cannot see this stall; only the inspection streak can.
type inspectionLoopClient struct {
	coverageClient
}

func (c *inspectionLoopClient) Chat(_ context.Context, req llm.ChatRequest) (<-chan llm.Chunk, error) {
	call := c.chatCalls.Add(1)
	content := fmt.Sprintf(`<invoke name="Bash">{"command":"printf 'check %d'"}</invoke>`, call)
	for _, m := range req.Messages {
		if strings.Contains(m.Content, "Stop inspecting") {
			content = "done: acted on the known evidence"
			break
		}
	}
	ch := make(chan llm.Chunk, 1)
	ch <- llm.Chunk{Delta: content, Done: true}
	close(ch)
	return ch, nil
}

func TestRunRecoversFromDifferentReadOnlyInspections(t *testing.T) {
	client := &inspectionLoopClient{}
	ag := newCoverageAgent(t, client, tui.DecisionAllowOnce, true)

	if err := ag.Run(context.Background(), "produce the artifact"); err != nil {
		t.Fatalf("Run returned %v, want the turn to recover after the soft nudge", err)
	}
	if got, want := client.chatCalls.Load(), int32(inspectionNudgeAt+1); got != want {
		t.Fatalf("chat calls = %d, want %d (soft nudge at %d plus recovery)", got, want, inspectionNudgeAt)
	}
	if !diagnosticsTranscriptHas(ag, "Stop inspecting") {
		t.Error("the model was not told to stop re-confirming known state")
	}
	if !diagnosticsTranscriptHas(ag, "Verify changes after making them") {
		t.Error("the recovery did not place verification after the state change")
	}
	if !diagnosticsTranscriptHas(ag, "done: acted on the known evidence") {
		t.Error("the recovered answer is missing from the transcript")
	}
}

type stubbornInspectClient struct {
	coverageClient
}

func (c *stubbornInspectClient) Chat(_ context.Context, _ llm.ChatRequest) (<-chan llm.Chunk, error) {
	call := c.chatCalls.Add(1)
	ch := make(chan llm.Chunk, 1)
	ch <- llm.Chunk{
		Delta: fmt.Sprintf(`<invoke name="Bash">{"command":"printf 'check %d'"}</invoke>`, call),
		Done:  true,
	}
	close(ch)
	return ch, nil
}

func TestRunStopsWhenModelIgnoresInspectionNudge(t *testing.T) {
	client := &stubbornInspectClient{}
	ag := newCoverageAgent(t, client, tui.DecisionAllowOnce, true)

	err := ag.Run(context.Background(), "produce the artifact")
	if !IsInspectionLoopErr(err) {
		t.Fatalf("expected ErrInspectionLoop when model ignores nudge, got %v", err)
	}
	if got := client.chatCalls.Load(); got != inspectionLimit {
		t.Fatalf("chat calls = %d, want exactly %d (no infinite recovery resets)", got, inspectionLimit)
	}
}

func TestInspectionGuardResetsOnlyOnSuccessfulConcreteAction(t *testing.T) {
	g := new(inspectionGuard)
	nudged := false
	for i := 0; i < inspectionLimit-1; i++ {
		step := g.observe(true, false, true, false)
		if step.Stop {
			t.Fatalf("inspection guard stopped early at %d", step.Streak)
		}
		if step.Nudge == inspectionRepeatNudge {
			if step.Streak != inspectionNudgeAt {
				t.Fatalf("nudge fired at %d, want %d", step.Streak, inspectionNudgeAt)
			}
			nudged = true
		}
	}
	if !nudged {
		t.Fatal("expected inspection nudge before hitting hard limit")
	}
	if step := g.observe(false, true, false, false); step.Stop || step.Streak != inspectionLimit-1 {
		t.Fatalf("a failed action changed the streak to %d (stop=%t)", step.Streak, step.Stop)
	}
	// Bookkeeping (TodoWrite, SessionNotes) must be neutral: it neither
	// advances the streak nor resets it, otherwise a read-note-read loop never
	// reaches the limit.
	if step := g.observe(false, false, true, false); step.Stop || step.Streak != inspectionLimit-1 {
		t.Fatalf("a bookkeeping call changed the streak to %d (stop=%t)", step.Streak, step.Stop)
	}
	if step := g.observe(false, true, true, false); step.Stop || step.Streak != 0 {
		t.Fatalf("a successful concrete action left streak %d (stop=%t)", step.Streak, step.Stop)
	}
}

func TestInspectionGuardIgnoresInterleavedBookkeeping(t *testing.T) {
	g := new(inspectionGuard)
	// Read, read, SessionNotes, TodoWrite, read... must still stop at
	// inspectionLimit even though neutral calls sit between them.
	reads := 0
	for i := 0; i < 40 && reads < inspectionLimit; i++ {
		switch i % 4 {
		case 2:
			// SessionNotes upsert: neutral.
			if step := g.observe(false, false, true, false); step.Stop {
				t.Fatal("neutral bookkeeping must never stop the guard")
			}
		case 3:
			// TodoWrite: neutral.
			if step := g.observe(false, false, true, false); step.Stop {
				t.Fatal("neutral bookkeeping must never stop the guard")
			}
		default:
			reads++
			if step := g.observe(true, false, true, false); step.Stop {
				if reads != inspectionLimit {
					t.Fatalf("stopped at %d reads, want %d", reads, inspectionLimit)
				}
			}
		}
	}
	if reads != inspectionLimit {
		t.Fatalf("neutral calls prevented the streak from reaching %d (got %d reads)", inspectionLimit, reads)
	}
}

func TestLocalInspectionClassification(t *testing.T) {
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionAllowOnce, true)
	bash := ag.reg.Get("Bash")
	for _, command := range []string{"cat captions.txt", "wc -l captions.txt", "printf 'check 1'"} {
		if !ag.isLocalInspection(bash, map[string]any{"command": command}) {
			t.Errorf("%q should count as local inspection", command)
		}
	}
	for _, command := range []string{"go test ./...", "printf x > captions.txt"} {
		if ag.isLocalInspection(bash, map[string]any{"command": command}) {
			t.Errorf("%q should count as a concrete action, not inspection", command)
		}
	}
	if !ag.isLocalInspection(ag.reg.Get("Read"), map[string]any{"file_path": "captions.txt"}) {
		t.Fatal("Read should count as local inspection in execution mode")
	}
	// Every read counts now: external research and visual reads cannot be
	// used to launder an inspection-only run by alternating sources.
	for _, name := range []string{"WebFetch", "WebSearch", "DescribeImage", "BackgroundStatus"} {
		tool := ag.reg.Get(name)
		if tool == nil {
			continue
		}
		inspection, concrete := ag.classifyForProgress(tool, map[string]any{})
		if !inspection || concrete {
			t.Errorf("%s should count as inspection (got inspection=%t concrete=%t)", name, inspection, concrete)
		}
	}
	// Bookkeeping must stay neutral: TodoWrite and SessionNotes neither
	// advance nor reset the streak.
	for _, name := range []string{"TodoWrite", "SessionNotes"} {
		tool := ag.reg.Get(name)
		if tool == nil {
			continue
		}
		inspection, concrete := ag.classifyForProgress(tool, map[string]any{})
		if inspection || concrete {
			t.Errorf("%s should be neutral (got inspection=%t concrete=%t)", name, inspection, concrete)
		}
	}
	if inspection, concrete := ag.classifyForProgress(ag.reg.Get("Write"), map[string]any{"file_path": "a.txt"}); !concrete || inspection {
		t.Fatalf("Write should be concrete (got inspection=%t concrete=%t)", inspection, concrete)
	}
	if sub := ag.reg.Get("SubAgent"); sub != nil {
		if inspection, concrete := ag.classifyForProgress(sub, map[string]any{"prompt": "find foo"}); !inspection || concrete {
			t.Fatalf("read-only SubAgent must count as inspection (got inspection=%t concrete=%t)", inspection, concrete)
		}
		if inspection, concrete := ag.classifyForProgress(sub, map[string]any{"prompt": "fix foo", "allow_writes": true}); inspection || !concrete {
			t.Fatalf("write-enabled SubAgent must count as concrete (got inspection=%t concrete=%t)", inspection, concrete)
		}
	}
	ag.EnterPlanMode()
	if ag.isLocalInspection(ag.reg.Get("Read"), map[string]any{"file_path": "captions.txt"}) {
		t.Fatal("plan mode must not treat its intended reading as an execution stall")
	}
	ag.ExitPlanMode()
	ag.EnterReviewMode()
	if ag.isLocalInspection(ag.reg.Get("Read"), map[string]any{"file_path": "captions.txt"}) {
		t.Fatal("review mode must not treat its intended reading as an execution stall")
	}
}

// A read of something not inspected yet in this turn is evidence: a scan of a
// large file must not be nudged at read 8 (the report showed exactly that false
// positive), and volume alone is never a nudge either (the second report showed
// 37 distinct inspections with no loop). Re-reading the same fingerprint still
// counts.
func TestInspectionGuardTreatsNewEvidenceAsProgress(t *testing.T) {
	t.Parallel()
	g := new(inspectionGuard)

	for i := 0; i < 60; i++ {
		if step := g.observe(true, false, true, true); step.Stop || step.Nudge != inspectionNoNudge {
			t.Fatalf("novel evidence tripped the guard at call %d: %+v", i, step)
		}
	}
	// The same evidence, repeated, is churn and must still stop.
	var stop bool
	for i := 0; i < inspectionLimit && !stop; i++ {
		stop = g.observe(true, false, true, false).Stop
	}
	if !stop {
		t.Fatalf("repeated inspections must still stop at %d", inspectionLimit)
	}
}

// Bash read-only commands never count as new evidence: varying the command text
// is the classic inspection-only stall the guard exists for.
func TestInspectionEvidenceSkipsBash(t *testing.T) {
	t.Parallel()
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionDeny, false)
	if ag.markInspectionEvidence("Read\x00{\"file_path\":\"a.js\"}") != true {
		t.Fatal("first read must be new evidence")
	}
	if ag.markInspectionEvidence("Read\x00{\"file_path\":\"a.js\"}") != false {
		t.Fatal("the same read must not be new evidence")
	}
}

// Distinct chunks of one large file are work, however many there are; covering
// the same lines again is churn. This is the distinction the old per-target
// cap could not make.
func TestInspectionCoverageTellsChunksFromRereads(t *testing.T) {
	t.Parallel()
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionDeny, true)

	dir := t.TempDir()
	path := filepath.Join(dir, "big.go")
	body := strings.Repeat("line of a large file\n", 400)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	readTool := tools.NewReadTool()

	for offset := 0; offset < 20; offset++ {
		result, _, err := ag.executeTool(context.Background(), readTool, "Read", map[string]any{
			"file_path": path,
			"offset":    offset * 20,
			"limit":     20,
		}, toolExecutionMode{})
		if err != nil {
			t.Fatalf("read %d: %v", offset, err)
		}
		if result.IsError {
			t.Fatalf("read %d: %s", offset, result.Output)
		}
	}
	if got := ag.guards.inspection.streak; got != 0 {
		t.Fatalf("a chunked scan of distinct ranges tripped the guard: streak=%d", got)
	}

	// Re-reading a range that is already covered is a repeat, and enough of
	// them still stop the turn. The offset shifts so every call is a distinct
	// signature (the no-progress guard already handles byte-identical calls).
	var looped bool
	for i := 0; i < inspectionLimit+2 && !looped; i++ {
		_, _, err := ag.executeTool(context.Background(), readTool, "Read", map[string]any{
			"file_path": path,
			"offset":    5 + i,
			"limit":     20,
		}, toolExecutionMode{})
		looped = IsInspectionLoopErr(err)
	}
	if !looped {
		t.Fatalf("re-reading one covered range must stop the turn, streak=%d", ag.guards.inspection.streak)
	}

	// A concrete action clears coverage: after an edit, reading the file again
	// is verification, not a repeat.
	writeTool := tools.NewWriteTool()
	if _, _, err := ag.executeTool(context.Background(), writeTool, "Write", map[string]any{
		"file_path": path,
		"contents":  body + "more\n",
	}, toolExecutionMode{}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if len(ag.guards.seen) != 0 || len(ag.guards.coverage) != 0 || len(ag.guards.resultMsg) != 0 {
		t.Fatalf("concrete action must clear inspection evidence, got seen=%d coverage=%d results=%d",
			len(ag.guards.seen), len(ag.guards.coverage), len(ag.guards.resultMsg))
	}
	if _, _, err := ag.executeTool(context.Background(), readTool, "Read", map[string]any{
		"file_path": path,
		"offset":    0,
		"limit":     20,
	}, toolExecutionMode{}); err != nil {
		t.Fatalf("read after write: %v", err)
	}
	if got := ag.guards.inspection.streak; got != 0 {
		t.Fatalf("reading the changed file must be evidence again, streak=%d", got)
	}
}

// Greps with different patterns in one directory are different evidence: keying
// a target on the directory made 17 productive searches share one read budget.
func TestInspectionGrepPatternsInOneDirectoryAreDistinct(t *testing.T) {
	t.Parallel()
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionDeny, true)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.js"), []byte("alpha beta gamma delta epsilon zeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	grepTool := tools.NewGrepTool()
	for _, pattern := range []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta", "missing-value"} {
		if _, _, err := ag.executeTool(context.Background(), grepTool, "Grep", map[string]any{
			"pattern": pattern,
			"path":    dir,
		}, toolExecutionMode{}); err != nil {
			t.Fatalf("grep %q: %v", pattern, err)
		}
	}
	if got := ag.guards.inspection.streak; got != 0 {
		t.Fatalf("distinct patterns in one directory tripped the guard: streak=%d", got)
	}
	// The same pattern in the same directory is a repeat.
	if _, _, err := ag.executeTool(context.Background(), grepTool, "Grep", map[string]any{
		"pattern": "alpha",
		"path":    dir,
	}, toolExecutionMode{}); err != nil {
		t.Fatalf("repeated grep: %v", err)
	}
	if got := ag.guards.inspection.streak; got != 1 {
		t.Fatalf("the same pattern must count as a repeat, streak=%d", got)
	}
}

// The turn that exposed the false positive: 12 chunked reads of one large file,
// 17 greps with different patterns over two directories, and two read-only shell
// commands, all distinct. It is exploration, so the guard must stay quiet.
func TestInspectionGuardStaysQuietOnTheReportedExplorationTurn(t *testing.T) {
	t.Parallel()
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionDeny, true)
	dir := t.TempDir()
	path := filepath.Join(dir, "app.js")
	body := strings.Repeat("function handler(event) { return event.value; }\n", 1500)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	readTool := tools.NewReadTool()
	for i := 0; i < 12; i++ {
		start := 1 + i*125
		if _, _, err := ag.executeTool(context.Background(), readTool, "Read", map[string]any{
			"file_path":  path,
			"start_line": start,
			"end_line":   start + 124,
		}, toolExecutionMode{}); err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
	}
	grepTool := tools.NewGrepTool()
	for i := 0; i < 17; i++ {
		if _, _, err := ag.executeTool(context.Background(), grepTool, "Grep", map[string]any{
			"pattern": "symbol-" + strconv.Itoa(i),
			"path":    dir,
		}, toolExecutionMode{}); err != nil {
			t.Fatalf("grep %d: %v", i, err)
		}
	}
	bash := ag.reg.Get("Bash")
	for _, command := range []string{"printf 'check 1'", "printf 'check 2'"} {
		if _, _, err := ag.executeTool(context.Background(), bash, "Bash", map[string]any{
			"command": command,
		}, toolExecutionMode{}); err != nil {
			t.Fatalf("bash %q: %v", command, err)
		}
	}

	if got := ag.guards.inspection.streak; got != 2 {
		t.Fatalf("streak = %d, want 2 (the two read-only commands are the only counted calls)", got)
	}
	if ag.guards.inspection.nudged {
		t.Fatal("the guard nudged a productive exploration turn")
	}
	if got := ag.guards.inspection.distinct; got != 29 {
		t.Fatalf("distinct inspections = %d, want 29 (12 reads + 17 greps)", got)
	}
	for _, m := range ag.sess.Messages() {
		if strings.Contains(m.Content, "Stop inspecting") {
			t.Fatalf("the guard nudged a productive exploration turn: %q", m.Content)
		}
	}
}

// A read cut by the output limit must not mark the rest of the range covered:
// the resume point the tool prints is where coverage ends.
func TestReadCoverageEndsAtTheTruncationPoint(t *testing.T) {
	t.Parallel()
	cases := []struct {
		output string
		want   int
		ok     bool
	}{
		{"body\n[read truncated at line 21; call Read again with start_line=21 to continue]", 20, true},
		{"[read truncated at line 41; call Read again with start_line=41 to continue]", 40, true},
		{"plain output without a marker", 0, false},
		{"[read truncated at line 1; call Read again with start_line=1 to continue]", 0, false},
	}
	for _, tc := range cases {
		got, ok := truncatedAtLine(tc.output)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("truncatedAtLine(%q) = (%d,%t), want (%d,%t)", tc.output, got, ok, tc.want, tc.ok)
		}
	}
}

// Totals must come from turn-wide counters, not from the 32-entry trail: the
// report that exposed the cap said "32 inspections" for a 37-inspection turn.
func TestInspectionTotalsOutliveTheTrailWindow(t *testing.T) {
	t.Parallel()
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionDeny, true)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.js"), []byte("alpha beta gamma\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	grepTool := tools.NewGrepTool()
	for i := 0; i < 40; i++ {
		if _, _, err := ag.executeTool(context.Background(), grepTool, "Grep", map[string]any{
			"pattern": "symbol-" + strconv.Itoa(i),
			"path":    dir,
		}, toolExecutionMode{}); err != nil {
			t.Fatalf("grep %d: %v", i, err)
		}
	}
	if got := len(ag.guards.records); got != inspectionTrailMax {
		t.Fatalf("trail window = %d, want %d", got, inspectionTrailMax)
	}
	sum := ag.inspectionSummarySnapshot()
	if sum.Inspections != 40 || sum.Novel != 40 {
		t.Fatalf("totals = %+v, want 40 inspections / 40 novel", sum)
	}
	if ag.guards.inspection.nudged {
		t.Fatal("volume alone must never nudge")
	}
}

// A result the wire elided is not "already in context": re-fetching it is
// recovery, and the guard must not score it as a loop.
func TestInspectionRefetchAfterWireElisionIsNovel(t *testing.T) {
	t.Parallel()
	ag := newCoverageAgent(t, &coverageClient{}, tui.DecisionDeny, true)
	dir := t.TempDir()
	path := filepath.Join(dir, "app.js")
	if err := os.WriteFile(path, []byte(strings.Repeat("const x = 1;\n", 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	readTool := tools.NewReadTool()
	read := func() {
		if _, _, err := ag.executeTool(context.Background(), readTool, "Read", map[string]any{
			"file_path":  path,
			"start_line": 1,
			"end_line":   20,
		}, toolExecutionMode{}); err != nil {
			t.Fatalf("read: %v", err)
		}
	}
	read()
	if got := ag.guards.inspection.streak; got != 0 {
		t.Fatalf("first read must be evidence, streak=%d", got)
	}
	// Simulate the wire masking every result so far, as compaction does.
	ag.wire.state = wireState{set: true, gen: ag.sess.Generation(), maskBefore: ag.sess.MessageCount()}
	read()
	if got := ag.guards.inspection.streak; got != 0 {
		t.Fatalf("re-fetching an elided result must count as evidence, streak=%d", got)
	}
	last := ag.guards.records[len(ag.guards.records)-1]
	if last.Verdict != inspectionVerdictRefetch {
		t.Fatalf("last verdict = %q, want %q", last.Verdict, inspectionVerdictRefetch)
	}
}
