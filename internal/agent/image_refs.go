package agent

import (
	"strconv"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/vision"
)

// Image refs come in two flavors: a path on disk (Read, /image in a persistent
// session) and an id in the session's memory store (an attachment pasted into
// an ephemeral session, which never writes the image anywhere). These helpers
// resolve either kind for the three vision routes: the main model, the bound
// vision role and the sidecar.

// imageMemoryNote explains a marker whose bytes are gone. Ephemeral sessions
// keep attachments in memory on purpose, so this is expected after a restart,
// not a bug the model should hunt for.
const imageMemoryNote = "(image unavailable: this session keeps pasted images in memory, and that attachment is no longer there)"

// imagePayload looks up an in-memory attachment on the session.
func (a *Agent) imagePayload(id string) (string, bool) {
	if a == nil || a.sess == nil {
		return "", false
	}
	return a.sess.ImagePayload(id)
}

// encodeImageRef returns the base64 payload for ref, or a transcript note
// explaining why the image is unavailable.
func (a *Agent) encodeImageRef(ref vision.Ref) (payload, note string) {
	if ref.ID != "" {
		payload, ok := a.imagePayload(ref.ID)
		if !ok {
			return "", imageMemoryNote
		}
		return payload, ""
	}
	return a.encodeAttachedImage(ref.Path)
}

// replaceAllRefs swaps every image marker in content for replacement.
func replaceAllRefs(content, replacement string) string {
	for _, ref := range vision.ParseRefs(content) {
		content = strings.Replace(content, ref.Marker(), replacement, 1)
	}
	return content
}

// refOmittedNote is the transcript note for refs past MaxImagesPerMessage.
func refOmittedNote() string {
	return "(image omitted: at most " + strconv.Itoa(vision.MaxImagesPerMessage) + " images per message)"
}
