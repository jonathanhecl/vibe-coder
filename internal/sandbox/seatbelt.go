package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// BuildSeatbeltProfile generates a macOS Seatbelt (SBPL) profile enforcing the
// provided Policy. Seatbelt evaluates rules with last-match-wins precedence, so
// broad denials precede targeted allows, and targeted protections follow them.
func BuildSeatbeltProfile(policy Policy) (string, error) {
	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(allow default)\n")
	b.WriteString("(deny file-write*)\n")
	b.WriteString(`(allow file-write* (literal "/dev/null") (literal "/dev/zero") (literal "/dev/tty") (literal "/dev/dtracehelper") (regex #"^/dev/fd/") (regex #"^/dev/tty"))`)
	b.WriteByte('\n')

	writable := writableRoots(policy)
	if len(writable) > 0 {
		clauses := make([]string, 0, len(writable))
		for _, root := range writable {
			lit, err := quoteSBPL(root)
			if err != nil {
				return "", err
			}
			clauses = append(clauses, fmt.Sprintf("(subpath %s)", lit))
		}
		fmt.Fprintf(&b, "(allow file-write* %s)\n", strings.Join(clauses, " "))
	}

	wsCanon := resolveCanonicalPath(policy.Workspace)
	if wsCanon != "" {
		hooksLit, err := quoteSBPL(filepath.Join(wsCanon, ".git", "hooks"))
		if err != nil {
			return "", err
		}
		envLit, err := quoteSBPL(filepath.Join(wsCanon, "vibe-coder.env"))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "(deny file-write* (subpath %s) (literal %s))\n", hooksLit, envLit)
	}

	seenDeny := map[string]struct{}{}
	var denyClauses []string
	for _, raw := range effectiveDenyReadPaths(policy) {
		canon := resolveCanonicalPath(raw)
		if canon == "" {
			continue
		}
		if _, dup := seenDeny[canon]; dup {
			continue
		}
		// Never block the workspace or an ancestor of the workspace.
		if wsCanon != "" && isSameOrSubpath(wsCanon, canon) {
			continue
		}
		seenDeny[canon] = struct{}{}
		lit, err := quoteSBPL(canon)
		if err != nil {
			return "", err
		}
		if info, err := os.Stat(canon); err == nil && !info.IsDir() {
			denyClauses = append(denyClauses, fmt.Sprintf("(literal %s)", lit))
		} else {
			denyClauses = append(denyClauses, fmt.Sprintf("(subpath %s)", lit))
		}
	}
	if len(denyClauses) > 0 {
		fmt.Fprintf(&b, "(deny file-read* %s)\n", strings.Join(denyClauses, " "))
	}

	if policy.DenyNetwork {
		b.WriteString("(deny network-outbound)\n")
		b.WriteString(`(allow network-outbound (remote ip "localhost:*") (remote unix-socket))`)
		b.WriteByte('\n')
	}

	return b.String(), nil
}

func quoteSBPL(path string) (string, error) {
	if strings.ContainsAny(path, "\x00\n\r") {
		return "", fmt.Errorf("sandbox path contains forbidden control character: %q", path)
	}
	escaped := strings.ReplaceAll(path, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`, nil
}
