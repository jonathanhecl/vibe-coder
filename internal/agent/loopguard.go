package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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

// inspectionNudgeAt injects one non-fatal reminder to act on gathered evidence
// before the hard inspectionLimit stops the turn.
const inspectionNudgeAt = 8

// inspectionLimit bounds consecutive successful local inspections without an
// intervening state-changing action.
const inspectionLimit = 14

// inspectionTargetReads is how many times one target (a file, a pattern, a
// query) may be inspected in a turn before further reads of it stop counting as
// fresh evidence. Reading a large file in chunks is work; reading the same file
// again and again, each time a new range, is the loop the evidence rule used to
// hide: the guard was reset on every chunk, so it never nudged or stopped.
const inspectionTargetReads = 3

// inspectionTargetSig names what a read-only call inspects, ignoring the range
// and limit so every chunk of one file shares a target. It returns "" for calls
// with no single target, which are left on the evidence-only path.
func inspectionTargetSig(toolName string, params map[string]any) string {
	keys := []string{"file_path", "path", "pattern", "query", "url", "notebook_path"}
	for _, key := range keys {
		value, ok := params[key]
		if !ok {
			continue
		}
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			continue
		}
		return toolName + "\x00" + text
	}
	return ""
}

// noteInspectionTarget counts one inspection of a target and reports how many
// times it has been inspected this turn. A state-changing action clears the
// counters, so the file can be read again after it changed.
func (a *Agent) noteInspectionTarget(sig string) int {
	if a == nil || sig == "" {
		return 0
	}
	if a.inspectionTargets == nil {
		a.inspectionTargets = make(map[string]int)
	}
	a.inspectionTargets[sig]++
	return a.inspectionTargets[sig]
}

// clearInspectionEvidence forgets what was already inspected after a concrete
// action: the artifact changed, so reading it again is verification, not a
// repeat of evidence gathered before the edit.
func (a *Agent) clearInspectionEvidence() {
	if a != nil {
		a.inspectionSeen = nil
		a.inspectionTargets = nil
	}
}

// inspectionRereadMessage names the file being re-read and demands the next
// concrete action, so the model can see what the guard noticed.
func inspectionRereadMessage(target string, reads int) string {
	name := target
	if idx := strings.IndexByte(name, '\x00'); idx >= 0 {
		name = name[idx+1:]
	}
	return fmt.Sprintf("Stop re-reading %s: you have inspected it %d times this turn without changing anything. "+
		"Use what you already have and make the next concrete change now (Write, Edit, or a mutating Bash command). "+
		"Do not open another range of the same file unless a specific fact is still missing; if it is, name that fact before reading again.", name, reads)
}

type inspectionGuard struct {
	mu     sync.Mutex
	streak int
	nudged bool
}

// observe records one completed tool call. Successful concrete actions reset
// the streak, and so does a read that adds new evidence (a range or query never
// inspected this turn): scanning a 900-line file in chunks is work, not a stall.
// Bookkeeping calls and failures leave the streak untouched. At
// inspectionNudgeAt, nudge is returned once so the model gets a warning before
// stop fires at inspectionLimit.
func (g *inspectionGuard) observe(inspection, concrete, success, newEvidence bool) (streak int, nudge bool, stop bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !success {
		return g.streak, false, false
	}
	if concrete || newEvidence {
		g.streak = 0
		g.nudged = false
		return 0, false, false
	}
	if !inspection {
		return g.streak, false, false
	}
	g.streak++
	if g.streak >= inspectionLimit {
		return g.streak, false, true
	}
	if g.streak >= inspectionNudgeAt && !g.nudged {
		g.nudged = true
		return g.streak, true, false
	}
	return g.streak, false, false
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

func (g *inspectionGuard) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.streak = 0
	g.nudged = false
}

// inspectionNudgeMessage is the reminder sent when the same evidence is being
// re-read; distinct reads no longer reach this point.
const inspectionNudgeMessage = "Stop inspecting: you have run several read-only calls without acting. " +
	"Use the evidence already gathered and take the next concrete action now: change the artifact, produce the requested deliverable, or ask one focused question if the goal is genuinely ambiguous. " +
	"Do not inspect again unless you can name a specific new fact that is missing. Verify changes after making them, not by re-confirming pre-change state."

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
