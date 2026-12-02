package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

// ErrNoProgress marks a run whose tool activity stopped producing concrete
// progress. While a mission is active the runtime has no turn limit, so without
// this an unproductive loop would spin forever (and burn tokens).
var ErrNoProgress = errors.New("no progress")

// ErrInspectionLoop marks the broader no-progress case where the model keeps
// using different read-only calls instead of acting on the evidence it has.
// It wraps ErrNoProgress so callers retain one stop/recovery path for both.
var ErrInspectionLoop = fmt.Errorf("%w: inspection-only loop", ErrNoProgress)

// IsNoProgressErr reports whether err is a repeated-work stop signal.
func IsNoProgressErr(err error) bool {
	return err != nil && errors.Is(err, ErrNoProgress)
}

// IsInspectionLoopErr reports whether err specifically stopped an
// inspection-only run rather than an identical call/output repeat.
func IsInspectionLoopErr(err error) bool {
	return err != nil && errors.Is(err, ErrInspectionLoop)
}

// ErrTurnCancelled marks a turn the user interrupted with Ctrl+C. It is a
// normal outcome, not a failure: the session, the checklist, and every tool
// result stay intact, so the caller reports it plainly instead of as an error
// and the user can resume with "continue".
var ErrTurnCancelled = errors.New("turn cancelled by user")

// IsTurnCancelledErr reports whether err is the user's own interrupt.
func IsTurnCancelledErr(err error) bool {
	return err != nil && errors.Is(err, ErrTurnCancelled)
}

// turnCancelledErr converts a cancelled context into the turn's stop signal so
// a Ctrl+C ends the run on the spot. Without it the loop kept spinning: the
// provider stream answers "[Cancelled by user]" instantly, that reply counts as
// visible text, and a pending checklist sends the loop straight back for
// another iteration - up to the step cap, while the user presses Ctrl+C again
// and nothing appears to happen.
func turnCancelledErr(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return ErrTurnCancelled
	}
	return fmt.Errorf("%w: %v", ErrTurnCancelled, err)
}

// noProgressLimit is how many consecutive identical (call, output) pairs are
// tolerated before the run stops. Kept comfortably above common legitimate
// repeats such as polling a job whose status output stays "running" for a few
// polls, so real work is not mistaken for a loop.
const noProgressLimit = 6

// maxNoProgressRetries is how many times one turn restates the task after the
// repeated-call stop fires before giving up.
const maxNoProgressRetries = 1

type noProgressGuard struct {
	mu     sync.Mutex
	call   string
	output string
	streak int
}

// observe records one tool outcome and reports whether the stream of identical
// outcomes has reached the limit. Any change (different call or output) resets
// the streak, so real progress clears it.
func (g *noProgressGuard) observe(callSig, outputSig string) (int, bool) {
	if callSig == "" {
		return 0, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if callSig == g.call && outputSig == g.output {
		g.streak++
	} else {
		g.call, g.output, g.streak = callSig, outputSig, 1
	}
	return g.streak, g.streak >= noProgressLimit
}

// reset clears the streak for a new turn. The tolerance belongs to the turn that
// spent it: a streak left over from an earlier request aborts the next one on
// its first — identical — call, which is how one stuck turn poisoned every
// prompt after it.
func (g *noProgressGuard) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.call, g.output, g.streak = "", "", 0
}

// inspectionNudgeAt injects one non-fatal reminder when the same evidence is
// being inspected again, before the hard inspectionLimit stops the turn.
const inspectionNudgeAt = 8

// inspectionLimit bounds consecutive *redundant* inspections - a range already
// covered, a pattern already run, a read-only command - without an intervening
// state-changing action. Distinct evidence never counts toward it: scanning a
// large file in chunks and grepping several patterns in one directory are work,
// not a loop. Counting chunks per target is what nudged a productive turn at
// read 8, so redundancy is now measured by coverage, not by volume.
const inspectionLimit = 14

// inspectionNovelNudgeAt is how many distinct inspections one turn may gather
// without acting before the guard warns that the evidence is piling up unused.
// It never stops the turn: a long exploration is slow, not a loop, and the
// iteration cap already bounds it. The threshold sits above a broad one-turn
// exploration (the report that exposed the old false positive ran 31 distinct
// inspections) and below MaxIterations.
const inspectionNovelNudgeAt = 32

// inspectionTrailMax bounds the per-turn inspection trail kept for the anomaly
// report.
const inspectionTrailMax = 32

// lineRange is one inclusive span of file lines.
type lineRange struct{ start, end int }

// coveredRange is a span a Read already returned this turn, tagged with the
// transcript index of that result: once the wire elides the result, its span no
// longer counts as "already seen" and re-reading it is recovery, not a loop.
type coveredRange struct {
	span lineRange
	msg  int
}

// inspectionRecord is one completed inspection as the guard scored it. It backs
// the anomaly report's inspection trail, so a nudge can be audited call by call
// instead of inferred from totals.
type inspectionRecord struct {
	Call     int
	Tool     string
	Target   string // raw path/pattern/query; the report replaces it with an id
	Kind     string // path | pattern | query | command | other
	Range    string
	Verdict  string // novel | repeat | refetch | command
	Streak   int
	Distinct int
	Note     string
}

const (
	inspectionVerdictNovel   = "novel"
	inspectionVerdictRepeat  = "repeat"
	inspectionVerdictRefetch = "refetch"
	inspectionVerdictCommand = "command"
)

// inspectionNudge tells the caller which reminder to inject.
type inspectionNudge int

const (
	inspectionNoNudge inspectionNudge = iota
	// inspectionRepeatNudge: the same evidence is being inspected again.
	inspectionRepeatNudge
	// inspectionDistinctNudge: many distinct inspections, still no action.
	inspectionDistinctNudge
)

// inspectionStep is the guard's verdict for one completed call.
type inspectionStep struct {
	Streak   int
	Distinct int
	Nudge    inspectionNudge
	Stop     bool
}

// inspectionTarget names what a read-only call inspects and what kind of thing
// that is. It is tool-specific on purpose: a Grep inspects a pattern (the path
// only scopes it), so seventeen patterns in one directory are seventeen
// targets, not one directory re-read. Read inspects a file; the rest fall back
// to the first location or query argument.
func inspectionTarget(toolName string, params map[string]any) (target, kind string) {
	if params == nil {
		return "", ""
	}
	switch toolName {
	case "Grep", "Glob":
		pattern := firstStringParam(params, "pattern")
		if pattern == "" {
			return "", ""
		}
		if base := firstStringParam(params, "path", "dir", "directory", "root", "file_path"); base != "" {
			return pattern + "\x00" + filepath.Clean(base), "pattern"
		}
		return pattern, "pattern"
	case "Read":
		if path := firstStringParam(params, "file_path", "path"); path != "" {
			return filepath.Clean(path), "path"
		}
		return "", ""
	}
	if path := firstStringParam(params, "file_path", "path", "notebook_path"); path != "" {
		return filepath.Clean(path), "path"
	}
	if query := firstStringParam(params, "query", "url"); query != "" {
		return query, "query"
	}
	return "", ""
}

func firstStringParam(params map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := params[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// readRequestedRange normalizes the three ways Read can ask for a span. end 0
// means "to the end of the file".
func readRequestedRange(params map[string]any) lineRange {
	start := readParamInt(params["start_line"], 0)
	if start <= 0 {
		offset := readParamInt(params["offset"], 0)
		if offset < 0 {
			offset = 0
		}
		start = offset + 1
	}
	end := readParamInt(params["end_line"], 0)
	if limit := readParamInt(params["limit"], 0); limit > 0 {
		if limitEnd := start + limit - 1; end <= 0 || limitEnd < end {
			end = limitEnd
		}
	}
	if start <= 0 {
		start = 1
	}
	if end > 0 && end < start {
		end = start
	}
	return lineRange{start: start, end: end}
}

func readRangeLabel(params map[string]any) string {
	r := readRequestedRange(params)
	if r.end <= 0 {
		return fmt.Sprintf("%d+", r.start)
	}
	return fmt.Sprintf("%d-%d", r.start, r.end)
}

// inspectionEvidenceKey fingerprints what a call inspects. Read keys carry the
// requested span (two different ranges are two different inspections); Grep and
// Glob key on the pattern plus its base path, ignoring flags that do not change
// the target.
func (a *Agent) inspectionEvidenceKey(toolName string, params map[string]any) string {
	target, kind := inspectionTarget(toolName, params)
	if target == "" || kind == "" {
		return toolCallSignature(toolName, params)
	}
	key := toolName + "\x00" + kind + "\x00" + target
	if kind == "path" {
		key += "\x00" + readRangeLabel(params)
	}
	return key
}

// noteInspection scores one completed read-only call: novel (new evidence),
// repeat (already covered or seen), or refetch (its earlier result was elided
// from the wire, so asking again is recovery rather than a loop).
func (a *Agent) noteInspection(toolName string, params map[string]any, output string, cacheHit, recorded bool) (novel bool, verdict, note string) {
	if a == nil || a.sess == nil {
		return false, inspectionVerdictRepeat, ""
	}
	target, kind := inspectionTarget(toolName, params)
	key := a.inspectionEvidenceKey(toolName, params)
	refetch := false
	if idx, ok := a.inspectionResultMsg[key]; ok && !a.isMessageVisibleInWire(idx, a.sess.Generation()) {
		refetch = true
	}
	fresh := a.markInspectionEvidence(key)
	verdict, note = inspectionVerdictRepeat, ""
	switch {
	case cacheHit:
		note = "content already visible in the wire"
	case refetch:
		novel, verdict, note = true, inspectionVerdictRefetch, "earlier result was elided"
	case kind == "path" && toolName == "Read":
		adds, why := a.readBringsNewLines(target, readRequestedRange(params))
		switch {
		case !fresh:
			note = "same range requested twice"
		case !adds:
			note = why
		default:
			novel, verdict = true, inspectionVerdictNovel
		}
	case !fresh:
		note = "same target already inspected"
	default:
		novel, verdict = true, inspectionVerdictNovel
	}
	if recorded {
		if toolName == "Read" && !cacheHit {
			a.rememberCoverage(target, params, output)
		}
		if a.inspectionResultMsg == nil {
			a.inspectionResultMsg = make(map[string]int)
		}
		a.inspectionResultMsg[key] = a.sess.MessageCount() - 1
	}
	return novel, verdict, note
}

// readBringsNewLines reports whether a Read asked for lines this turn has not
// already covered, ignoring spans whose result the wire elided.
func (a *Agent) readBringsNewLines(path string, requested lineRange) (bool, string) {
	start, end := requested.start, requested.end
	if start <= 0 {
		start = 1
	}
	if end <= 0 {
		end = math.MaxInt32
	}
	span := end - start + 1
	remaining := []lineRange{{start: start, end: end}}
	for _, covered := range a.inspectionCoverage[path] {
		if !a.isMessageVisibleInWire(covered.msg, a.sess.Generation()) {
			continue
		}
		remaining = subtractRange(remaining, covered.span)
		if len(remaining) == 0 {
			return false, "range already covered"
		}
	}
	fresh := 0
	for _, r := range remaining {
		fresh += r.end - r.start + 1
	}
	// A read that is mostly already-known lines is a re-read; a few shared lines
	// around a chunk boundary are not.
	if fresh*2 < span {
		return false, "range already covered"
	}
	return true, ""
}

// subtractRange removes cut from spans and returns the uncovered pieces.
func subtractRange(spans []lineRange, cut lineRange) []lineRange {
	out := spans[:0]
	for _, s := range spans {
		if cut.end < s.start || cut.start > s.end {
			out = append(out, s)
			continue
		}
		if cut.start > s.start {
			out = append(out, lineRange{start: s.start, end: cut.start - 1})
		}
		if cut.end < s.end {
			out = append(out, lineRange{start: cut.end + 1, end: s.end})
		}
	}
	return out
}

// rememberCoverage records the span a Read actually returned. A read cut by the
// output limit says where to continue, so only the lines before that point are
// covered and the rest stays novel.
func (a *Agent) rememberCoverage(path string, params map[string]any, output string) {
	if path == "" || a.sess == nil {
		return
	}
	r := readRequestedRange(params)
	if r.end <= 0 {
		r.end = math.MaxInt32
	}
	if last, ok := truncatedAtLine(output); ok && last >= r.start && last < r.end {
		r.end = last
	}
	list := a.inspectionCoverage[path]
	list = append(list, coveredRange{span: r, msg: a.sess.MessageCount() - 1})
	if len(list) > inspectionTrailMax*8 {
		list = list[len(list)-inspectionTrailMax*8:]
	}
	if a.inspectionCoverage == nil {
		a.inspectionCoverage = make(map[string][]coveredRange)
	}
	a.inspectionCoverage[path] = list
}

// truncatedAtLine reads the resume point a cut Read reports ("[read truncated at
// line N; call Read again with start_line=N to continue]") and returns the last
// line actually returned. A range that simply ended where it was asked to is
// not a truncation: it reports the line after the range too, which is exactly
// the last covered line.
func truncatedAtLine(output string) (int, bool) {
	const marker = "[read truncated at line "
	idx := strings.Index(output, marker)
	if idx < 0 {
		return 0, false
	}
	rest := output[idx+len(marker):]
	end := strings.IndexByte(rest, ';')
	if end < 0 {
		return 0, false
	}
	line, err := strconv.Atoi(strings.TrimSpace(rest[:end]))
	if err != nil || line <= 1 {
		return 0, false
	}
	return line - 1, true
}

// clearInspectionEvidence forgets what was already inspected after a concrete
// action: the artifact changed, so reading it again is verification, not a
// repeat of evidence gathered before the edit.
func (a *Agent) clearInspectionEvidence() {
	if a == nil {
		return
	}
	a.inspectionSeen = nil
	a.inspectionCoverage = nil
	a.inspectionResultMsg = nil
}

// resetInspectionEvidence starts a turn with no memory of earlier inspections.
func (a *Agent) resetInspectionEvidence() {
	if a == nil {
		return
	}
	a.clearInspectionEvidence()
	a.inspectionRecords = nil
}

// markInspectionEvidence records one read-only fingerprint and reports whether it
// is new in this turn.
func (a *Agent) markInspectionEvidence(sig string) bool {
	if a == nil || strings.TrimSpace(sig) == "" {
		return false
	}
	if a.inspectionSeen == nil {
		a.inspectionSeen = make(map[string]struct{})
	}
	if _, seen := a.inspectionSeen[sig]; seen {
		return false
	}
	a.inspectionSeen[sig] = struct{}{}
	return true
}

type inspectionGuard struct {
	mu             sync.Mutex
	streak         int
	nudged         bool
	distinct       int
	distinctNudged bool
}

// observe records one completed tool call. A successful concrete action resets
// everything. A distinct inspection is evidence: it resets the redundancy
// streak and only feeds the non-fatal distinct counter. A redundant inspection
// feeds the streak, which is the only thing that nudges and stops.
func (g *inspectionGuard) observe(inspection, concrete, success, novel bool) inspectionStep {
	g.mu.Lock()
	defer g.mu.Unlock()
	step := inspectionStep{Streak: g.streak, Distinct: g.distinct}
	if !success {
		return step
	}
	if concrete {
		g.streak, g.nudged = 0, false
		g.distinct, g.distinctNudged = 0, false
		step.Streak, step.Distinct = 0, 0
		return step
	}
	if !inspection {
		return step
	}
	if novel {
		g.streak, g.nudged = 0, false
		g.distinct++
		step.Streak, step.Distinct = 0, g.distinct
		if g.distinct >= inspectionNovelNudgeAt && !g.distinctNudged {
			g.distinctNudged = true
			step.Nudge = inspectionDistinctNudge
		}
		return step
	}
	g.streak++
	step.Streak = g.streak
	if g.streak >= inspectionLimit {
		step.Stop = true
		return step
	}
	if g.streak >= inspectionNudgeAt && !g.nudged {
		g.nudged = true
		step.Nudge = inspectionRepeatNudge
	}
	return step
}

func (g *inspectionGuard) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.streak, g.nudged = 0, false
	g.distinct, g.distinctNudged = 0, false
}

func (g *inspectionGuard) snapshot() (streak, distinct int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.streak, g.distinct
}

// recordInspection keeps one scored call for the anomaly report's trail.
func (a *Agent) recordInspection(toolName string, params map[string]any, verdict, note string, step inspectionStep) {
	if a == nil {
		return
	}
	target, kind := inspectionTarget(toolName, params)
	if strings.EqualFold(toolName, "Bash") {
		// A command is never stored: the report must not leak it.
		target, kind = "", "command"
	} else if kind == "" {
		kind = "other"
	}
	rec := inspectionRecord{
		Call:     a.ToolCallsThisTurn(),
		Tool:     toolName,
		Target:   target,
		Kind:     kind,
		Verdict:  verdict,
		Streak:   step.Streak,
		Distinct: step.Distinct,
		Note:     note,
	}
	if toolName == "Read" {
		rec.Range = reportCallRangeParams(params)
	}
	a.inspectionRecords = append(a.inspectionRecords, rec)
	if len(a.inspectionRecords) > inspectionTrailMax {
		a.inspectionRecords = a.inspectionRecords[len(a.inspectionRecords)-inspectionTrailMax:]
	}
}

// inspectionSummary is what the report shows for the turn: how many
// inspections were novel, how many repeated, and how many actions followed.
type inspectionSummary struct {
	Inspections int
	Novel       int
	Repeat      int
	Refetch     int
	Commands    int
	Streak      int
	Distinct    int
}

func (a *Agent) inspectionSummarySnapshot() inspectionSummary {
	var s inspectionSummary
	if a == nil {
		return s
	}
	for _, rec := range a.inspectionRecords {
		s.Inspections++
		switch rec.Verdict {
		case inspectionVerdictNovel:
			s.Novel++
		case inspectionVerdictRefetch:
			s.Refetch++
		case inspectionVerdictCommand:
			s.Commands++
		default:
			s.Repeat++
		}
	}
	s.Streak, s.Distinct = a.inspection.snapshot()
	return s
}

// inspectionNudgeMessage is the reminder sent when the same evidence is being
// re-read; distinct reads no longer reach this point.
const inspectionNudgeMessage = "Stop inspecting: you are asking again for evidence you already have. " +
	"Use it and take the next concrete action now: change the artifact, produce the requested deliverable, or ask one focused question if the goal is genuinely ambiguous. " +
	"Do not read the same range or run the same search again unless a specific fact is genuinely missing; if it is, name that fact first. Verify changes after making them, not by re-confirming pre-change state."

// inspectionNovelNudgeMessage is the reminder sent when a turn keeps gathering
// distinct evidence without acting. It is deliberately not a stop: exploring is
// work, but at some point the model must spend what it learned.
const inspectionNovelNudgeMessage = "You have inspected many distinct things in this turn without taking a single concrete action. " +
	"That is not a loop yet, but it is time to act on what you have: make the change, produce the deliverable, or answer with what the evidence already supports. " +
	"If a specific fact is still missing, name it, fetch exactly that, and then act. Do not keep broadening the search."

// recoverNoProgress turns a repeated-call stop into one more attempt inside the
// same turn. An inspection-only stop is never retried here because the model
// already received the inspectionNudgeMessage at read 8 and ignored it.
func (a *Agent) recoverNoProgress(ctx context.Context, err error, retries *int) bool {
	if !IsNoProgressErr(err) || IsInspectionLoopErr(err) || a.MissionActive() || *retries >= maxNoProgressRetries {
		return false
	}
	*retries = *retries + 1
	detail := strings.TrimSpace(strings.TrimPrefix(err.Error(), ErrNoProgress.Error()+":"))
	a.noProgress.reset()
	a.inspection.reset()
	reportPath, reportBody := a.writeAnomalyReport("repeated-call", detail)
	a.ui.ShowToolResult("RECOVERY", anomalyRecoveryMessage(
		"repeated tool call detected; asking the model to change its approach", reportPath, reportBody), false, nil)
	message := "Stop repeating: "
	if detail != "" {
		message += strings.TrimSuffix(detail, ".") + ". "
	}
	message += "The same call cannot produce a different result. Change your approach now: use the output you already have, fix the concrete cause, or tell the user in plain text what blocks you. Read again only to fetch a specific missing fact."
	a.sess.AddRuntimeReminder(message)
	a.compactBestEffort(ctx)
	return true
}

// cancelledReply is what the chat stream returns when it was interrupted
// mid-flight. It is a marker, not an answer: the loop must never treat it as
// visible assistant text.
const cancelledReply = "[Cancelled by user]"

// stopErr converts a cancelled context into the turn's stop signal and
// otherwise explains a stop that produced no answer.
func stopErr(ctx context.Context, err error) error {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return turnCancelledErr(err)
	}
	return noAnswerStopErr(err)
}

// noAnswerStopErr explains a turn that stopped without an answer. The session
// and its history are intact, so saying so turns a dead end into a resumable
// stop instead of a silence that reads like a crash.
func noAnswerStopErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w (nothing else ran this turn; the session is intact: press Enter to continue; type a correction instead, or tell the model what to change)", err)
}

// toolCallSignature canonicalizes a tool call (name + params) so identical
// repeats compare equal regardless of map ordering. Internal UI-only keys
// (prefixed with "_") are ignored.
func toolCallSignature(name string, params map[string]any) string {
	filtered := make(map[string]any, len(params))
	for k, v := range params {
		if strings.HasPrefix(k, "_") {
			continue
		}
		filtered[k] = v
	}
	raw, err := json.Marshal(filtered)
	if err != nil {
		return name
	}
	return name + "\x00" + string(raw)
}

func toolOutputSignature(result tools.Result) string {
	sum := sha256.Sum256([]byte(result.Output))
	return fmt.Sprintf("%t:%x", result.IsError, sum[:8])
}

// ErrRepeatedReply marks a turn whose visible answer came back with the same
// content while TODO items stayed pending. One repeat is tolerated (a model
// re-reading its own checklist); the third identical answer stops the turn,
// because asking again only grows a transcript that already argues for the
// loop: the model sees its own repeated summary as the thing to continue.
var ErrRepeatedReply = errors.New("repeated reply with pending TODO items")

// IsRepeatedReplyErr reports whether err is the repeated-answer stop.
func IsRepeatedReplyErr(err error) bool {
	return err != nil && errors.Is(err, ErrRepeatedReply)
}

const (
	// maxRepeatedReplies is how many repeats one turn tolerates before stopping.
	maxRepeatedReplies = 2
	// repeatedReplySimilarity is the word-set overlap (Jaccard) at which two
	// answers count as the same one: a rephrase such as "decidió" / "confirmó"
	// still matches, while an answer about a different step does not.
	repeatedReplySimilarity = 0.6
	// repeatedReplyWindow is how many previous answers are compared against, so
	// alternating between two phrasings cannot dodge the guard.
	repeatedReplyWindow = 3
)

// repeatedReplyWords are dropped before comparing, so function words cannot
// make two different answers look alike (or hide a rephrase of one).
var repeatedReplyWords = map[string]struct{}{
	"a": {}, "al": {}, "and": {}, "are": {}, "as": {}, "at": {}, "by": {}, "con": {},
	"de": {}, "del": {}, "e": {}, "el": {}, "en": {}, "es": {}, "for": {}, "in": {},
	"is": {}, "it": {}, "la": {}, "las": {}, "lo": {}, "los": {}, "of": {}, "o": {},
	"on": {}, "or": {}, "para": {}, "por": {}, "que": {}, "se": {}, "son": {}, "su": {},
	"sus": {}, "that": {}, "the": {}, "to": {}, "u": {}, "un": {}, "una": {}, "unas": {},
	"unos": {}, "with": {}, "y": {},
}

type replyRepeatGuard struct {
	mu     sync.Mutex
	recent []map[string]struct{}
	streak int
}

// observe records one visible answer and returns the run of consecutive
// near-identical answers it closes: 1 for new content, 2 for the first repeat.
func (g *replyRepeatGuard) observe(reply string) int {
	words := replyWordSet(reply)
	if len(words) == 0 {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.similarToRecent(words) {
		g.streak++
	} else {
		g.streak = 1
	}
	g.recent = append(g.recent, words)
	if len(g.recent) > repeatedReplyWindow {
		g.recent = g.recent[len(g.recent)-repeatedReplyWindow:]
	}
	return g.streak
}

func (g *replyRepeatGuard) similarToRecent(words map[string]struct{}) bool {
	for _, prev := range g.recent {
		if wordSetOverlap(prev, words) >= repeatedReplySimilarity {
			return true
		}
	}
	return false
}

// reset clears the guard for a new turn, like noProgressGuard.reset: a streak
// belongs to the turn that spent it.
func (g *replyRepeatGuard) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.recent = nil
	g.streak = 0
}

// replyWordSet lowercases an answer into its set of meaningful words.
func replyWordSet(reply string) map[string]struct{} {
	words := make(map[string]struct{})
	var b strings.Builder
	flush := func() {
		if b.Len() == 0 {
			return
		}
		w := b.String()
		b.Reset()
		if _, skip := repeatedReplyWords[w]; skip {
			return
		}
		words[w] = struct{}{}
	}
	for _, r := range strings.ToLower(reply) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			flush()
		}
	}
	flush()
	return words
}

// wordSetOverlap is the Jaccard similarity of two word sets.
func wordSetOverlap(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	shared := 0
	for w := range a {
		if _, ok := b[w]; ok {
			shared++
		}
	}
	return float64(shared) / float64(len(a)+len(b)-shared)
}

// repeatedReplyNote is the reminder sent back after a repeat. It names the
// repetition and, when the checklist has one, the exact item to execute now:
// the generic "continue with the remaining steps" text is what the model was
// already ignoring, so repeating it verbatim only feeds the loop.
func (a *Agent) repeatedReplyNote(reply string) string {
	note := "Your last reply repeats what you already sent"
	if quote := repeatedReplyQuote(reply); quote != "" {
		note += fmt.Sprintf(" (%q)", quote)
	}
	note += ". Restating it does not finish the checklist."
	if next := a.nextPendingTodo(); next != "" {
		note += fmt.Sprintf(" Execute this item now with a tool call: %q.", next)
	}
	note += " If it is already done or no longer applies, update the checklist with TodoWrite and answer in one short sentence."
	return note
}

// repeatedReplyQuote shortens an answer to the line the reminder shows back, so
// the model reads its own duplicate right next to the instruction to stop.
func repeatedReplyQuote(reply string) string {
	const limit = 120
	line := strings.TrimSpace(reply)
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	if len(line) > limit {
		line = strings.TrimSpace(line[:limit]) + "…"
	}
	return line
}

// repeatedReplyErr ends the turn instead of asking for the same answer again,
// and names what is still open so the user can resume in a clean turn.
func repeatedReplyErr(streak int, next string) error {
	detail := fmt.Sprintf("the same answer came back %d times and the checklist did not move", streak)
	if next != "" {
		detail += fmt.Sprintf(" (next pending item: %q)", next)
	}
	return fmt.Errorf("%w: %s. Nothing was lost: the session and the checklist are intact — press Enter to continue; type a correction instead from a fresh turn, or tell the model what to change", ErrRepeatedReply, detail)
}
