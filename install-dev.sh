#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

# shell_rc_file returns the startup file of the login shell, so a PATH entry
# survives a restart. Empty when the shell is unrecognized.
shell_rc_file() {
  local shell_name
  shell_name="$(basename "${SHELL:-}")"
  case "$shell_name" in
    zsh) printf '%s\n' "${ZDOTDIR:-$HOME}/.zshrc" ;;
    bash)
      if [ "$(uname -s)" = "Darwin" ]; then
        printf '%s\n' "$HOME/.bash_profile"
      else
        printf '%s\n' "$HOME/.bashrc"
      fi
      ;;
    fish) printf '%s\n' "${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish" ;;
    *) printf '\n' ;;
  esac
}

# go_bin_dir is where `go install` drops the binary: GOBIN, else GOPATH/bin.
go_bin_dir() {
  local dir gopath
  dir="$(go env GOBIN 2>/dev/null || true)"
  if [ -z "$dir" ]; then
    gopath="$(go env GOPATH 2>/dev/null || true)"
    if [ -n "$gopath" ]; then
      dir="${gopath%%:*}/bin"
    fi
  fi
  printf '%s\n' "${dir%/}"
}

# register_path makes `vibe` resolvable from any directory, now and after a
# restart. Set VIBE_NO_PATH=1 to keep the script from touching shell files.
register_path() {
  local bin_dir="$1"
  local marker_start="# >>> vibe-coder dev install"
  local marker_end="# <<< vibe-coder dev install"
  local rc_file shell_name

  if [ "${VIBE_NO_PATH:-0}" = "1" ]; then
    echo "[INFO] VIBE_NO_PATH=1, leaving PATH untouched"
    return 0
  fi

  shell_name="$(basename "${SHELL:-}")"
  case ":$PATH:" in
    *":$bin_dir:"*) echo "[OK] ${bin_dir} is already on PATH" ;;
    *)
      rc_file="$(shell_rc_file)"
      if [ -z "$rc_file" ]; then
        echo "[WARN] Unrecognized shell (${SHELL:-unknown}). Add this to PATH yourself:"
        echo "       export PATH=\"${bin_dir}:\$PATH\""
        return 0
      fi
      mkdir -p "$(dirname "$rc_file")"
      if grep -qsF "$marker_start" "$rc_file"; then
        echo "[OK] ${bin_dir} is already registered in ${rc_file}"
      else
        if [ "$shell_name" = "fish" ]; then
          printf '\n%s\nfish_add_path "%s"\n%s\n' "$marker_start" "$bin_dir" "$marker_end" >>"$rc_file"
        else
          printf '\n%s\nexport PATH="%s:$PATH"\n%s\n' "$marker_start" "$bin_dir" "$marker_end" >>"$rc_file"
        fi
        echo "[OK] Added ${bin_dir} to PATH in ${rc_file}"
      fi
      echo "     Open a new terminal to use 'vibe', or source ${rc_file} now."
      ;;
  esac

  local found
  found="$(command -v vibe 2>/dev/null || true)"
  if [ -n "$found" ] && [ "$found" != "${bin_dir}/vibe" ]; then
    echo "[WARN] ${found} comes first on PATH; remove it so the fresh build wins."
  fi
}

base_version="dev"
short_sha="nogit"
dirty_suffix=""
build_timestamp="$(date -u +%Y%m%d.%H%M)"

if command -v git >/dev/null 2>&1 && git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  if tag="$(git describe --tags --abbrev=0 --match 'v[0-9]*' 2>/dev/null)"; then
    base_version="$tag"
  fi

  if sha="$(git rev-parse --short HEAD 2>/dev/null)"; then
    short_sha="$sha"
  fi

  if ! git diff --quiet --ignore-submodules HEAD -- 2>/dev/null; then
    dirty_suffix=".dirty"
  fi
fi

version="${base_version}+${build_timestamp}.sha${short_sha}${dirty_suffix}"
ldflags="-X github.com/jonathanhecl/vibe-coder/internal/version.Value=${version}"

echo "[INFO] Installing vibe ${version}"
go install -ldflags "$ldflags" ./cmd/vibe

bin_dir="$(go_bin_dir)"
if [ -n "$bin_dir" ]; then
  register_path "$bin_dir"
fi

echo "[OK] Installed vibe"
