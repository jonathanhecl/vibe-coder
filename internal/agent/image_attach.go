package agent

import (
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/ollama"
	"github.com/jonathanhecl/vibe-coder/internal/vision"
)

// resolveImageAttachments converts image markers in outgoing user messages
// into real Ollama image payloads. Markers are produced by Read on image files
// and by an image pasted into the prompt. They stay as plain text in the
// session transcript (cheap to persist, summarize and resume) and become bytes
// only here, at send time.
func (a *Agent) resolveImageAttachments(msgs []ollama.Message) []ollama.Message {
	out := make([]ollama.Message, len(msgs))
	latest := -1
	for i, m := range msgs {
		if m.Role == "user" && len(vision.ParseRefs(m.Content)) > 0 {
			latest = i
		}
	}
	for i, m := range msgs {
		out[i] = m
		if m.Role != "user" {
			continue
		}
		refs := vision.ParseRefs(m.Content)
		if len(refs) == 0 {
			continue
		}
		content := m.Content
		if i != latest {
			// Only the newest image travels as pixels. Re-sending every past
			// image made the model answer about an older screenshot instead
			// of the one the user just sent.
			out[i].Content = replaceAllRefs(content, "(earlier image, no longer attached)")
			continue
		}
		var images []string
		for idx, ref := range refs {
			marker := ref.Marker()
			if idx >= vision.MaxImagesPerMessage {
				content = strings.Replace(content, marker, refOmittedNote(), 1)
				continue
			}
			payload, note := a.encodeImageRef(ref)
			if note != "" {
				content = strings.Replace(content, marker, note, 1)
				continue
			}
			images = append(images, payload)
			if ref.Path != "" {
				a.paths.add(ref.Path)
			}
			// Replace the marker with a pathless note. The image bytes are
			// already in the message; naming a file only invites the model to
			// go Read/DescribeImage a path it does not need, which is how a
			// pasted screenshot turned into PATH ERRORs and permission
			// prompts. A path the model cannot use is worse than no path.
			content = strings.Replace(content, marker, "(image attached)", 1)
		}
		out[i].Content = content
		out[i].Images = append(out[i].Images, images...)
	}
	return out
}

// encodeAttachedImage returns the base64 payload for path (cached per file
// revision), or a transcript note explaining why the image is unavailable.
func (a *Agent) encodeAttachedImage(path string) (string, string) {
	key, err := vision.CacheKey(path)
	if err != nil {
		return "", "(image unavailable: " + shortVisionError(err) + ")"
	}
	payload, err := a.imageCache().GetOrEncode(key, func() (string, error) {
		return vision.EncodeFile(path)
	})
	if err != nil {
		return "", "(image unavailable: " + shortVisionError(err) + ")"
	}
	return payload, ""
}

func (a *Agent) imageCache() *vision.Cache {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.imgCache == nil {
		a.imgCache = vision.NewCache()
	}
	return a.imgCache
}

// shortVisionError keeps transcript notes compact; details stay in logs.
func shortVisionError(err error) string {
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 160 {
		msg = msg[:160] + "..."
	}
	return msg
}
