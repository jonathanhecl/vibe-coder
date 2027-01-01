package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/sandbox"
)

const virtualSandboxPrefix = "vibe-sandbox-"

// StartVirtualSandbox enters the irreversible /sandbox session: it creates a
// fresh ephemeral workspace (preferring memory-backed /dev/shm when available),
// turns on temporal persistence rules and confines all tools to that root via
// VirtualSandbox. The existing session/work state must be saved and cleared by
// the caller before invoking this. It fails closed when bubblewrap is not
// available because a partial sandbox would expose the host filesystem.
func (c *Config) StartVirtualSandbox() error {
	if c == nil {
		return errors.New("no configuration")
	}
	if c.VirtualSandbox {
		return errors.New("virtual sandbox is already active")
	}
	if ok, reason := sandbox.VirtualSupported(); !ok {
		if strings.TrimSpace(reason) == "" {
			reason = "virtual filesystem backend unavailable"
		}
		return fmt.Errorf("virtual sandbox requires bubblewrap on Linux: %s", reason)
	}

	sourceCwd := strings.TrimSpace(c.cwdBeforeSandbox())
	root := ""
	var lastErr error
	for _, base := range []string{"/dev/shm", os.TempDir()} {
		if strings.TrimSpace(base) == "" {
			continue
		}
		if info, err := os.Stat(base); err != nil || !info.IsDir() {
			continue
		}
		dir, err := os.MkdirTemp(base, virtualSandboxPrefix+"*")
		if err != nil {
			lastErr = err
			continue
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			lastErr = err
			continue
		}
		root = dir
		break
	}
	if root == "" {
		if lastErr != nil {
			return fmt.Errorf("create virtual sandbox workspace: %w", lastErr)
		}
		return errors.New("create virtual sandbox workspace: no writable temp directory")
	}
	if err := os.MkdirAll(filepath.Join(root, LocalTempDirName), 0o700); err != nil {
		_ = os.RemoveAll(root)
		return fmt.Errorf("create virtual sandbox temp dir: %w", err)
	}
	copied, copiedBytes, copyWarn, err := seedVirtualWorkspace(sourceCwd, root)
	if err != nil {
		_ = os.RemoveAll(root)
		return fmt.Errorf("copy workspace snapshot into virtual sandbox: %w", err)
	}

	c.VirtualSandbox = true
	c.VirtualRoot = root
	c.VirtualSeedFiles = copied
	c.VirtualSeedBytes = copiedBytes
	c.VirtualSeedWarning = copyWarn
	c.Cwd = root
	c.Temporal = true
	c.Isolated = false
	c.NewSession = true
	c.ContextEngine = ""
	c.RAG = false
	c.ContextFiles = nil
	c.SkillsDirs = nil
	c.LSP.Enabled = LSPOff
	c.LSP.AfterEdit = false
	c.Sandbox.Mode = string(sandbox.ModeOn)
	c.Sandbox.WritePaths = nil
	return nil
}

// cwdBeforeSandbox returns the original project directory before the config
// was switched to the ephemeral root.
func (c *Config) cwdBeforeSandbox() string {
	if c == nil {
		return ""
	}
	if !c.VirtualSandbox && strings.TrimSpace(c.Cwd) != "" {
		return c.Cwd
	}
	return ""
}

const (
	maxVirtualSeedFiles = 20000
	maxVirtualSeedBytes = 128 << 20
)

// seedVirtualWorkspace makes a one-way copy of the user's folder into the
// ephemeral sandbox root. Files are only read from the host here, before the
// sandbox starts; subsequent edits stay in the virtual workspace. Heavy VCS and
// vibe scratch directories are skipped, as are symlinks (which could point
// back at the host) and anything beyond the safety cap.
func seedVirtualWorkspace(src, dst string) (files int, totalBytes int64, warning string, err error) {
	src = strings.TrimSpace(src)
	dst = strings.TrimSpace(dst)
	if src == "" || dst == "" {
		return 0, 0, "", nil
	}
	info, statErr := os.Stat(src)
	if statErr != nil || !info.IsDir() {
		return 0, 0, "", nil
	}
	srcAbs, err := filepath.Abs(src)
	if err != nil {
		return 0, 0, "", err
	}
	dstAbs, err := filepath.Abs(dst)
	if err != nil {
		return 0, 0, "", err
	}
	if srcAbs == dstAbs {
		return 0, 0, "", nil
	}
	warn := ""
	err = filepath.WalkDir(srcAbs, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if path == srcAbs {
			return nil
		}
		rel, relErr := filepath.Rel(srcAbs, path)
		if relErr != nil || rel == "." || strings.HasPrefix(rel, "..") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if virtualSeedSkipFile(d.Name()) {
			return nil
		}
		if d.IsDir() {
			if virtualSeedSkipDir(d.Name()) {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dstAbs, rel), 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if files >= maxVirtualSeedFiles || totalBytes >= maxVirtualSeedBytes {
			warn = fmt.Sprintf("workspace snapshot capped at %d files / %d MiB; remaining files were not copied",
				maxVirtualSeedFiles, maxVirtualSeedBytes>>20)
			return filepath.SkipAll
		}
		fileInfo, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		if totalBytes+fileInfo.Size() > maxVirtualSeedBytes {
			warn = fmt.Sprintf("workspace snapshot capped at %d MiB; some files were not copied", maxVirtualSeedBytes>>20)
			return filepath.SkipAll
		}
		target := filepath.Join(dstAbs, rel)
		if mkErr := os.MkdirAll(filepath.Dir(target), 0o755); mkErr != nil {
			return mkErr
		}
		in, openErr := os.Open(path)
		if openErr != nil {
			return nil
		}
		out, createErr := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, fileInfo.Mode().Perm())
		if createErr != nil {
			_ = in.Close()
			return createErr
		}
		n, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		_ = in.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		files++
		totalBytes += n
		return nil
	})
	if err != nil {
		return files, totalBytes, warn, err
	}
	return files, totalBytes, warn, nil
}

func virtualSeedSkipFile(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case ".vibe-isolated.jsonl", ".vibe-isolated-history.txt",
		".vibe-isolated-vmem.db", ".vibe-isolated-vmem.db-wal", ".vibe-isolated-vmem.db-shm":
		return true
	default:
		return false
	}
}

func virtualSeedSkipDir(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case ".git", ".vibe-tmp", ".vibe-swarm", ".vibe-isolated-media", ".vibe-cache":
		return true
	default:
		return false
	}
}

// CleanupVirtualSandbox removes the ephemeral virtual workspace. It only
// deletes a directory this process created (prefix + virtual root marker) so a
// corrupted config can never point it at a user directory.
func (c *Config) CleanupVirtualSandbox() error {
	if c == nil || !c.VirtualSandbox {
		return nil
	}
	root := strings.TrimSpace(c.VirtualRoot)
	c.VirtualSandbox = false
	c.VirtualRoot = ""
	if root == "" {
		return nil
	}
	if !strings.HasPrefix(filepath.Base(root), virtualSandboxPrefix) {
		return fmt.Errorf("refusing to remove unexpected virtual sandbox path %q", root)
	}
	if err := os.RemoveAll(root); err != nil {
		return fmt.Errorf("remove virtual sandbox workspace: %w", err)
	}
	return nil
}
