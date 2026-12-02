package agent

import (
	"context"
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

// describeImageRef returns a vision-role or sidecar description of ref. viaRole
// selects the route; the caller already decided which one is active.
func (a *Agent) describeImageRef(ctx context.Context, ref vision.Ref, viaRole bool) (string, string) {
	if ref.ID == "" {
		if viaRole {
			return a.describeViaVisionRole(ctx, ref.Path)
		}
		return a.describeViaSidecar(ctx, ref.Path)
	}
	payload, ok := a.imagePayload(ref.ID)
	if !ok {
		return "", imageMemoryNote
	}
	key := "mem|" + ref.ID
	if viaRole {
		key = "visionrole|" + key
	} else {
		key = "desc|" + key
	}
	if cached, hit := a.descCache().Get(key); hit {
		return cached, ""
	}
	// The payload is immutable per id, so the id alone is a complete cache key.
	const label = "clipboard image"
	var (
		desc string
		err  error
	)
	if viaRole {
		a.mu.RLock()
		v := a.visionRole
		a.mu.RUnlock()
		desc, err = v.DescribePayload(ctx, payload, label, "")
	} else {
		a.mu.RLock()
		side := a.side
		a.mu.RUnlock()
		if side == nil || !side.Enabled() {
			return "", "(image unavailable: sidecar is not enabled)"
		}
		desc, err = side.DescribePayload(ctx, payload, label, "")
	}
	if err != nil {
		route := "sidecar vision"
		if viaRole {
			route = "vision role"
		}
		return "", "(" + route + " failed: " + shortVisionError(err) + ")"
	}
	a.descCache().Put(key, desc)
	return desc, ""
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
