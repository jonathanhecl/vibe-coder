// Package clipboard provides cross-platform access to the system clipboard
// for text, images, and file references.
package clipboard

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

// ContentType classifies what is currently in the clipboard.
type ContentType int

const (
	// ContentEmpty means the clipboard is empty or inaccessible.
	ContentEmpty ContentType = iota
	// ContentText is plain text (code, errors, URLs, etc.).
	ContentText
	// ContentImage is a PNG or JPEG image.
	ContentImage
	// ContentFile is one or more file references (copied from a file manager).
	ContentFile
)

// String returns a human-readable label for the content type.
func (t ContentType) String() string {
	switch t {
	case ContentEmpty:
		return "empty"
	case ContentText:
		return "text"
	case ContentImage:
		return "image"
	case ContentFile:
		return "file"
	default:
		return "unknown"
	}
}

// Content is the extracted clipboard payload.
type Content struct {
	Type ContentType
	Text string // populated for ContentText
	// ImagePath is the absolute path of the extracted image for
	// ContentImage. The file is owned by the caller: Paste never deletes
	// it, because the transcript keeps referencing this path long after
	// the turn that produced it.
	ImagePath string
	// Data carries the raw image bytes for ContentImage when the clipboard was
	// read with PasteMemory. Exactly one of Data and ImagePath is set: a
	// memory read never writes the image to disk, so an ephemeral session can
	// attach a screenshot without leaving a file behind.
	Data      []byte
	FilePaths []string // populated for ContentFile
	MIME      string
}

// Paste inspects the system clipboard and returns its content classified
// by type. It never panics; on any error it returns ContentEmpty with a
// descriptive error wrapped in a fmt.Errorf.
//
// An extracted image is written into destDir so the caller controls the
// file's lifetime. When destDir is empty the OS temp dir is used instead;
// callers that keep the image in a session must pass a real directory
// because the temp dir may be reclaimed before the agent reads the path.
func Paste(destDir string) (*Content, error) {
	return paste(destDir, false)
}

// PasteMemory reads the clipboard like Paste, but an image is returned as raw
// bytes in Content.Data instead of being written to a file. Callers use it when
// the image must not touch the disk (temporal and isolated sessions), so the
// interaction leaves no trace in the filesystem or in the OS temp directory.
func PasteMemory() (*Content, error) {
	return paste("", true)
}

func paste(destDir string, memory bool) (*Content, error) {
	switch runtime.GOOS {
	case "darwin":
		return pasteDarwin(destDir, memory)
	case "linux":
		return pasteLinux(destDir, memory)
	case "windows":
		return pasteWindows(destDir, memory)
	default:
		return nil, fmt.Errorf("clipboard access is not supported on %s", runtime.GOOS)
	}
}

// imagePath returns a unique PNG path inside dir, falling back to the OS
// temp dir when dir is empty or unusable.
// imageSeq separates names created inside the same clock tick. Two pastes in a
// row can land on one timestamp, and the second file would then overwrite the
// first.
var imageSeq atomic.Uint64

func imagePath(dir string) string {
	base := fmt.Sprintf("vibe_clipboard_%d_%d.png", time.Now().UnixNano(), imageSeq.Add(1))
	if strings.TrimSpace(dir) == "" {
		return filepath.Join(os.TempDir(), base)
	}
	return filepath.Join(dir, base)
}

// writeClipboardImage stores raw image bytes as a 0600 file inside dir (the OS
// temp dir when dir is empty) and returns its path.
func writeClipboardImage(dir string, data []byte) (string, error) {
	path := imagePath(dir)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// imageContent turns raw image bytes into a Content: bytes only when memory is
// set, a file inside destDir otherwise. ok is false when the file could not be
// written, in which case the caller falls back to text.
func imageContent(data []byte, destDir string, memory bool) (content *Content, ok bool) {
	if memory {
		return &Content{Type: ContentImage, Data: data, MIME: "image/png"}, true
	}
	path, err := writeClipboardImage(destDir, data)
	if err != nil {
		return nil, false
	}
	return &Content{Type: ContentImage, ImagePath: path, MIME: "image/png"}, true
}

// pasteDarwin reads the clipboard on macOS.
// It first tries pngpaste for images, then falls back to pbpaste for text
// and file URLs. In memory mode the image is returned as bytes and no file is
// created.
func pasteDarwin(destDir string, memory bool) (*Content, error) {
	// 1. Try image via pngpaste
	if data, ok := darwinImageBytes(); ok {
		if content, ok := imageContent(data, destDir, memory); ok {
			return content, nil
		}
	}

	// 2. Read raw clipboard text
	raw, err := exec.Command("pbpaste").Output()
	if err != nil {
		return &Content{Type: ContentEmpty}, fmt.Errorf("pbpaste failed: %w", err)
	}

	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return &Content{Type: ContentEmpty}, nil
	}

	// 3. Check for file:// URLs (copied from Finder)
	if paths := parseFileURLs(trimmed); len(paths) > 0 {
		return &Content{
			Type:      ContentFile,
			FilePaths: paths,
			Text:      trimmed,
		}, nil
	}

	// 4. Plain text
	return &Content{
		Type: ContentText,
		Text: trimmed,
		MIME: "text/plain",
	}, nil
}

// darwinImageBytes extracts a PNG image from the clipboard using pngpaste.
// "pngpaste -" writes the bytes to stdout; older builds need a file, so that
// path writes to an anonymous temp file and removes it before returning, which
// keeps the image out of the filesystem for more than a few milliseconds.
func darwinImageBytes() ([]byte, bool) {
	if out, err := exec.Command("pngpaste", "-").Output(); err == nil && len(out) > 0 {
		return out, true
	}
	f, err := os.CreateTemp("", "vibe_clipboard_*.png")
	if err != nil {
		return nil, false
	}
	name := f.Name()
	_ = f.Close()
	defer func() { _ = os.Remove(name) }()
	if err := exec.Command("pngpaste", name).Run(); err != nil {
		return nil, false
	}
	data, err := os.ReadFile(name)
	if err != nil || len(data) == 0 {
		return nil, false
	}
	return data, true
}

// pasteLinux reads the clipboard on Linux, trying Wayland (wl-paste) first,
// then X11 (xclip). In memory mode the image is returned as bytes and no file
// is written.
func pasteLinux(destDir string, memory bool) (*Content, error) {
	// 1. Try an image, Wayland then X11.
	if data, ok := linuxImageBytes(); ok {
		if content, ok := imageContent(data, destDir, memory); ok {
			return content, nil
		}
	}

	// 2. Try Wayland text
	if raw, err := exec.Command("wl-paste", "--type", "text/plain").Output(); err == nil {
		if content := classifyClipboardText(string(raw)); content != nil {
			return content, nil
		}
	}

	// 3. Try X11 text
	if raw, err := exec.Command("xclip", "-selection", "clipboard", "-t", "text/plain", "-o").Output(); err == nil {
		if content := classifyClipboardText(string(raw)); content != nil {
			return content, nil
		}
	}

	// 4. Try file list (Wayland)
	if raw, err := exec.Command("wl-paste", "--type", "text/uri-list").Output(); err == nil {
		if content := parseURIList(string(raw)); content != nil {
			return content, nil
		}
	}

	// 5. Try file list (X11)
	if raw, err := exec.Command("xclip", "-selection", "clipboard", "-t", "text/uri-list", "-o").Output(); err == nil {
		if content := parseURIList(string(raw)); content != nil {
			return content, nil
		}
	}

	return &Content{Type: ContentEmpty}, nil
}

// linuxImageBytes returns the image currently in the clipboard as raw bytes.
// Only stdout is used, so nothing is written to disk: that is what lets an
// ephemeral session attach a screenshot without a temp file.
func linuxImageBytes() ([]byte, bool) {
	attempts := [][]string{
		{"wl-paste", "--type", "image/png"},
		{"xclip", "-selection", "clipboard", "-t", "image/png", "-o"},
	}
	for _, args := range attempts {
		out, err := exec.Command(args[0], args[1:]...).Output()
		if err == nil && len(out) > 0 {
			return out, true
		}
	}
	return nil, false
}

// pasteWindows reads the clipboard on Windows using PowerShell. In memory mode
// the image is returned as bytes and no file is written.
func pasteWindows(destDir string, memory bool) (*Content, error) {
	// 1. Try an image first: PowerShell hands it over as base64 PNG on stdout.
	if data, ok := windowsImageBytes(); ok {
		dir := strings.TrimSpace(destDir)
		if dir == "" {
			dir = os.Getenv("TEMP")
		}
		if content, ok := imageContent(data, dir, memory); ok {
			return content, nil
		}
	}

	// 2. Try file list
	psFiles := `Get-Clipboard -Format FileDropList | ForEach-Object { Write-Output $_.FullName }`
	if out, err := exec.Command("powershell", "-NoProfile", "-Command", psFiles).Output(); err == nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		var paths []string
		for _, l := range lines {
			l = strings.TrimSpace(l)
			if l != "" {
				paths = append(paths, l)
			}
		}
		if len(paths) > 0 {
			return &Content{
				Type:      ContentFile,
				FilePaths: paths,
				Text:      strings.Join(paths, "\n"),
			}, nil
		}
	}

	// 3. Plain text
	if out, err := exec.Command("powershell", "-NoProfile", "-Command", "Get-Clipboard -Format Text").Output(); err == nil {
		if content := classifyClipboardText(string(out)); content != nil {
			return content, nil
		}
	}

	return &Content{Type: ContentEmpty}, nil
}

// windowsImageBytes returns the clipboard image as raw PNG bytes. System.Drawing
// needs an STA thread, so the script runs with -Sta and exits quietly when the
// clipboard holds no bitmap.
const windowsImageScript = `Add-Type -AssemblyName System.Windows.Forms; ` +
	`Add-Type -AssemblyName System.Drawing; ` +
	`$img = [System.Windows.Forms.Clipboard]::GetImage(); ` +
	`if ($img) { $ms = New-Object System.IO.MemoryStream; ` +
	`$img.Save($ms, [System.Drawing.Imaging.ImageFormat]::Png); ` +
	`[Convert]::ToBase64String($ms.ToArray()) }`

func windowsImageBytes() ([]byte, bool) {
	out, err := exec.Command("powershell", "-NoProfile", "-Sta", "-Command", windowsImageScript).Output()
	if err != nil {
		return nil, false
	}
	encoded := strings.TrimSpace(string(out))
	if encoded == "" {
		return nil, false
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) == 0 {
		return nil, false
	}
	return data, true
}

// classifyClipboardText inspects raw clipboard text and returns a Content
// if it is non-empty and not just whitespace.
func classifyClipboardText(raw string) *Content {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	// Check for file:// URLs
	if paths := parseFileURLs(trimmed); len(paths) > 0 {
		return &Content{
			Type:      ContentFile,
			FilePaths: paths,
			Text:      trimmed,
		}
	}
	return &Content{
		Type: ContentText,
		Text: trimmed,
		MIME: "text/plain",
	}
}

// parseFileURLs extracts local file paths from file:// URL strings.
func parseFileURLs(raw string) []string {
	var paths []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "file://") {
			if u, err := url.Parse(line); err == nil {
				path := u.Path
				// On macOS/Linux, url.Path is already clean.
				// On Windows, strip the leading slash before the drive letter.
				if runtime.GOOS == "windows" && len(path) > 2 && path[0] == '/' && path[2] == ':' {
					path = path[1:]
				}
				paths = append(paths, path)
			}
		} else if _, err := os.Stat(line); err == nil {
			// Plain path that exists on disk
			paths = append(paths, line)
		}
	}
	return paths
}

// parseURIList parses a text/uri-list (standard Linux clipboard format).
func parseURIList(raw string) *Content {
	lines := strings.Split(raw, "\n")
	var paths []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "file://") {
			if u, err := url.Parse(line); err == nil {
				path := u.Path
				if runtime.GOOS == "windows" && len(path) > 2 && path[0] == '/' && path[2] == ':' {
					path = path[1:]
				}
				paths = append(paths, path)
			}
		}
	}
	if len(paths) == 0 {
		return nil
	}
	return &Content{
		Type:      ContentFile,
		FilePaths: paths,
		Text:      strings.Join(paths, "\n"),
	}
}
