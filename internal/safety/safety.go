package safety

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

var (
	backgroundPatterns = []*regexp.Regexp{
		regexp.MustCompile(`&\s*$`),
		regexp.MustCompile(`&\s*\)`),
		regexp.MustCompile(`&\s*;`),
		regexp.MustCompile(`\bnohup\b`),
		regexp.MustCompile(`\bsetsid\b`),
		regexp.MustCompile(`\bdisown\b`),
		regexp.MustCompile(`\bscreen\s+-[dDm]`),
		regexp.MustCompile(`\btmux\b.*\b(new|send)`),
		regexp.MustCompile(`\bat\s+now\b`),
		regexp.MustCompile(`bash\s+-c\s+['"][^'"]*&`),
		regexp.MustCompile(`sh\s+-c\s+['"][^'"]*&`),
	}

	dangerousPatterns = []struct {
		pattern *regexp.Regexp
		reason  string
	}{
		{regexp.MustCompile(`(?i)\bcurl\b.*\|\s*\bsh\b`), "curl piped to shell"},
		{regexp.MustCompile(`(?i)\bwget\b.*\|\s*\bsh\b`), "wget piped to shell"},
		{regexp.MustCompile(`(?i)\b(iwr|irm)\b.*\|\s*\biex\b`), "remote script piped to Invoke-Expression"},
		{regexp.MustCompile(`(?i)\binvoke-(webrequest|restmethod)\b.*\|\s*\binvoke-expression\b`), "remote script piped to Invoke-Expression"},
		{regexp.MustCompile(`(?i)\biex\b.*\bnet\.webclient\b`), "Invoke-Expression with Net.WebClient"},
		{regexp.MustCompile(`(?i)\bnet\.webclient\b.*\biex\b`), "Net.WebClient piped to Invoke-Expression"},
		{regexp.MustCompile(`(?i)\brm\s+-rf\s+/`), "rm -rf from root"},
		{regexp.MustCompile(`(?i)\bmkfs\b`), "format filesystem"},
		{regexp.MustCompile(`(?i)\bdd\b.*\bof=/dev/`), "dd to device"},
		{regexp.MustCompile(`(?i)>\s*/etc/`), "overwrite system files"},
		{regexp.MustCompile(`(?i)\beval\b.*\bbase64\b`), "eval with base64 decode"},
	}
)

var protectedWriteIndicators = []string{
	">", ">>", "tee ", "mv ", "cp ", "echo ", "cat ", "sed ", "dd ", "install ",
	"printf ", "perl ", "python", "ruby ", "bash -c", "sh -c", "ln ",
}

// CleanEnv returns a sanitized copy of the current process environment using a
// strict allowlist. Unknown variables are dropped by default so secrets with
// unusual names cannot leak into child processes. Users can opt specific
// variable names back in via the comma-separated VIBE_ENV_PASSTHROUGH variable.
func CleanEnv() []string {
	var extra []string
	if raw := strings.TrimSpace(os.Getenv("VIBE_ENV_PASSTHROUGH")); raw != "" {
		for _, item := range strings.Split(raw, ",") {
			if name := strings.TrimSpace(item); name != "" {
				extra = append(extra, name)
			}
		}
	}
	return CleanEnvWithPassthrough(extra)
}

// CleanEnvWithPassthrough returns a sanitized copy of the current process
// environment keeping only allowlisted variables (plus LC_* prefixes) and the
// exact variable names listed in extra (case-insensitive).
func CleanEnvWithPassthrough(extra []string) []string {
	allow := map[string]struct{}{
		"PATH": {}, "HOME": {}, "USER": {}, "LOGNAME": {}, "SHELL": {}, "TERM": {}, "LANG": {}, "TZ": {},
		"TMPDIR": {}, "TMP": {}, "TEMP": {}, "DISPLAY": {}, "WAYLAND_DISPLAY": {}, "XDG_RUNTIME_DIR": {},
		"XDG_DATA_HOME": {}, "XDG_CONFIG_HOME": {}, "XDG_CACHE_HOME": {}, "XDG_STATE_HOME": {},
		"SSH_AUTH_SOCK": {}, "EDITOR": {}, "VISUAL": {}, "PAGER": {}, "HOSTNAME": {}, "PWD": {}, "OLDPWD": {},
		"SHLVL": {}, "COLORTERM": {}, "TERM_PROGRAM": {}, "COLUMNS": {}, "LINES": {}, "NO_COLOR": {}, "FORCE_COLOR": {},
		"CC": {}, "CXX": {}, "CFLAGS": {}, "CXXFLAGS": {}, "LDFLAGS": {}, "PKG_CONFIG_PATH": {},
		"GOPATH": {}, "GOROOT": {}, "GOCACHE": {}, "GOMODCACHE": {}, "GOPROXY": {}, "GONOSUMDB": {},
		"CGO_ENABLED": {}, "GOOS": {}, "GOARCH": {},
		"CARGO_HOME": {}, "RUSTUP_HOME": {}, "JAVA_HOME": {}, "NVM_DIR": {}, "PYENV_ROOT": {},
		"VIRTUAL_ENV": {}, "CONDA_DEFAULT_ENV": {}, "PYTHONPATH": {}, "NODE_PATH": {},
		"NPM_CONFIG_CACHE": {}, "PNPM_HOME": {}, "BUN_INSTALL": {}, "GEM_HOME": {}, "RBENV_ROOT": {},
		"HOMEBREW_PREFIX": {}, "HOMEBREW_CELLAR": {}, "HOMEBREW_REPOSITORY": {},
		"OLLAMA_HOST": {}, "CI": {}, "VIBE_SANDBOX_TMPDIR": {},
		"SYSTEMROOT": {}, "SYSTEMDRIVE": {}, "WINDIR": {}, "COMSPEC": {}, "PATHEXT": {},
		"USERPROFILE": {}, "LOCALAPPDATA": {}, "APPDATA": {}, "PROGRAMDATA": {},
		"PROGRAMFILES": {}, "PROGRAMFILES(X86)": {}, "PUBLIC": {}, "ALLUSERSPROFILE": {},
		"COMMONPROGRAMFILES": {}, "COMMONPROGRAMFILES(X86)": {}, "HOMEDRIVE": {}, "HOMEPATH": {},
		"OS": {}, "NUMBER_OF_PROCESSORS": {}, "PROCESSOR_ARCHITECTURE": {},
	}
	for _, name := range extra {
		if trimmed := strings.ToUpper(strings.TrimSpace(name)); trimmed != "" {
			allow[trimmed] = struct{}{}
		}
	}

	env := os.Environ()
	out := make([]string, 0, len(env))
	hasPath := false
	for _, item := range env {
		key, value, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		if _, ok := allow[upper]; ok || strings.HasPrefix(upper, "LC_") {
			if upper == "PATH" {
				hasPath = true
			}
			out = append(out, key+"="+value)
		}
	}
	if !hasPath {
		out = append(out, "PATH="+os.Getenv("PATH"))
	}
	return out
}

func IsBackgroundCommand(cmd string) bool {
	for _, pattern := range backgroundPatterns {
		if pattern.MatchString(cmd) {
			return true
		}
	}
	return false
}

func IsDangerousCommand(cmd string) (bool, string) {
	for _, pattern := range dangerousPatterns {
		if pattern.pattern.MatchString(cmd) {
			return true, pattern.reason
		}
	}
	return false, ""
}

func IsProtectedWrite(cmd string) bool {
	lower := strings.ToLower(cmd)
	if !(strings.Contains(lower, "permissions.json") || strings.Contains(lower, ".vibe-coder.json") || strings.Contains(lower, "config.json") || strings.Contains(lower, "vibe-coder.env")) {
		return false
	}
	for _, indicator := range protectedWriteIndicators {
		if strings.Contains(lower, indicator) {
			return true
		}
	}
	return false
}

func IsProtectedPath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return true
	}
	expanded := path
	if strings.HasPrefix(path, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			expanded = filepath.Join(home, strings.TrimPrefix(path, "~"))
		}
	}
	resolved, err := filepath.EvalSymlinks(expanded)
	if err == nil && resolved != "" {
		expanded = resolved
	}
	clean := filepath.Clean(expanded)
	// Compare in slash form so forward-slash paths (common in Go, shells,
	// and model output) match on Windows, where Separator is backslash.
	slashed := filepath.ToSlash(clean)
	lower := strings.ToLower(slashed)

	if strings.HasPrefix(slashed, "/proc/") || strings.HasPrefix(slashed, "/sys/") ||
		(strings.HasPrefix(slashed, "/dev/") && !strings.HasPrefix(slashed, "/dev/shm/")) {
		return true
	}
	if slashed == "/etc/shadow" || slashed == "/etc/sudoers" {
		return true
	}

	if strings.Contains(lower, ".ssh/id_") || strings.Contains(lower, ".ssh/authorized_keys") || strings.Contains(lower, ".ssh/config") {
		return true
	}
	if strings.Contains(lower, "vibe-coder.env") {
		return true
	}
	if strings.Contains(lower, ".git/hooks") || strings.Contains(lower, ".git/config") {
		return true
	}
	if strings.Contains(lower, ".aws/credentials") {
		return true
	}
	if strings.Contains(lower, ".config/gcloud/") {
		return true
	}
	if strings.Contains(lower, ".kube/config") {
		return true
	}

	if runtime.GOOS == "windows" {
		if strings.Contains(lower, `c:/windows/system32/config/`) {
			return true
		}
		appData := strings.ToLower(filepath.ToSlash(os.Getenv("APPDATA")))
		if appData != "" && strings.HasPrefix(lower, strings.TrimSuffix(appData, "/")+`/microsoft/crypto/`) {
			return true
		}
	}
	return false
}
