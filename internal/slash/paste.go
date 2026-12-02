package slash

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/clipboard"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/vision"
)

// ErrClipboardHasNoImage reports a Ctrl+V with no image in the clipboard. It is
// the common case (text is pasted by the terminal itself), so callers stay quiet
// about it.
var ErrClipboardHasNoImage = errors.New("the clipboard has no image")

// PasteTaskFromSlash reads the clipboard and constructs a user message
// that includes the clipboard content. It returns the message and true
// if the line is a /paste or /image command.
//
// The returned message is ready to send to the agent. For images it
// contains the vision marker; for text and files it contains the raw
// content inline.
func PasteTaskFromSlash(c *Ctx, line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return "", false
	}

	isPaste := func(s string) bool {
		s = strings.ToLower(s)
		return s == "/paste" || s == "/image"
	}
	var userPrompt string
	switch cmd := strings.ToLower(fields[0]); {
	case cmd == "/paste" || cmd == "/image" || cmd == "paste" || cmd == "image":
		// Everything after the command is the user's prompt.
		userPrompt = strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
	case isPaste(fields[len(fields)-1]):
		// Trailing form: "what do you see? /image".
		last := fields[len(fields)-1]
		userPrompt = strings.TrimSpace(strings.TrimSuffix(trimmed, last))
	default:
		return "", false
	}

	content, err := readClipboard(c)
	if err != nil {
		return fmt.Sprintf("[System Note] Failed to read clipboard: %v", err), true
	}
	noteUserProvidedPaths(c, content)
	if content.Type == clipboard.ContentImage && len(content.Data) > 0 {
		marker, err := attachImageData(c, content.Data)
		if err != nil {
			return fmt.Sprintf("[System Note] Failed to attach the clipboard image: %v", err), true
		}
		return buildMarkerMessage(userPrompt, marker), true
	}

	// The image file is intentionally NOT deleted here. The marker built
	// below is a plain-text path that the agent resolves to real bytes only
	// at send time, and the transcript keeps referencing it on every later
	// turn. Deleting it now would leave the model pointing at a file that
	// never existed. The image lives in the session media dir instead and
	// goes away together with the session.
	return buildPasteMessage(userPrompt, content), true
}

// AttachClipboardImage reads an image from the clipboard and returns the
// transcript marker for it (the Ctrl+V gesture). Nothing is returned when the
// clipboard holds text or files instead: those are pasted by the terminal.
func AttachClipboardImage(c *Ctx) (string, error) {
	content, err := readClipboard(c)
	if err != nil {
		return "", err
	}
	if content.Type != clipboard.ContentImage {
		return "", ErrClipboardHasNoImage
	}
	if len(content.Data) > 0 {
		return attachImageData(c, content.Data)
	}
	if content.ImagePath == "" {
		return "", ErrClipboardHasNoImage
	}
	noteUserProvidedPaths(c, content)
	return vision.MarkerFor(content.ImagePath), nil
}

// readClipboard reads the clipboard for this session. A temporal or isolated
// session must leave no file behind, so its image comes back as bytes and is
// attached through the session's in-memory store. A persistent session keeps
// the image in its media directory, which is what lets a resumed transcript
// still show it.
func readClipboard(c *Ctx) (*clipboard.Content, error) {
	if ephemeralSession(c) {
		return clipboard.PasteMemory()
	}
	return clipboard.Paste(clipboardMediaDir(c))
}

// ephemeralSession reports whether the session must keep attachments in memory.
func ephemeralSession(c *Ctx) bool {
	return c != nil && c.Cfg != nil && (c.Cfg.Temporal || c.Cfg.Isolated)
}

// attachImageData encodes an in-memory image and returns its marker. The bytes
// never touch the disk: the payload lives in the session store until the
// process ends.
func attachImageData(c *Ctx, data []byte) (string, error) {
	if c == nil || c.Session == nil {
		return "", fmt.Errorf("no session to hold the image")
	}
	payload, err := vision.EncodeBytes(data, vision.MaxDimension)
	if err != nil {
		return "", err
	}
	id := c.Session.PutImagePayload(payload)
	if id == "" {
		return "", fmt.Errorf("could not store the image in the session")
	}
	return vision.MarkerForMemory(id), nil
}

// noteUserProvidedPaths tells the permission layer which files the user handed
// over themselves. Assisted mode (decision model) forwards this to the decision
// model so an opaque clipboard filename is not mistaken for a path the agent
// invented, which would otherwise drop the decision to "review" and prompt the
// user for a file they just pasted.
func noteUserProvidedPaths(c *Ctx, content *clipboard.Content) {
	if c == nil || c.Perm == nil || content == nil {
		return
	}
	if content.Type == clipboard.ContentImage && content.ImagePath != "" {
		c.Perm.NoteUserProvidedPath(content.ImagePath)
	}
	for _, p := range content.FilePaths {
		c.Perm.NoteUserProvidedPath(p)
	}
}

// clipboardMediaDir returns the directory that receives pasted clipboard
// images, creating it on demand. It returns "" when no session storage is
// available, which makes clipboard.Paste fall back to the OS temp dir.
func clipboardMediaDir(c *Ctx) string {
	if c == nil || c.Cfg == nil || c.Session == nil {
		return ""
	}
	if c.Cfg.Temporal {
		return ""
	}
	if c.Cfg.Isolated {
		cwd := strings.TrimSpace(c.Cfg.Cwd)
		if cwd == "" {
			return ""
		}
		dir := filepath.Join(cwd, ".vibe-isolated-media", c.Session.ID())
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return ""
		}
		return dir
	}
	dir, err := session.EnsureMediaDir(c.Cfg.SessionsDir, c.Session.ID())
	if err != nil {
		return ""
	}
	return dir
}

// buildMarkerMessage joins the user's prompt and an image marker. Markers
// resolve to pixels at send time; the position inside the text does not matter.
func buildMarkerMessage(userPrompt, marker string) string {
	if userPrompt != "" {
		return fmt.Sprintf("%s\n\n%s", userPrompt, marker)
	}
	return marker
}

// buildPasteMessage constructs the user message from clipboard content.
// It is a pure function (no I/O) so it can be tested without a real
// clipboard. Any image file referenced by the message is owned by the
// caller and must stay readable for the lifetime of the session transcript.
func buildPasteMessage(userPrompt string, content *clipboard.Content) string {
	switch content.Type {
	case clipboard.ContentEmpty:
		if userPrompt != "" {
			return fmt.Sprintf("%s\n\n[System Note] The clipboard is empty or contains no supported content (text, image, or file).", userPrompt)
		}
		return "[System Note] The clipboard is empty or contains no supported content (text, image, or file)."

	case clipboard.ContentImage:
		// The marker carries the image; at send time it becomes real pixels in
		// the message's images field behind a pathless "(image attached)" note.
		// Deliberately no filename and no "look at file X" instruction: the
		// user's own prompt is the question, and naming a path only made the
		// model go Read/DescribeImage a file it did not need.
		return buildMarkerMessage(userPrompt, vision.MarkerFor(content.ImagePath))

	case clipboard.ContentText:
		if userPrompt != "" {
			return fmt.Sprintf("%s\n\n--- clipboard ---\n%s\n--- end clipboard ---", userPrompt, content.Text)
		}
		return fmt.Sprintf("Clipboard content:\n\n%s", content.Text)

	case clipboard.ContentFile:
		paths := strings.Join(content.FilePaths, "\n")
		if userPrompt != "" {
			return fmt.Sprintf("%s\n\nFiles copied to the clipboard:\n%s\n(Use Read or Bash to access them)", userPrompt, paths)
		}
		return fmt.Sprintf("Files copied to the clipboard:\n%s\n(Use Read or Bash to access them)", paths)

	default:
		return "[System Note] Unknown clipboard content type."
	}
}
