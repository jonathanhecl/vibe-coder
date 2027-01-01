package agent

import (
	"errors"
	"regexp"
	"strings"
)

// ErrThinkingLoopRepeated marks a reasoning stream that keeps restating the
// same idea in different words (a deterministic fallback for when no decision
// model is configured or it does not notice the paraphrase loop).
var ErrThinkingLoopRepeated = errors.New("thinking loop detected: repeated reasoning blocks")

// IsThinkingLoopRepeatedErr reports whether err is the deterministic reasoning
// repetition stop.
func IsThinkingLoopRepeatedErr(err error) bool {
	return err != nil && errors.Is(err, ErrThinkingLoopRepeated)
}

var sentenceSplitRE = regexp.MustCompile(`[.!?。！？]+[\s"»”)]*`)

// repetitionBlocks splits text into comparable prose units: paragraphs first,
// then lines/sentences when the model wrote one long block. Fenced code blocks
// are ignored so legitimate repetitive code or fixtures are not misclassified.
func repetitionBlocks(text string) []string {
	text = stripFencedCodeBlocks(text)
	paras := paraRegex.Split(strings.TrimSpace(text), -1)
	blocks := make([]string, 0, len(paras))
	for _, p := range paras {
		p = strings.TrimSpace(p)
		if p != "" {
			blocks = append(blocks, p)
		}
	}
	if len(blocks) < 2 {
		lines := strings.Split(text, "\n")
		blocks = blocks[:0]
		for _, line := range lines {
			if l := strings.TrimSpace(line); l != "" {
				blocks = append(blocks, l)
			}
		}
	}
	if len(blocks) < 2 {
		sentences := sentenceSplitRE.Split(strings.TrimSpace(text), -1)
		blocks = blocks[:0]
		for _, s := range sentences {
			if s = strings.TrimSpace(s); s != "" {
				blocks = append(blocks, s)
			}
		}
	}
	return blocks
}

func stripFencedCodeBlocks(s string) string {
	if !strings.Contains(s, "```") {
		return s
	}
	var b strings.Builder
	inFence := false
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if !inFence {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// repetitionStats counts near-duplicate prose blocks using the same word-set
// overlap as the repeated-reply guard. Only blocks with at least minWords
// meaningful words participate, so short headings or list labels never count.
func repetitionStats(text string, minWords int, similarity float64) (blocks, duplicates, longest int) {
	raw := repetitionBlocks(text)
	var recent []map[string]struct{}
	run := 0
	for _, block := range raw {
		words := replyWordSet(block)
		if len(words) < minWords {
			continue
		}
		blocks++
		similar := false
		for _, prev := range recent {
			if wordSetOverlap(prev, words) >= similarity {
				similar = true
				break
			}
		}
		if similar {
			duplicates++
			run++
		} else {
			run = 1
		}
		if run > longest {
			longest = run
		}
		recent = append(recent, words)
		if len(recent) > repeatedReplyWindow {
			recent = recent[len(recent)-repeatedReplyWindow:]
		}
	}
	return blocks, duplicates, longest
}

// thinkingRepetitionDetected reports whether the reasoning stream has started
// restating the same idea repeatedly. The threshold is deliberately
// conservative: four comparable blocks with a run of three paraphrases, or at
// least five blocks with three duplicates. Normal reasoning revisits a point
// once; it does not cycle on it.
func thinkingRepetitionDetected(thinking string) bool {
	blocks, duplicates, longest := repetitionStats(thinking, 8, repeatedReplySimilarity)
	if blocks < 4 {
		return false
	}
	return longest >= 3 || (blocks >= 5 && duplicates >= 3)
}

// replyRepeatsItself reports whether a visible answer is mostly paraphrased
// repetitions of the same few points (the text-only repetition loop models hit
// when their reasoning spins without reaching a decision).
func replyRepeatsItself(reply string) bool {
	blocks, duplicates, longest := repetitionStats(reply, 8, repeatedReplySimilarity)
	if blocks < 4 {
		return false
	}
	return longest >= 3 || (blocks >= 5 && duplicates >= 3)
}
