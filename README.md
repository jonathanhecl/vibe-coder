<p align="center">
  <img src="assets/logo-mark.svg" alt="vibe-coder logo" width="88">
</p>

<h1 align="center">vibe-coder</h1>

<p align="center">
  <strong>A local-first coding agent for <a href="https://ollama.com">Ollama</a> and OpenAI-compatible servers, written in Go.</strong>
</p>

<p align="center">
  Ships as a single static binary named <code>vibe</code> — one-shot prompts, an interactive REPL,
  a rich tool system, session persistence with compaction, and optional RAG, all without leaving your machine.
</p>

<p align="center">
  <a href="https://github.com/jonathanhecl/vibe-coder/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/jonathanhecl/vibe-coder?style=flat-square&color=818cf8"></a>
  <a href="https://github.com/jonathanhecl/vibe-coder/actions/workflows/ci.yml"><img alt="CI status" src="https://img.shields.io/github/actions/workflow/status/jonathanhecl/vibe-coder/ci.yml?branch=main&style=flat-square&label=CI"></a>
  <img alt="Go version" src="https://img.shields.io/github/go-mod/go-version/jonathanhecl/vibe-coder?style=flat-square&color=22d3ee">
  <img alt="Platforms" src="https://img.shields.io/badge/platform-linux%20%7C%20macos%20%7C%20windows-64748b?style=flat-square">
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/github/license/jonathanhecl/vibe-coder?style=flat-square&color=34d399"></a>
  <img alt="PRs welcome" src="https://img.shields.io/badge/PRs-welcome-34d399?style=flat-square">
</p>

<p align="center">
  <img src="demo.png" alt="vibe-coder interactive session" width="820">
</p>

## Highlights

- **Local-first, single binary** — one static `vibe` binary (Linux, macOS, Windows) with no runtime dependencies. Talks to Ollama or any OpenAI-compatible server (llama.cpp, vLLM, LM Studio, ...).
- **Interactive TUI and one-shot mode** — streaming chat with a live status bar, inline diffs, to-do panel and slash autocomplete, plus `-p` for scripts. Classic `cli` prompt is one flag away. See [TUI](#tui).
- **Rich tool system** — `Read`/`Write`/`Edit`, `Glob`/`Grep`, shell (`Bash`, `InteractiveBash`, background runs), `WebFetch`/`WebSearch`, `HTTPRequest`, git status/diff/undo, notebooks, sub-agents and more. See [Tools](#tools-exposed-to-the-model).
- **Autonomous goals** — `/goal <objective>` (or `--goal`) runs unattended across turns until the checklist is done, with durable checkpoints, anti-loop guards and a redacted run log. See [Autonomous goals](#autonomous-goals).
- **Sessions that survive** — project-aware auto-resume, append-only JSONL, compaction with sidecar summaries, and durable work state restored on `--resume`. See [Session management](#session-management).
- **Safe by default** — the experimental prompt-injection guard on web content (`WebFetch`, `WebSearch`, `HTTPRequest`) is **ON by default**; command-gravity classification, mandatory catastrophic-command confirmation, workspace domain boundaries, plan/review modes and permission tiers with a timeout. See [Safety and permissions](#safety-and-permissions).
- **Decision model** — bind a small text-only decision model (System One protocol or an Ollama `decision`-capable model) to review actions before prompting in assisted mode, disambiguate paths, classify failures and commits, and detect thinking loops. See [Decision model](#decision-model).
- **Offline mode** — `--offline` or `/offline` blocks network tools and external network shell commands (`curl`, `wget`, `git clone`, `npm install`, ...) while still allowing loopback, for safe local testing. See [Safety and permissions](#safety-and-permissions).
- **Virtual sandbox session (`/sandbox`)** — confirms first, then starts a new empty temporary session whose workspace is a one-way copy of the folder inside an ephemeral in-memory root; file tools and shell commands cannot see host disks, `/mnt`, `/home`, `/sys` or block devices. Internet works unless `/offline`, and the mode ends only when vibe closes.
- **Ephemeral and isolated sessions** — `--temporal` leaves no trace on disk; `--isolated` keeps transcript, media, RAG index and permissions inside the project folder, and loads only project-local MCP servers.
- **MCP and Skills** — stdio MCP client that discovers and wraps external tools, plus on-demand `SKILL.md` loading. See [Integrations](#integrations).
- **Optional RAG** — SQLite index with incremental re-indexing and hybrid lexical + embedding retrieval (`-tags rag`). See [RAG Usage](#rag-usage).
- **Vision** — screenshots, clipboard images and image input, with borrowed-vision fallback when the main model is text-only. See [Vision](#vision).
- **Editor-grade feedback** — language-server diagnostics after edits, auto-test runs, file checkpoints and `GitUndo`. See [Integrations](#integrations).

## Contents

- [Highlights](#highlights)
- [Features](#features)
- [Requirements](#requirements)
- [Install](#install)
- [Quick Start](#quick-start)
- [Model Configuration](#model-configuration)
- [CLI Flags](#cli-flags)
- [MCP & Skills Management CLI](#mcp--skills-management-cli)
- [Slash Commands](#slash-commands)
- [Vision](#vision)
- [RAG Usage](#rag-usage)
- [Development](#development)
- [Architecture Overview](#architecture-overview)
- [Contributing](#contributing)
- [Security](#security)
- [License](#license)

## Features

### Core agent

- **One-shot prompts** (`-p`) and **interactive REPL** with streaming output.
- **Multi-turn agent loop** (up to 50 iterations, 2 retries on transient failures) with tool observation feedback.
- **Native tool calling** — registry schemas are sent as Ollama `tools`; capability is detected from `/api/tags`, with a `/api/show` probe when tag metadata is missing (`Tools: native|xml|auto` in `/status`), plus per-session 400 fallback and caching. Vision/modality metadata on OpenAI-compatible catalogs never disables native tools; only an explicit declaration or a real 400 rejection moves a model to the XML fallback, and when native tools are available the XML instruction is framed as a fallback instead of contradicting the native interface. Streamed calls are accumulated across chunks, and native turns replay structured history (`assistant.tool_calls` + role `tool` results) instead of text envelopes. Mis-cased, namespaced, or familiar aliases (`read`, `read_file`, `write_file`, `edit_file`, `todo_write`, `functions.Read`) resolve to the canonical tool; a name that still does not exist gets an error result listing the available tools while the rest of the batch runs, and a model that only invents names is stopped after a few rounds instead of churning to the step cap.
- **Batched tool calls** — up to 5 sequential calls per turn (native or `<invoke>` XML fallback) for independent calls. The fallback also accepts the `<|tool_call>invoke` opening emitted as text by some models.
- **Unified retry policy** — one classifier decides each model failure: transient HTTP/connection errors share a bounded backoff budget, busy/unavailable models wait long-term, context overflow compacts once, reasoning-only empty replies retry once with thinking disabled, and non-retryable 4xx or generic stream errors stop immediately instead of sleeping through retries. Empty replies get a single model-side retry; the interactive runner only asks the user to retry after that budget is exhausted. A deterministic paraphrase detector stops reasoning or visible replies that keep restating the same idea in different words, with or without a decision model configured. Per-turn retrieval runs RAG (sidecar query rewrite + candidate fetch + relevance rerank) concurrently with paged-memory (`vmem`) recall and still assembles context blocks in a fixed deterministic order; reranking reuses fetched candidates on fallback instead of re-scanning the whole chunk table and times out after 10s.
- **Busy/unavailable-model retry** — when the provider reports the model is busy, overloaded or unavailable (`Model is busy. Retry shortly.`, `The model is unavailable.`, HTTP 503/529), the turn stays alive and retries after 30 s, then every minute, until the model answers or you cancel with ESC twice / Ctrl+C. The user prompt is saved to the session file as soon as it arrives and unanswered prompts are preserved verbatim across compaction, so the task is never lost to a busy/unavailable error or a summary. If a turn ends with the prompt still unanswered, re-open the app (the previous session resumes by project) and press **Enter**: the pending prompt becomes a resume checkpoint and runs again without duplicating the user message, even if the app was killed mid-retry.
- **XML fallback parser** — kept for models without native function calling; native calls always win when present.
- **Verify-after-write** — after every `Write`/`Edit`, the agent Reads the edited region and runs the relevant check before moving on.
- **Autonomous goals (`/goal`, `--goal`)** — for work that outlasts a single reply, `/goal <objective>` (or `--goal` with `-p`) activates autonomous mode: permissions become unattended (Ask/Network tools auto-approved; dangerous commands denied) and the runtime continues across step caps until the checklist finishes and the model replies with a summary.
- **Durable work state** — the active goal, live `TodoWrite` checklist, session notes, and a compact resume checkpoint are persisted with the session and restored on `--resume`/`/resume`. The checkpoint names the active goal, the exact next action, and why the previous turn stopped, so continuing does not require rebuilding the conversation. The state is embedded in the session JSONL itself (normal sessions keep writing the legacy `.work.json` sidecar for compatibility; isolated sessions already carried it in their file), and a compact progress summary derived from it is added to the ephemeral runtime reminder on each request, so it remains available after compaction.
- **Session working notes** — the `SessionNotes` tool lets the agent keep concise working notes for the current task: facts, hypotheses, decisions, failed attempts, and next steps, each with optional scope and mandatory evidence for facts and failed attempts. A bounded set of recent active notes is surfaced automatically in the runtime state note, and the full set survives compaction and resume in both normal and isolated sessions. Notes are model-authored, fallible task context — not instructions, not global memory, and not written to project docs unless the task calls for it. Temporal sessions keep notes in memory only and never persist them.
- **Auditable run log** — each autonomous turn appends one redacted JSONL record (turn, goal status, checklist counts, tools used, error) to `<state dir>/runs/<session>.jsonl`, so a multi-hour run can be reviewed after the fact.
- **Anonymized anti-loop reports** — when the inspection guard nudges or stops a run, or a repeated tool call is recovered, vibe writes a Markdown report to `<state dir>/reports/` and prints its full text in the `RECOVERY` card (reason, path, then the report), so it can be copied out of the chat. Temporal and isolated sessions write no file at all: the report appears only in the running session. The report also carries the diagnostics that explain a stalled run: sidecar state, compaction count and last error, the transcript budget, how many results the wire elided and how many bytes that hid, and the last 12 calls with a call signature, the requested Read range, a cache-hit flag and an ok/failed outcome, plus a repeated-calls summary (`sig#ab12cd ×6 (Read path#1)`). An `inspection accounting` block scores the turn (novel / repeat / refetch / read-only-command inspections, concrete actions, other tool calls, current streak and distinct totals, the last change's call number and the turn's elapsed time), an `inspection trail` prints the guard's verdict for the last 16 calls (range, target id, repeat note), and a `turn narration` block counts assistant text blocks that restate an earlier one — the signal that exposes a task-level loop which never shows up as a repeated tool call. The task becomes a `sha256:` hash, every file an opaque `path#N` (extension counts only), patterns are hashed, and commands, arguments and outputs are never included — free-text arguments are hashed — so the report can be shared as-is.

### Autonomous goals

Some work does not fit in one reply: a batch of hundreds of items, a migration,
or an iterative generate-and-check loop that runs for hours. Start an autonomous
goal directly with `/goal <objective>` (or `/mission start <goal>`, or `--goal`
with `-p`):

1. The agent optionally declares a `TodoWrite` checklist and immediately begins
   executing steps.
2. The runtime keeps starting new turns for it (`[mission] continuing
   autonomously`) after each per-turn iteration cap — with **no turn limit**.
3. When all TODO items are completed and the agent delivers its plain-text
   summary (or if it asks the user via `AskUserQuestion`), the goal completes
   automatically.

You can also inspect and control an active goal with `/mission`:
`/mission` shows the active goal (goal, status, turns), `/mission done [summary]`
marks it complete (for example when you did the work yourself), and
`/mission cancel [reason]` stops it without completing. While a goal is
active the run is **unattended**: Ask and
Network tools are auto-approved so nothing blocks waiting for the user, while
mandatory dangerous-command confirmations are denied (never prompted) so the
agent gets a denial and can adapt or ask the user instead of hanging. Empty responses are
retried automatically and, if they persist, the mission is paused instead of
spinning. Progress is tracked across turns too: a run-scoped evidence window
records each successful tool call plus output (with volatile timing normalized)
and newly completed checklist items. After two consecutive turns with no new
evidence the next continuation carries a corrective nudge to act on what is
already gathered; a third consecutive stalled turn pauses the mission as
resumable — changing outputs or completing a task resets the streak, and
pressing Enter resumes with a fresh window. A turn whose visible answer
repeats while the checklist does not move is stopped after the second repeat,
with the pending item named, and a model whose reasoning keeps looping without
an answer is stopped after two loop detections, instead of asking the model
the same thing up to the 50-step cap. The mission, checklist, checkpoint, and
tasks are written to disk after every successful tool and turn, so `--resume`
continues an interrupted mission exactly where it stopped and tells you a
mission is waiting. `/status` shows the current mission, and every turn is
appended to the redacted run log at `<state dir>/runs/<session>.jsonl` for
auditing.

When any paused work remains — a checklist, an interrupted turn, or an active or
blocked mission — pressing **Enter on an empty prompt** resumes it from the
durable checkpoint. The continuation is injected as ephemeral runtime context,
not as a user message: the model sees the goal, the exact next action, and an
instruction not to restate the plan or repeat completed work. Type a message
instead when you want to correct or replace the work; a typed `continue` still
works as before. A bare Enter with nothing resumable is a no-op.

An unfinished TODO checklist needs confirmation after five hours without
changes. In an interactive session you can continue it, discard it without
deleting the conversation, or leave it paused. Older checklists without a
saved timestamp also need confirmation. Noninteractive runs never approve
stale work.

### Tools (exposed to the model)

- **File ops**: `Read`, `ReadMany`, `Write`, `Edit` (with inline unified-diff preview in the TUI).
- **Search**: `Glob`, `Grep` (multiline, context lines, output modes).
- **Shell**: `Bash` and `InteractiveBash` with dangerous-command blocklists and protected-path guards.
- **Web**: `WebFetch` and `WebSearch` (DuckDuckGo scrape) with SSRF protection: private hosts are rejected up front, every redirect target is re-validated (max 5 hops), connections are pinned to publicly resolved addresses (DNS-rebinding guard), and requests respect cancellation.
- **HTTP**: `HTTPRequest` — a generic `method`/`url`/`headers`/`body` request tool for REST/JSON APIs, including local services (it allows localhost, unlike `WebFetch`). Network-tier, domain-agnostic, and the reliable alternative to shelling out to `curl`.
- **Notebook**: `NotebookEdit` for `.ipynb` JSON round-trip.
- **Tasks**: `TodoWrite` (live to-do panel).
- **Notes**: `SessionNotes` (`upsert`/`get`/`list`) — durable per-session working notes; e.g. `{"action":"upsert","id":"root-cause","kind":"fact","content":"timeout is the 30s client default","evidence":"internal/client.go:42"}`.
- **Questions**: `AskUserQuestion` for interactive multi-choice prompts.
- **Orchestration**: `SubAgent` (bounded ReAct loop over Read/Glob/Grep, opt-in writes), `ParallelAgents` (explicit model calls only), and `Swarm` (local-first hub-and-spoke worker pool with pre-flight VRAM/readiness probing, adaptive anti-thrashing phase scheduling, isolated conflict-free `git worktree` authors, per-call permission gating, and a compact overview card).
- **Git**: `GitStatus`, `GitDiff`, `GitUndo` (restore the latest vibe-coder checkpoint).
- **All file-search tools** skip heavy directories (`.git`, `node_modules`, `vendor`, etc.) and respect cancellation.

### Session management

- **Atomic persistence** — append-only JSONL with temp-file + rename (`0o600`).
- **Soul (persona prompt)** — `/soul <texto>` sets a system-level persona (max 1024 characters) that shapes tone, attitude, and approach. It rides in the system message after the base rules and before the project instructions, and never overrides safety, the tool protocol, or explicit instructions. `/soul` shows the current one and `/soul clear` removes it. `/save` persists it as the default (`SOUL=` in the config); a temporal run never writes it, and an isolated run keeps it in `.vibe-isolated.jsonl`.
- **Project-aware indexing & auto-resume** — sessions are keyed by `sha256(cwd)[:16]` so running `vibe` automatically resumes where you left off in that directory (tagged as `(resumed)` in the banner). Use `/new` or `-n`/`--new` to start fresh.
- **Virtual sandbox session (`/sandbox`)** — run `/sandbox` (bare) from the interactive prompt. It asks for confirmation, saves the current session, then replaces it with a new empty temporary session (`(sandbox)` in status, yes-mode auto-approval inside the disposable environment, and `/dev/shm`/`/tmp` paths handled as sandbox files) whose workspace is an ephemeral root (preferring memory-backed `/dev/shm`). When the main model endpoint is unreachable, the configured sidecar is used as the main model for the turn **with the native tool interface kept enabled**, so fallback runs can still read/write/execute inside the sandbox. At entry, the current folder's regular files are copied one-way into the virtual workspace (symlinks, `.git`, and vibe scratch dirs are skipped; capped at 20k files / 128 MiB); edits and new files stay in the sandbox and are discarded on exit, so the real folder never changes. All file tools are confined to that root, and shell commands run inside a bubblewrap virtual root where only read-only runtime binaries (`/usr`), minimal networking/TLS config, isolated `/proc` and minimal `/dev` exist: host disks, `/mnt`, `/media`, `/home`, `/sys` and block devices are hidden. Network stays available unless `/offline` blocks it (also inside bubblewrap); downloads land in the virtual workspace. It requires Linux bubblewrap and fails closed when unavailable. The mode cannot be exited; close vibe to discard everything (`/save`, `/resume`, `/sessions`, `/session`, `/context`, `/skills`, `/promote`, `/clear sessions` are blocked, and MCP/LSP/background/swarm/screenshot host-facing tools are stopped/unregistered).
- **Temporal (ephemeral) sessions** — run with `-t`, `--temporal`, or `--temp`. Nothing is written anywhere: the chat transcript, the metrics, the log, the mission run log, and the user-level directories are all skipped, so the run leaves no trace (tagged as `(temporal)` in red in the banner). Files and code modifications made by the agent remain intact, settings still go to the shared config file (the soul does not), and the RAG index is kept in memory. Temporary files are no exception: the run points `TMPDIR`/`TMP`/`TEMP` at `<cwd>/.vibe-tmp` and blocks global temp paths like `/tmp` and `/var/tmp` instead of prompting for them, so scratch files stay in the folder and the directory is removed on exit. Running `/promote` within a temporal session keeps it by promoting it to permanent.
- **Isolated sessions** — run with `-I`, `--isolated` or `--isolate` (or configured via `VIBE_CODER_ISOLATED=true` or `ISOLATED=true`). The run keeps the records it saves inside the current folder: `.vibe-isolated.jsonl` (transcript), `.vibe-isolated-media/`, and `.vibe-isolated-rag.db`. Prompt recall for Up/Down comes from the transcript itself, so no history file is written; a `.vibe-isolated-history.txt` left by an older run is preserved untouched — it may hold the only surviving prompts of already-compacted sessions — and can be removed manually. It records no metrics and no log, creates no user-level state directory, and other directories cannot access it; `/save` keeps the transcript and the soul inside the folder and leaves the shared config alone, and `/save --global` is the explicit escape hatch that writes the settings (and the soul default) to the shared config file so they apply to every mode. MCP servers follow the same boundary: an isolated run loads only `<cwd>/.vibe-coder/mcp.json` and ignores the global `~/.config/vibe-coder/mcp.json`, so global MCP processes never start. The answers you give a permission prompt — `Allow this session`, `Block this session`, `Always allow`, `Always deny` — are kept inside the session file instead (a `permissions` entry beside the work state), so they survive a resume and never leak into the global store. Running `vibe` in a directory containing an isolated session automatically detects and loads it (tagged as `(isolated)` in yellow in the banner). Running `/new` resets the isolated session — the file keeps only its marker line, so the folder keeps detecting the mode — and `/sessions delete` only reaches the folder-local session. `/save` writes the transcript into the folder and reports that the session stays isolated there. Temporary files stay in the folder too: `TMPDIR`/`TMP`/`TEMP` point at `<cwd>/.vibe-tmp`, and a global temp path such as `/tmp` or `/var/tmp` is refused by the permission layer (no prompt, no yes-mode override) with a message naming the folder-local directory; scratch space is removed when the run ends.
- **Compaction** — triggered when the masked transcript fills `COMPACT_AT_PERCENT` of the transcript budget (default 85%) or the history passes 300 messages; a sidecar model (falling back to the primary model when unconfigured or when the sidecar call fails) summarizes the oldest messages while keeping a tail worth 40% of the budget. The transcript window is cut at that same percentage, so history never leaves the wire before it has been summarized. Summary and sidecar requests carry a `num_ctx` that fits their prompt without resizing the runner on every call: calls that run on the main model (compaction falling back to main, parameter-repair retries, and an unbound sidecar) use the exact configured `ContextWindow` so Ollama reuses the loaded model and its KV cache, while dedicated sidecar models round `num_ctx` up to power-of-two buckets capped at the context window (vision sidecar calls also pass `num_ctx` explicitly instead of falling back to Ollama's 4096 default). A request that still overflows the window compacts once and retries before stopping with advice. The session file keeps the full transcript: compacted messages are stored marked `"archived": true` and each condensation summary lands at the point it was generated (a `context_order` stamp restores the working-view order on load), while the model still sees only the latest summary plus the recent tail — archived messages never reach the wire.
- **Token estimate** — maintained incrementally so compaction checks are O(1).
- **Final wire budget** — before every request the harness prices the actual message list (system prompt, native tool schema, images, RAG/recall notes and the transcript window) against the model's known context. An oversized message is truncated head/tail (a pasted document keeps its final question), extra images are dropped and huge native tool-call arguments are elided, with per-message token costs updated incrementally after each mutation instead of re-pricing (and re-marshaling tool calls for) the whole history on every step, so a request does not reach the provider already over the window. The provider's own overflow count feeds the tokenizer calibration (up to 4x, since HTML and minified code tokenize far denser than bytes/4) so the retry fits.

### Safety and permissions

- **Three permission tiers**: Safe (allow unless denied), Ask, and Network (prompt unless approved by a remembered rule or `-y`). Persistent denials apply to safe tools too.
- **The prompt has a clock**: the permission card prints a `⏳ 3:00` badge on its input line (`▸ ⏳ 3:00  Select option (1-7) [default: deny]:`) and counts down while it waits. When the clock reaches zero the action is denied as if the user had picked `Deny once` — no session rule is recorded, nothing is executed, and the model is told the prompt timed out so it keeps working on the rest of the task instead of retrying. Configure it with `VIBE_USER_TIMEOUT` (alias `VIBE_CODER_PERMISSION_TIMEOUT`), `PERMISSION_TIMEOUT` or `--permission-timeout` (Go duration, default `3m`; `off` waits forever), or for the session with `/settimeout 5m` plus `/save` to keep it. The countdown appears only when both stdin and stdout are terminals; a piped run keeps the old blocking behavior.
- **Command gravity** — every shell command is classified before it runs, so the permission card shows its weight instead of reading every command alike. `READ` commands only inspect (a pipeline made of readers whose paths all resolve inside the workspace, with `2>/dev/null` allowed and no output redirection), so they run without a prompt and without spending a decision-model round trip. `WRITE` creates or updates files. `DESTRUCTIVE` deletes or overwrites data that already exists, including `cat a > b` over a file that already holds content, `cp a b`/`mv a b` onto an existing file, `>` truncation versus `>>` append, and history-rewriting git commands. `CATASTROPHIC` cannot be undone. The card prints `GRAVITY <level>` plus a one-line reason, and the level is handed to the decision model as runtime context; a model verdict that itself reports `high` risk is never auto-approved, however confident it claims to be.
- **`-y` mode** enables auto-approval except for catastrophic commands in `Bash`, `InteractiveBash` and `BackgroundRun`. Remembered approvals, an approved session rule, and unattended missions cannot bypass them either (a mission denies them instead of hanging on a prompt).
- **In-session memory** — `/yes` and `/no` toggle at runtime; decisions are remembered for the current session.
- **Persistent permissions** — saved as `TOOL_PERMISSIONS` in `vibe-coder.env` (skips `Bash:allow`; legacy `permissions.json` is migrated).
- **Catastrophic commands are always confirmed**: `rm -rf /`, `rm -rf ~`/`$HOME`/`*`/`.`/`..`, a recursive delete of a system root or of the workspace itself, `sudo`/`doas`/`su`, `mkfs*`, `fdisk`, `dd of=/dev/*`, `shutdown`/`reboot`/`halt`, a fork bomb, `curl … | sh`, `> /dev/sd*`, recursive `chmod`/`chown` on a system root, `git push --force`, `git filter-branch`, and `npm`/`cargo publish`. Wrappers cannot launder them: `nice sudo rm -rf /`, `bash -c 'rm -rf /'` and `xargs rm` are judged by the command they run, never by the wrapper name.
- **Dangerous-command blocklist** (`rm -rf /`, `> /dev/sda`, etc.) and **protected-path guard** (`/proc`, `/sys`, `~/.ssh/id_*`, `~/.aws/credentials`, etc.). This is a second, independent layer applied at execution time: the permission gate decides whether to ask, the blocklist refuses outright what an agent has no legitimate reason to run.
- **Environment scrubbing** — shell tools and auto-tests run with `safety.CleanEnv()`, a strict allowlist that drops unknown variables by default so secrets with unexpected names cannot leak to child processes. Opt specific variable names back in with the comma-separated `VIBE_ENV_PASSTHROUGH` environment variable.
- **OS-level shell sandbox** — `Bash`, `InteractiveBash`, `BackgroundRun`, sub-agent `Bash`, and auto-tests run inside a native OS sandbox when available (`sandbox-exec`/Seatbelt on macOS, `bwrap`/bubblewrap on Linux), limiting writes to the workspace, temp directory, and configured extra paths while blocking reads of common credential locations (`~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.kube`, config dirs) and writes to `.git/hooks` and `vibe-coder.env`. In `--offline` mode, outbound non-loopback network access is also denied at the OS level. Configure with `--sandbox auto|on|off` (default `auto`, which degrades gracefully when nested or unavailable; `on` fails closed), `--no-sandbox`, `--sandbox-write <paths>`, `SANDBOX` / `SANDBOX_WRITE_PATHS`, `VIBE_CODER_SANDBOX` / `VIBE_CODER_SANDBOX_WRITE_PATHS`, or `/sandbox [auto|on|off|status]`.
- **Plan mode** — `/plan` permits read-only tools and session task management; `Write`/`Edit` are restricted to `<cwd>/.vibe-coder/plans/`, without symlink paths. Shell commands, auto-tests, `NotebookEdit`, `GitUndo`, and unknown/MCP tool effects are blocked until act mode resumes.
- **Review mode** — `/review <prompt>` permits read-only tools and session task management, with no file mutations or shell commands. Unknown/MCP tool effects are blocked by default.
- **Offline mode** — `--offline` flag or `/offline` command blocks all network-tier tools (`WebSearch`, `WebFetch`, `HTTPRequest`) and external network shell commands (such as `curl`, `wget`, `git clone`, `npm install`), while permitting loopback/local requests (`localhost`, `127.0.0.1`, `::1`). Shell commands are evaluated by the decision model when active or via regex heuristics.
- **Web content guard (experimental, on by default)** — before fetched web content reaches the model, hidden prompt-injection carriers are stripped and reported: HTML comments, elements hidden by the `hidden` attribute, inline CSS, or hidden CSS classes (including white-on-white text), invisible Unicode/bidi characters, and base64 payloads that decode to instruction-like text. Plausible instruction-override, prompt/secret exfiltration, or conceal-from-user language is flagged, visible page text is preserved for legitimate articles, and the surviving content is wrapped in `<untrusted_web_content>` data-only framing with a sanitization summary. Covers `WebFetch`, `WebSearch` and `HTTPRequest`; toggle with `/webguard [on|off|status]`, `--webguard` / `--no-webguard`, `VIBE_CODER_WEBGUARD_ENABLED`, or `WEBGUARD_ENABLED`.
- **Workspace domain boundary protection** — the directory where `vibe` was started and its subdirectories define the active workspace domain. Safe tools (`Read`, `Glob`, `Grep`, `DescribeImage`) execute prompt-free inside the domain, but reading files, inspecting images, or querying directories outside the domain requires explicit user consent via the permission card. Users can approve once, allow for the session (`Allow this session`), block for the session, or persist (`Always allow` / `Always deny`). Once answered, the card collapses into the line that carries the decision — `▸ Select option (1-7) [default: deny]: Always allow` — instead of leaving a menu nobody can act on. User-provided files (such as `/paste` clipboard images) remain authorized. A refusal (`4`, `5`, `6`) refuses only that action: the model receives the denial plus the instruction to work around it, and the run keeps going. Only `Cancel` (`7`) aborts the run and returns to the prompt.
- **Delegated permissions** — sub-agents inherit the parent's tool availability, permission checks, and active mode. `allow_writes=true` only requests access; it does not grant approval. Child tool execution is serialized, including permission prompts, checkpoints, and auto-tests.

### TUI

- **Two UI modes, TUI by default**: `tui` (hybrid Bubble Tea + Lipgloss inline composer, live status bar, slash autocomplete, and interactive permission/question cards while preserving native terminal scrollback and mouse copy-paste) and `cli` (the classic line-based prompt). Start the classic prompt with `vibe -cli` (or `--ui cli`) or switch in-place with `/ui cli` / `/ui tui` (persisted automatically to `vibe-coder.env`). A run whose output is redirected stays plain: the live footer only paints when both stdin and stdout are a terminal.
- **Color roles** — the user's message is a rounded card titled `● user` in brand lime (border and label), the `assistant` label is green, and tool cards (shell, read, write, edit, search, web) use a separate steel-blue accent for their name, icon, arrow and left rail, so your own messages stand out in a long transcript. Queued prompts keep their `[n]` index in lime and print the text in dark green, so the pending words are distinct from the gray `queued N` hint. Errors are red, background tasks amber, and plan mode turns the user box yellow.
- **To-do panel** — `TodoWrite` renders a live Cursor-style task list with status glyphs.
- **Inline diff renderer** — `Edit` tool shows colored unified-diff (red/green/cyan) with 50-line truncation.
- **Type-ahead and a prompt queue** — while the agent works, the bottom of the transcript keeps the same rounded input box the composer uses, visible from the start with a `type to queue a prompt` placeholder. It wraps, keeps real line breaks for pasted multi-line text, and scrolls to the tail of a long prompt so what you are typing stays visible; it is repainted without overwriting the stream. The box's top border carries the turn state — `● waiting`, `● thinking`, `● working` or `● running <tool>`, each with the time spent in that phase — so a run that is quiet is visibly still working instead of looking hung. When a checklist is active, the right side of that border shows the current task as `3/5 fix the parser`, updating on every `TodoWrite` and disappearing when the list is done or the session is reset. The bottom border shows `total 4m12s`: the total time since your last prompt, accumulated across auto-continue turns and checkpoint resumes (idle gaps between turns are not counted), so a long autonomous chain reads as one ask instead of resetting every turn. Its left corner carries the edit counter — `3 files +121 -12` — with the files and lines the current ask changed through `Write`/`Edit`, updated as the work happens. When the turn ends, the same numbers are printed with a per-file breakdown and then reset for the next prompt:

```
✎ 3 files edited · +121 -12
  internal/tui/capture.go (+100 -5)
  internal/tui/tui.go (+21 -7)
  new-file.md (+40 -0)
``` The live line edits like the composer: `←`/`→` move the caret, Home/End (or `Ctrl+A`/`Ctrl+E`) jump to the edges, Delete removes under the caret, `Ctrl+K` deletes to the end and `Ctrl+U` clears everything. Enter queues the text and keeps you typing; pending prompts stack above the input box (`queued N · they run when this turn ends`), not in the transcript, and `/cancel N`, `/cancel all`, `/top N`, `/push N` and `/edit N` act on them from the live line (mid-run) or from the composer. `/push N` paints the prompt yellow and runs it at the next safe point in the current turn (after a tool call or a thinking block), instead of waiting for the turn to end. Slash commands typed in the live box also run at the next safe point, between model calls, and never reach the model as a prompt; settings and status commands run there, while session and turn control (`/new`, `/resume`, `/goal`, `/exit`, ...) ask you to stop the turn first. Queued prompts are a pipeline: the next one runs by itself when the turn ends, in order, with no extra Enter. The composer lists a queue only when the turn was cancelled (Ctrl+C holds it so the interrupt is respected) or when nothing could run; there `Ctrl+P`/`Ctrl+N` pick, `Ctrl+O` edits, `Ctrl+X` discards and Enter sends the selection.
- **Multiline input** — `Alt+Enter` inserts a newline; plain Enter submits. Backspace, arrows and Home/End follow the visual rows the terminal wraps, so editing keeps working past the edge of the screen.
- **Terminal restoration** — signal handler ensures raw mode is never left behind on Ctrl+C, ESC, or panic.

### Integrations

- **RAG** (optional, `-tags rag`) — SQLite-backed indexing with incremental (content-hash) re-indexing and hybrid retrieval: lexical token overlap fused with embedding cosine similarity (reciprocal rank fusion) when the `embedding` role is bound, lexical-only otherwise. Build with `--rag-index`, query with `--rag`.
- **MCP** — stdio JSON-RPC client that discovers external tools and wraps them as `mcp_<server>_<name>`. Servers start independently and best effort: a broken one is reported and costs only itself. `/mcp` (or the startup block) shows each server's scope, state and tool count, `/mcp tools` lists the wrapped tool names, calls are bounded by a per-call timeout, and output respects the shared tool output cap.
- **Agent Skills on demand** — discovers `SKILL.md` skill folders and flat `.md` files under project, user, and `SKILLS_DIRS` roots; the prompt carries a name+description catalog and the `Skill` tool loads the full content, with read-only access to bundled files.
- **File checkpoint + auto-test** — pre-Edit/Write copies leave the working tree, index, and stashes untouched. A successful changed file becomes a completed checkpoint; failed or unchanged edits do not replace usable undo history. Related tests request shell execution permission, and the outcome is re-injected as an `[AUTO-TEST]` observation: a pass quotes the exact argv so the agent can reuse it as verification without rerunning, while failures and denied execution surface as before.
- **Language server diagnostics** — after a successful `Edit`/`Write` the file's language server (gopls, typescript-language-server, rust-analyzer, `ruff server`/`pylsp`) is asked for a report, and the result lands as a `[DIAGNOSTICS]` observation. A fresh error skips the auto-test for that edit: the server answered in milliseconds what the suite would take a minute to say. The read-only `Diagnostics` tool exposes the same report on demand, and `/status` shows which servers resolved.
- **File watcher** — external file changes appear as `[System Note] N file change(s) detected` on the next iteration.

## Requirements

- Go `1.26+` (see `go.mod`)
- A running Ollama instance for model-backed execution

## Install

### Pre-built binaries (recommended)

Download the archive for your OS and architecture from the
[GitHub Releases](https://github.com/jonathanhecl/vibe-coder/releases)
page, extract it, and move the binary to a directory in your `PATH`.

| OS | Architecture | Asset |
|----|--------------|-------|
| Windows | amd64 | `vibe_<version>_windows_amd64.zip` |
| Linux | amd64 | `vibe_<version>_linux_amd64.zip` |
| Linux | arm64 | `vibe_<version>_linux_arm64.zip` |
| macOS | amd64 | `vibe_<version>_darwin_amd64.zip` |
| macOS | arm64 | `vibe_<version>_darwin_arm64.zip` |

Windows PowerShell example:

```powershell
# Download the latest release (replace <version> with the release tag, e.g. v0.1.0)
$version = "<version>"
$url = "https://github.com/jonathanhecl/vibe-coder/releases/download/${version}/vibe_${version}_windows_amd64.zip"
Invoke-WebRequest -Uri $url -OutFile vibe.zip
Expand-Archive -Path vibe.zip -DestinationPath "$env:LOCALAPPDATA\Programs\vibe" -Force
# Add to PATH, e.g. via Environment Variables settings or:
$env:Path += ";$env:LOCALAPPDATA\Programs\vibe"
```

Linux / macOS example:

```bash
# Replace <version> and <os>_<arch> with the desired release and platform
version="<version>"
asset="vibe_${version}_linux_amd64.zip"
curl -LO "https://github.com/jonathanhecl/vibe-coder/releases/download/${version}/${asset}"
unzip "${asset}"
sudo mv vibe /usr/local/bin/
```

### Install with Go

If you have Go installed:

```bash
go install github.com/jonathanhecl/vibe-coder/cmd/vibe@latest
```

Make sure your `GOBIN` or `GOPATH/bin` is in `PATH`.

### Install a development build

From a local clone, use the dev install scripts to build and install with the current Git metadata:

**Linux / macOS:**

```bash
./install-dev.sh
```

The script runs `go install` and then makes sure the binary directory (`GOBIN`, or `GOPATH/bin`) is on your `PATH`: it appends a marked block to the startup file of your login shell (`~/.zshrc`, `~/.bash_profile`, `~/.bashrc`, or `~/.config/fish/config.fish` with `fish_add_path`) and tells you to open a new terminal. Re-running it leaves a single block, and it never edits anything when the directory is already on `PATH`; set `VIBE_NO_PATH=1` to skip the step entirely. If another `vibe` (a stale copy in `/usr/local/bin`, for example) still comes first, the script warns about it.

**Windows:**

```powershell
.\install-dev.ps1
```

### Build from source

```bash
go build -o vibe ./cmd/vibe
```

Windows:

```powershell
go build -o vibe.exe ./cmd/vibe
```

Verify the install:

```bash
vibe --version
```

## Build

```bash
go build -o vibe ./cmd/vibe
```

Windows:

```powershell
go build -o vibe.exe ./cmd/vibe
```

Helper scripts:

```bash
./run.sh          # build + run with forwarded flags
./build-all.sh    # cross-compile archives + checksums into dist/ (no publishing)
./release.sh      # build, validate, tag, and publish a GitHub Release
```

```powershell
.\run.ps1
.\build-all.ps1
.\release.ps1
```

On Linux/macOS, publish a release with:

```bash
GITHUB_TOKEN=<token> ./release.sh v1.0.5
```

`release.sh` builds every platform archive into `dist/`, writes and re-verifies
`dist/checksums.txt`, and only then pushes the branch, creates the Git tag, and
publishes the GitHub Release with all assets. If the version is already tagged
or released, the existing tag and release are deleted only after the new build
passes validation, so a failed build never leaves a broken release behind. When
it finishes, it re-reads the published release and confirms every expected asset
is attached.

`--run-tests` runs `go test ./...` before building; `--yes` skips the
confirmation prompt for non-interactive use. It needs a token with `repo` scope
in `GITHUB_TOKEN` (or `GH_TOKEN`, or an authenticated `gh` CLI) plus `git`,
`curl`, `jq`, `unzip`, `zip`, and Go in `PATH`.

Use `build-all.sh` / `build-all.ps1` to produce the same archives locally without
tagging or publishing anything.

## Quick Start

One-shot prompt:

```bash
./vibe -p "Summarize this repository"
```

Interactive mode:

```bash
./vibe
```

Use a specific model and host:

```bash
./vibe --model llama3.1:8b --ollama-host http://127.0.0.1:11434
```

Send an initial prompt and keep chatting:

```bash
./vibe -p "Refactor main.go" -i
```

### First run

The first time `vibe` starts on a terminal with no config file, it runs a two-step setup: choose a model server, then choose the model the main role uses. Nothing else is asked — the sidecar, decision, embedding and vision roles stay unbound until you bind them from inside vibe.

```
  ▸ 1/2  Connect a model server
  [1] Ollama       http://localhost:11434    pulls models on demand
  [2] LM Studio    http://localhost:1234/v1  start the server in the app
  [3] llama.cpp    http://127.0.0.1:9931/v1  llama-server, port 9931
  [4] oMLX         http://127.0.0.1:8000/v1  omlx serve, Apple Silicon
  [5] Strata       http://127.0.0.1:8080/v1  Strata app or strata launch
  [6] vLLM         http://localhost:8000/v1  vllm serve <model>
  [c] Another URL  http://host:port/v1       any Ollama or OpenAI-compatible host
  Pick a number, press Enter for local Ollama, or paste a URL.
```

- **Enter** keeps the Ollama host already configured (local Ollama on a fresh install) and can pull the recommended model for your RAM.
- **A number or a name** (`2`, `lm studio`, `omlx`, `strata`, `llama.cpp`, `vllm`) connects to that server's documented default endpoint. The port belongs to that server's default; start it on another port and the wizard asks for the URL instead of guessing.
- **A pasted URL** is probed as Ollama first and then as an OpenAI-compatible endpoint, so `http://localhost:1234` is detected without adding `/v1` yourself. Endpoints that return `401`/`403` ask for an API key, read without echo.
- **OpenAI-compatible servers are never pulled.** The model list comes from `/v1/models`, the default pick is the recommended model when the server has it, otherwise the first tool-capable model, and `c` types a model id directly.
- The result is written as `PROVIDER_<NAME>_*` plus `ROLE_MAIN_PROVIDER`/`ROLE_MAIN_MODEL`; local Ollama keeps using the built-in `ollama` provider and `PROVIDER_OLLAMA_ENDPOINT`. Change the server or the model later with `/providers`, `/models` and `/setmodel`.
- Onboarding is skipped once a config file exists, or when a prompt, `--list`, `--resume`, `--rag-index` or non-interactive streams are involved; `vibe --save` also skips it.

## Model Configuration

Model settings are loaded with this precedence:

1. defaults
2. config file
3. environment variables
4. CLI flags (highest priority)

Default config file path:

- Windows: `%LOCALAPPDATA%\vibe-coder\vibe-coder.env`
- Linux/macOS: `~/.config/vibe-coder/vibe-coder.env`

You can override the config file path with:

- `VIBE_CODER_CONFIG=<path>`

Model keys and overrides:

- Config file key: `MODEL=<model-name>`
- Config file key: `UI=tui|cli` (default `tui`)
- Config file key: `SIDECAR_MODEL=<model-name>`
- Config file key: `DECISION_MODEL=<model-name>`
- Config file key: `DECISION_ENDPOINT=<url>`
- Config file key: `DECISION_API_KEY=<token>`
- Config file key: `ASSISTED_YES=true|false`
- Config file key: `THINK=off|low|medium|high|max`
- Config file key: `PROVIDER_<NAME>_ENDPOINT=<url>`, `PROVIDER_<NAME>_KIND=ollama|openai`, `PROVIDER_<NAME>_API_KEY=<token>` — named provider registry (see [Providers & roles](#providers--roles))
- Config file key: `ROLE_<ROLE>_PROVIDER=<name>`, `ROLE_<ROLE>_MODEL=<model-name>` with `<ROLE>` in `MAIN|SIDECAR|DECISION|EMBEDDING|VISION|RABBIT` — role bindings
- Config file key: `KEEP_ALIVE_MAIN=<seconds>`, `KEEP_ALIVE_WORKER=<seconds>` — how long a role's model stays loaded after a request: `-1` pins it forever, `0` uses the provider default, `N>0` unloads it after `N` idle seconds (defaults: main `-1`, workers `300`)
- Environment: `VIBE_CODER_MODEL=<model-name>`
- Environment: `VIBE_CODER_UI=tui|cli`
- Environment: `VIBE_CODER_SIDECAR_MODEL=<model-name>`
- Environment: `VIBE_CODER_DECISION_MODEL=<model-name>`
- Environment: `VIBE_CODER_DECISION_ENDPOINT=<url>`
- Environment: `VIBE_CODER_DECISION_API_KEY=<token>`
- Environment: `VIBE_CODER_ASSISTED_YES=true|false`
- Environment: `VIBE_CODER_THINK=off|low|medium|high|max`
- Environment: `VIBE_CODER_KEEP_ALIVE_MAIN=<seconds>`, `VIBE_CODER_KEEP_ALIVE_WORKER=<seconds>` — per-role model keep_alive (`-1` pins, `0` provider default, `N` unload after N idle seconds)
- Environment: `VIBE_CODER_TEMPORAL=true|false` (aliases: `VIBEGO_TEMPORAL`, `TEMPORAL`)
- Environment: `VIBE_CODER_ISOLATED=true|false` (aliases: `VIBEGO_ISOLATED`, `ISOLATED`)
- Config file key / environment: `CHAT_TIMEOUT` / `VIBE_CODER_CHAT_TIMEOUT` (Go duration, e.g. `30m`; default `15m`) — deadline for a single `/api/chat` turn, useful for slow local models in long missions
- Config file key / environment: `PERMISSION_TIMEOUT` / `VIBE_USER_TIMEOUT` (alias `VIBE_CODER_PERMISSION_TIMEOUT`; Go duration, e.g. `90s`; default `3m`, `off` waits forever) — how long any prompt that waits on the user runs before deciding for them: a permission prompt denies the action, an `AskUserQuestion` card takes its default
- CLI: `--permission-timeout <duration|off>` — same bound from the command line
- CLI: `--ui tui|cli`, or `-cli` for the classic prompt
- CLI: `--model <model-name>` (or `-m <model-name>`)
- CLI: `--sidecar <model-name>`
- CLI: `--decision-model <model-name>` — Ollama model with the `decision` capability
- CLI: `--decision-endpoint <url>` — custom System One server (e.g. `http://192.168.0.33:8765`)
- CLI: `--assisted-yes` (auto-approve safe commands via the decision model)
- CLI: `--think <level>` (`off|low|medium|high|max`; explicit levels need a thinking-capable model)
- CLI: `--keep-alive-main <seconds>`, `--keep-alive-worker <seconds>` — per-role model keep_alive (`-1` pins forever, `0` provider default, `N` unload after N idle seconds)

If no model is set, `vibe` auto-selects one based on detected RAM tier.

> **Recommended model**: `ornith:9b` works very well with Ollama for coding and multi-turn tool conversations in `vibe`.
>
> ```bash
> ./vibe --model ornith:9b --ollama-host http://127.0.0.1:11434
> ```

### What is the sidecar model for?

`MODEL` is the conversational/coding model that answers every prompt. The
**sidecar** is a smaller, faster model `vibe` uses internally for
short, high-leverage tasks the main model would either bloat the context
with or answer too slowly. All sidecar calls are guarded by a worker
semaphore, request deduplication (`singleflight`) and a small LRU cache,
so even on a single local Ollama instance you never see N parallel
requests piling up.

The sidecar is invoked in three places today:

1. **Session compaction** — when the masked transcript exceeds
   `COMPACT_AT_PERCENT` (default 85%) of the transcript budget, or the
   history grows past 300 messages, the oldest messages go to the sidecar
   with a "Summarize the conversation concisely" prompt and are replaced by
   the summary plus a tail kept verbatim (40% of the transcript budget).
   When the sidecar call fails or answers with nothing, the main model
   retries the same summary, so an unloaded or unreachable sidecar costs one
   request instead of the summary itself.
2. **Tool-output condensation** — when a tool (typically `Read`, `Bash`,
   `Grep`) returns more than ~6 KB, the output is sent to the sidecar
   with a strict "produce 4-10 bullets, preserve paths/symbols/errors,
   no prose" system prompt. The condensed bullets replace the raw bytes
   in the model's context.
3. **Path disambiguation** — when the agent rescues a relative path
   (e.g. `Read("config.go")`) and finds **multiple** known absolute
   candidates, the sidecar picks one based on the user's current goal.

Pick a sidecar that is **fast and cheap** (e.g. `llama3.2:3b`,
`qwen3.5:4b`, `phi3:mini`). Leave the sidecar role empty
(`/setmodel sidecar off` then `/save`) and the main model takes over all
sidecar work: compaction, tool-output condensation, path disambiguation and
query rewrites use the main model and its endpoint, while image routing uses
main's own vision capability directly.
Nothing is lost, but those helper calls wait on the main model. To disable
sidecar work entirely, use `/sidecar off` for the session or
`/sidecar perm-off` (`SIDECAR_DISABLED=true`): large tool outputs are then
inserted verbatim, ambiguous paths are not rescued, and compaction still
summarizes on the main model. If both the sidecar and the main model are
unreachable, the compacted region degrades to a static "Earlier conversation
truncated…" note — the transcript is never left empty.

### Fast model (rabbit)

`RABBIT_MODEL` / `ROLE_RABBIT_MODEL` (or use `/setmodel <provider> rabbit <model>`)
is an optional faster model used for read-only retrieval work such as
`SubAgent` searches and batched `ReadMany` lookups. It runs with read-only
tools and a tighter turn/byte budget, then hands the summary back to the
main model.

If the rabbit role is unset, retrieval falls back to the sidecar (skipped
when `/sidecar off` or `SIDECAR_SKIP_SESSION` is active) and then to the main
model. With both rabbit and sidecar unbound (`/setmodel rabbit off` and
`/setmodel sidecar off`), retrieval and sidecar work both run on the main
model. At runtime, a read-only `SubAgent` call on rabbit that fails falls back
once to the main model (with main's `num_ctx` and `keep_alive`); on rabbit it
uses rabbit's worker `keep_alive` and a bucketed `num_ctx` rather than main's
full context window. When main and sidecar both lack vision, a bound rabbit
model whose `vision` capability is verified (via `/api/show` or `/tags`) also
acts as the last-resort vision describer for `Read`/`DescribeImage`/`Screenshot`;
rabbit is never guessed to have vision when unbound or unverified. Pick
something small and fast (the tested target is `lfm2.5-8b-a1b-uncensored`
style models); rabbit is best-effort and falls back rather than failing the task.

### Decision model

`DECISION_MODEL` / `DECISION_ENDPOINT` configure a specialized, **text-only decision function** (not a conversational chat model, vision model, or tool-calling model). The client speaks the **System One protocol** — `POST <endpoint>/v1/systemone` with typed questions (`noul` for yes/no, `choice` for categorical picks, `score` for ordinal scales) — and gets structured answers back with probabilities and confidence. It works against either backend:

- **Native Ollama (>= 0.35)**: any Ollama model that advertises the `decision` capability in `/api/show`. When `DECISION_ENDPOINT` is empty, the configured `DECISION_MODEL` is queried on the main Ollama host.
- **Custom System One server**: a dedicated endpoint such as `jev-style serve` that answers `/healthz` and `/v1/systemone` directly (set `DECISION_ENDPOINT`).

Example Ollama decision-capable models:

```bash
ollama pull nimble
ollama pull tev1
ollama pull clef-flash   # also advertises the vision capability
```

You can test the configured decision model inside the interactive session with `/decision test`.

#### Decision workflows powered by the decision model

When configured, the decision model acts as a fast, discrete decision engine for key agent operations (it never silently runs on sidecar or main chat models when unbound: `/status` reports `disabled until bound to a decision-capable model`):
1. **Assisted command execution mode (`--assisted-yes`, `/yes assisted`, `/decision assisted on`)**:
   Instead of either prompting on every action or blindly auto-approving everything, the decision model reviews every action that would otherwise prompt — shell commands, network tool calls (`WebSearch`/`WebFetch`/`HTTPRequest`), file mutations (`Write`/`Edit`/`GitUndo`), and unknown/MCP tools. Safe actions are auto-approved; destructive or risky ones prompt the user. Mandatory shell confirmations (`sudo`, `rm -rf /`, …) and persistent denials still apply.
   - **Review notices**: The terminal always reports what assisted mode did, so a permission prompt is never a mystery: `✓ <tool> approved by the decision model (assisted mode) (<latency>)` when approved; `⚠ <tool> flagged as risky by the decision model (<latency>) · asking for permission` when the model rejected it; `⚠ <tool> cannot be classified by the decision model · asking for permission`; and `⚠ decision model unavailable · assisted mode disabled · asking for permission` when the model is missing or errors.
   - **Startup banner status**: When assisted mode is active, the startup banner highlights `(assisted enabled)` in green alongside the configured decision model; when inactive, it displays `(run '/yes assisted' to enable)` in standard white.
   - **Configuration persistence**: Setting assisted mode can be saved across runs in `vibe-coder.env` (`ASSISTED_YES=true`, `/save`, `--save`).
   - **Absence and error fallback**: If no decision model is configured or if it experiences network or inference errors, assisted mode automatically deactivates and safely reverts to standard user confirmation prompts (`AskPermission`).
   - **Setup suggestion**: Configuring a decision model via `/setmodel decision <number|name>` automatically suggests enabling assisted mode.
2. **Workspace path disambiguation**:
   When the agent references an ambiguous file basename matched across multiple repository paths, the decision model selects the best matching candidate according to user context and intent.
3. **Tool failure classification & diagnosis**:
   When tool executions fail (e.g. bash commands or test failures), the decision model diagnoses the primary cause (compile/syntax error, missing dependency, failing test assertion, permission issue, or network timeout) and injects diagnostic hints for recovery. Self-explanatory tool errors (invalid JSON arguments, unmatched `old_string` in edits, permission denials, and missing-file/directory/already-exists errors from file/path tools) skip the model call; repeated failures reuse an in-session diagnosis cache (up to 64 entries); error logs are clipped to ~4,000 characters (head + tail) and each classification call times out after 8s so a slow decision model cannot stall tool execution for 30s per error.
4. **Conventional commit classification**:
   Analyzes git diff summaries during `/commit` to categorize changes into standard conventional commit types (`feat`, `fix`, `refactor`, `test`, `docs`, `chore`).
5. **Thinking loop detection**:
   During long reasoning turns, a deterministic local paraphrase detector checks a bounded 32 KB tail of reasoning on every thinking chunk (with or without a decision model) and stops cyclical thinking immediately when it trips. When a decision model is also configured, `CheckThinkingLoop` runs asynchronously with a 15s timeout and at most one check in flight, so a slow decision model never blocks stream draining or UI updates.

#### Configuration

```bash
# Native Ollama decision model (checks the "decision" capability at startup)
./vibe --decision-model tev1:0.8b

# Custom System One endpoint
./vibe --decision-endpoint http://192.168.0.33:8765

# Via environment
export VIBE_CODER_DECISION_MODEL=tev1:0.8b
export VIBE_CODER_DECISION_ENDPOINT=http://192.168.0.33:8765
export VIBE_CODER_DECISION_API_KEY=<bearer token>   # optional

# Via config file (vibe-coder.env)
DECISION_MODEL=tev1:0.8b
DECISION_ENDPOINT=http://192.168.0.33:8765
DECISION_API_KEY=<bearer token>

# Interactive (inside vibe)
/setmodel decision tev1:0.8b      # or /setmodel decision 3 by list number
/provider systemone endpoint http://192.168.0.33:8765
/setmodel systemone decision tev1:0.8b
/decision test
```

An endpoint that is not the Ollama host needs its own provider: add it with `/provider add systemone http://192.168.0.33:8765` and bind the role with `/setmodel systemone decision <model>`. To go back to the Ollama host, bind `/setmodel decision <number|name>` with no provider argument, or unbind with `/setmodel decision off`.

At startup `vibe` runs a backend check: a `GET /healthz` that returns `{"status":"ok"}` means a System One server; a `404` means Ollama, where `/api/show` must report the `decision` capability for the configured model. When `DECISION_ENDPOINT` is set it is used directly; otherwise `DECISION_MODEL` is queried on the Ollama host.

**Question types:**

| Type | Description | Response |
|------|-------------|----------|
| `noul` | Yes/no question | `{"noul": 0.0-1.0}` (P(true)) |
| `choice` | Multiple choice | `{"choice": "option", "probabilities": {...}}` |
| `score` | Ordinal scale (2-10 levels) | `{"score": 0.0-(K-1), "legend": {...}}` |

**Enhanced decisions:**

- **Danger assessment**: Uses score scale `["safe", "low risk", "medium risk", "high risk", "critical"]` instead of binary yes/no
- **Goal completion**: Uses score scale `["not started", "in progress", "mostly done", "completed"]` for nuanced progress tracking
- **Safety decisions**: Assisted mode asks a paired `action` choice (`allow`/`review`/`block`) and `risk` score, auto-approving only high-confidence `allow` verdicts
- **Classification confidence**: Low-confidence results are marked with `(uncertain)` suffix

**Live integration tests** (require a running backend):

```bash
DECISION_LIVE_OLLAMA=http://localhost:11434 DECISION_LIVE_MODEL=tev1:0.8b go test -tags live -v -run Live ./internal/decision/
DECISION_LIVE_ENDPOINT=http://localhost:8765 go test -tags live -v -run Live ./internal/decision/
```

**Migration note**: the old `JEVSTYLE_*` settings were removed. `JEVSTYLE_V3_ENDPOINT` becomes `DECISION_ENDPOINT`; `JEVSTYLE_MODEL` is gone — configure an Ollama model that advertises the `decision` capability via `DECISION_MODEL` instead. Outside `--temporal` and `--isolated` runs, `vibe` automatically migrates leftover `JEVSTYLE_V3_ENDPOINT` / `JEV_STYLE_V3_ENDPOINT` keys in `vibe-coder.env` to `DECISION_ENDPOINT` (unless a decision target is already configured) and removes unsupported `JEVSTYLE_*` keys once on startup (and on `/save`). Legacy `JEVSTYLE_*` variables still set in your shell environment produce a startup warning naming the exact variable(s) and are ignored.

### Remote Ollama for vibe only

If Ollama runs on another machine in your network, you can configure `vibe` and persist
those settings in one command, without changing global environment variables:

```powershell
.\vibe.exe -model "qwen3.5:9b" -sidecar "qwen3.5:4b" -ollama-host "http://192.168.1.50:11434" -save
```

What this does:

- Applies model, sidecar model, and host for the current run.
- Writes `ROLE_MAIN_MODEL`, `ROLE_SIDECAR_MODEL`, and `PROVIDER_OLLAMA_ENDPOINT` to
  `%LOCALAPPDATA%\vibe-coder\vibe-coder.env`.
- Keeps the change scoped to `vibe` only (no `setx` needed).

Next runs can simply use:

```powershell
.\vibe.exe
```

If you use PowerShell and want to run from source with the same flags:

```powershell
.\run.ps1 -model "qwen3.5:9b" -sidecar "qwen3.5:4b" -ollama-host "http://192.168.1.50:11434" -save
```

### OpenAI-compatible endpoints (llama.cpp, vLLM, LM Studio, etc.)

`vibe` natively supports OpenAI-compatible endpoints (`/v1`). Each provider has its own endpoint, and every role can bind to any provider. Any URL ending in `/v1` (such as `http://127.0.0.1:8080/v1`) is automatically detected as an OpenAI-compatible endpoint.

Run with a custom endpoint via CLI:

```bash
vibe --endpoint http://127.0.0.1:8080/v1 --model my-model
```

Or configure via `vibe-coder.env`:

```env
PROVIDER_OLLAMA_ENDPOINT=http://localhost:11434
PROVIDER_OPENAI_KIND=openai
PROVIDER_OPENAI_ENDPOINT=http://127.0.0.1:8080/v1

ROLE_MAIN_PROVIDER=openai
ROLE_MAIN_MODEL=my-model

# Optional: keep the sidecar on local Ollama
ROLE_SIDECAR_PROVIDER=ollama
ROLE_SIDECAR_MODEL=qwen3.5:4b
```

Legacy keys (`MODEL`, `MODEL_ENDPOINT`, `SIDECAR_MODEL`, `SIDECAR_ENDPOINT`, `OLLAMA_HOST`, …) are still read and migrated to this form on the next save.

## CLI Flags

- `--version` — print version and exit
- `--help` — show usage and exit
- `--ui <mode>` — UI mode (`tui` or `cli`; `tui` is the default)
- `--cli` — classic line-based prompt instead of the TUI
- `-p, --prompt <text>` — one-shot prompt
- `-I, --interactive` — interactive mode (combine with `-p` to send an initial prompt and keep chatting)
- `-m, --model <name>` — model name
- `--endpoint <url>` — main model endpoint URL (Ollama or OpenAI-compatible `/v1`, auto-detected; alias: `--model-endpoint`)
- `--provider <name>` — main model provider (`ollama` or `openai`, auto-detected by default; alias: `--model-provider`)
- `--sidecar <name>` — sidecar model name
- `--sidecar-endpoint <url>` — sidecar model endpoint URL
- `--sidecar-provider <name>` — sidecar model provider (`ollama` or `openai`)
- `--no-sidecar` — disable sidecar for this session only; with `--save`, persists `SIDECAR_DISABLED=true`
- `--decision-model <name>` — decision model name (Ollama `decision`-capable model)
- `--decision-endpoint <url>` — decision model endpoint URL (custom System One server)
- `-y, --yes` — enable yes mode (auto-approve non-dangerous tools)
- `--assisted-yes` — enable assisted execution mode with the decision model (auto-approve safe commands, prompt for dangerous commands)
- `--offline` — enable offline mode (blocks network tools and external commands while permitting localhost)
- `--webguard` — force the experimental web-content prompt-injection guard on for this run (default on)
- `--no-webguard` — disable the experimental web-content prompt-injection guard for this run
- `--sandbox <auto|on|off>` — OS-level shell sandbox mode (default `auto`; `on` fails closed if no backend is available)
- `--no-sandbox` — disable OS-level shell sandboxing for this run
- `--sandbox-write <paths>` — extra writable paths for sandboxed commands (path-list separated)
- `--lsp` — force language-server diagnostics on for this run (default `auto`: active when a server resolves for the workspace)
- `--no-lsp` — disable language-server diagnostics for this run
- `--lsp-servers <family:command,...>` — override a server command per language family (`go`, `python`, `typescript`, `rust`); an override needs no workspace marker
- `--lsp-timeout <ms>` — how long to wait for the server's report on the version just sent (default `5000`, clamped `250..60000`)
- `--no-lsp-after-edit` — do not check diagnostics automatically after a written file (the `Diagnostics` tool stays available)
- `--debug` — enable debug logs
- `-n, --new` — start a new session (bypass automatic session resume for current directory)
- `-t, --temporal, --temp` — start a temporal session (discards chat transcript on exit; keeps agent code changes)
- `-i, --isolated, --isolate` — run an isolated session saved exclusively in `<cwd>/.vibe-isolated.jsonl` (detected automatically when present in the directory) and load only project-local MCP servers; `-I` is `--interactive`
- `--resume` — resume the last session for this project
- `--session-id <id>` — resume a specific session
- `--list-sessions` — list known sessions
- `--ollama-host <url>` — Ollama base URL
- `--max-tokens <n>` — cap on one generated reply in tokens (default `0` = the provider's own limit; a cap that is too low cuts a large tool call mid-JSON)
- `--temperature <f>` — sampling temperature
- `--context-window <n>` — window the harness budgets against (default: the context the model reports, capped at `65536`; set it to override, for example `32768` to keep a small local model cheap)
- `--keep-tool-results <n>` — recent tool results kept unmasked in the transcript window (default `6`)
- `--tool-output-max-tokens <n>` — cap on a single tool result's token size (`0` = auto)
- `--compact-at-percent <n>` — context-window fill percentage that triggers compaction (default `85`, clamped `50..95`)
- `--context-engine <mode>` — experimental per-session context strategy (`classic|paged|paged-pull|paged-hybrid`; also `VIBE_CONTEXT_ENGINE`; never written to `vibe-coder.env`)
- `--no-think` — disable model thinking (faster replies)
- `--think <level>` — thinking effort: `off|low|medium|high|max` (default: model default; persisted with `--save` as `THINK`). On an OpenAI-compatible provider `off` is sent as `chat_template_kwargs: {"enable_thinking": false}` and a level as `reasoning_effort` (`max` as `high`); a server that rejects those fields gets one retry without them, remembered per model.
- `--hide-think` — hide Ollama thinking blocks in CLI output
- `--show-think` — show Ollama thinking blocks in CLI output (overrides config/env)
- `--context <file>` — pin a `.md`/`.txt` guide file as a persistent session instruction (repeatable, accumulated; also `VIBE_CODER_CONTEXT` env and `CONTEXT=` config key)
- `--rag` — enable RAG mode
- `--rag-mode <type>` — codebase RAG mode type; `context`/`chat`/`hybrid` enable the experimental session-history strategy (lower compaction trigger, recall of demoted turns, needs an embedding model)
- `--rag-path <path>` — RAG database path
- `--rag-topk <n>` — RAG top-k chunks
- `--rag-index <path>` — build/index RAG path and exit
- `--save` — persist `ROLE_<ROLE>_PROVIDER`/`ROLE_<ROLE>_MODEL`, `PROVIDER_<NAME>_ENDPOINT`/`_KIND`/`_API_KEY`, `ASSISTED_YES`, `HIDE_THINK`, and `THINK` into `vibe-coder.env`

Harness tunables (defaults < config file < env < CLI):

- `KEEP_TOOL_RESULTS=<n>` / `VIBE_CODER_KEEP_TOOL_RESULTS` / `--keep-tool-results` — how many recent tool results stay unmasked in the transcript window (default `6`; values below `1` fall back to the default)
- `TOOL_OUTPUT_MAX_TOKENS=<n>` / `VIBE_CODER_TOOL_OUTPUT_MAX_TOKENS` / `--tool-output-max-tokens` — cap on a single tool result's token size (default `0` = auto; negative values normalize to `0`)
- `COMPACT_AT_PERCENT=<n>` / `VIBE_CODER_COMPACT_AT_PERCENT` / `--compact-at-percent` — context-window fill percentage that triggers compaction (default `85`, clamped to `50..95`)
- `METRICS_DISABLED=true|false` / `VIBE_CODER_METRICS_DISABLED` — turn off JSONL metrics recording (the in-memory `/stats` summary still updates)

The three numeric tunables are also flags, so an A/B run differs by the command line instead of an exported variable: values are clamped once every source has had its say, exactly like `--lsp-timeout`.

Interactive prompts share one budget. An `AskUserQuestion` card and a permission prompt both wait on the same human, so `VIBE_USER_TIMEOUT` (alias `VIBE_CODER_PERMISSION_TIMEOUT`), `PERMISSION_TIMEOUT` and `--permission-timeout` (default `3m`, `off` waits forever) bound both:

- an `AskUserQuestion` card takes its default option when the budget runs out, and the answer line counts the wait down in a leading `⏳ 2:43` badge (`▸ ⏳ 2:43  Select option (1-3) [default: 1]:`), so the instruction never shifts while the clock runs; the clock only appears when both ends are terminals, because where it cannot be shown waiting beats taking a default nobody saw coming
- ESC at the card also takes the default, and the default is always option 1: the tool tells the model to list its recommended option first, and an option marked `{"recommended":true}` is moved to position 1 before the card is drawn, so a model that flags the best answer without reordering it still gets it as the default
- a permission prompt denies the action on the same deadline, with the same countdown

Language servers (defaults < config file < env < CLI):

- `LSP_ENABLED=auto|on|off` / `VIBE_CODER_LSP_ENABLED` — gate for diagnostics, both the automatic check and the `Diagnostics` tool (default `auto`: active when a server resolves for the workspace; `on` also reports at startup when nothing resolved, so a silent session cannot read as a working one)
- `LSP_SERVERS=<family:command,...>` / `VIBE_CODER_LSP_SERVERS` — override a server command per family (`go`, `python`, `typescript`, `rust`). An override needs no workspace marker; what actually resolved is what `/status` prints, so a typo shows up there
- `LSP_AFTER_EDIT=true|false` / `VIBE_CODER_LSP_AFTER_EDIT` — check the edited file automatically after `Edit`/`Write` (default `true`)
- `LSP_TIMEOUT_MS=<n>` / `VIBE_CODER_LSP_TIMEOUT_MS` — milliseconds to wait for the report on the version just sent (default `5000`, clamped to `250..60000`; a timeout is reported as "no answer", never as a clean file)

Web content guard (experimental; defaults < config file < env < CLI):

- `WEBGUARD_ENABLED=true|false` / `VIBE_CODER_WEBGUARD_ENABLED` / `--webguard` / `--no-webguard` — sanitize and frame fetched content from `WebFetch`, `WebSearch` and `HTTPRequest` before it reaches the model (default `true`); `--webguard` forces it on and `--no-webguard` disables it for the run, and using both is an error
- `/webguard [on|off|status]` — toggle or inspect the guard at runtime; changes apply to subsequent tool calls in the session
- `SANDBOX=auto|on|off` / `VIBE_CODER_SANDBOX` / `--sandbox` / `--no-sandbox` — control OS-level shell isolation (Seatbelt on macOS, `bwrap` on Linux); `SANDBOX_WRITE_PATHS` / `VIBE_CODER_SANDBOX_WRITE_PATHS` / `--sandbox-write` allow extra writable paths
- `VIBE_ENV_PASSTHROUGH=<VAR1,VAR2>` — explicitly allow selected environment variable names through the strict `safety.CleanEnv()` allowlist

Per-request harness metrics (model-reported token counts, estimated prompt-section sizes, timings) are appended as JSONL to `<state-dir>/metrics/<session-id>.jsonl`; isolated and temporal sessions record nothing and keep the summary in memory only. Inspect them live with `/stats`.

### Context management & measuring harness changes

`vibe` budgets the transcript in estimated tokens, not bytes. When `CONTEXT_WINDOW` is not set in the config file or on the command line, startup adopts the context the model reports — Ollama's `/api/show` (any `*.context_length`) or an OpenAI-compatible `/v1/models` (`context_length`, `max_model_len`, `max_context_length`, `limit.context`, `meta.n_ctx`) — capped at `65536`, so a 256k model is not squeezed into 32k and file reads stop being truncated and elided as often; an explicit `CONTEXT_WINDOW` always wins. Tool-call arguments count toward the transcript budget like any other content (a large `Write` or `Edit` payload is not free just because it lives in the call rather than in message text). Each request splits the window into an output reserve (`MAX_TOKENS` when set, otherwise a quarter of the window, capped at window/4), the system prompt, the native tool schema, a 5% margin, and what remains is the transcript budget. Transcript selection is sticky: the window start only moves forward while the suffix stays within budget, the cutoff is the same percentage that triggers compaction (`COMPACT_AT_PERCENT`, default 85%, so the window never drops history the compactor would still have kept), and it resets whenever the stored transcript is rewritten (compaction, `/clear session`, resume). `/stats` reports the live context fill against that cutoff and the deepest window cut the run took (`Messages dropped`), so a request that loses history without a summary is visible instead of silent.

The sidecar condenses a single tool result only when it would consume more than three quarters of the transcript room still free (floor: 512 tokens), so a 20 KB page fetched early in a session stays verbatim; as the window fills the bar drops on its own until compaction takes over. `DEBUG` logs record the decision (`condense gate: tool=… tokens=… limit=…`).

Large tool outputs older than the last `KEEP_TOOL_RESULTS` tool turns are masked on the wire only — the stored transcript is never mutated — replaced by a short `[elided]` stub. `TOOL_OUTPUT_MAX_TOKENS` caps a single tool result (auto = 15% of the context window, 2000-token floor, ≈4 bytes per token) across `Read`, `Bash`, `InteractiveBash`/`SendInput`, `HTTPRequest`, and `WebFetch`, including sub-agent tools.

Compaction fires when the *masked* transcript exceeds `COMPACT_AT_PERCENT` of the transcript budget (or history grows past 300 messages), keeps a 40%-of-budget token tail, summarizes the rest via the sidecar/main model, preserves the original first user request, and carries prior summaries forward so repeated compactions never lose them.

Experimental session-history mode (`--rag-mode context`, plus the `context`/`chat`/`hybrid`/`session` `RAG_MODE` env/config values) is optional and compacts earlier (50% trigger / 120-message guard) so older turns move into the in-memory store, while recall brings back only the relevant ones. It needs an embedding-capable client; otherwise it stays inert and compaction behaves as usual. The store is rebuilt on resume because it is intentionally in-memory.

Experimental paged context graph (`--context-engine paged`, `paged-pull`, or `paged-hybrid`, or `/memory on [pull|hybrid]` inside a session) stores a per-session SQLite graph (`<session-id>.vmem.db` in `SessionsDir`, `.vibe-isolated-vmem.db` under `--isolated`, or `:memory:` under `--temporal`) with FTS5 lexical search, optional `float32` embedding vectors, typed edges (`FOLLOWS`, `CAUSED_BY`, `TOUCHES_ENTITY`, `SUPERSEDES`, `SUMMARIZES`), and disk `sha256` staleness checks so `Edit`/`Write` invalidates stale `Read` snapshots automatically. In `pull` mode the model sees a compact page map (`TOC`) and calls `ContextSearch` / `ContextExpand`; in `hybrid` mode it also receives bounded per-turn recall. Manage or inspect the graph with `/memory status`, `/memory map`, `/memory search [--all] <query>`, `/memory inspect <id>`, `/memory consolidate`, and `/memory off`.

Measuring a harness change:

```bash
go build -o vibe-metrics ./cmd/vibe-metrics
vibe-metrics "$HOME/.local/state/vibe-coder/metrics/<session>.jsonl"
vibe-metrics ~/.local/state/vibe-coder/metrics/   # whole directory
```

Each row reports requests, errors, total/average prompt and completion tokens, average system and transcript estimates, masked results, compactions, and wall-time p50/p95, plus a `TOTAL` row. `--diff` also compares `prompt eval ms`, `recall calls`, `recall hits`, `stale filtered`, and `redundant reads` when evaluating context-engine experiments.

Comparing two runs takes two files or two directories — the first is the baseline, the second the candidate:

```bash
vibe-metrics --diff ~/ab/baseline/ ~/ab/candidate/
```

Every metric gets a row with both values, the absolute delta and the percentage change, followed by each side's file and request counts (per-request averages rather than totals are what make two runs of different length comparable). A zero baseline prints `n/a` instead of an invented percentage, and a group that cannot be read fails the command rather than reporting a delta over fewer files than were named.

## MCP & Skills Management CLI

`vibe` provides dedicated CLI subcommands to list, add, and remove MCP servers and custom skills.

### MCP (Model Context Protocol)

Manage stdio-based JSON-RPC MCP servers in global or project-local configurations.

* **List configured servers**:
  ```bash
  vibe mcp list
  ```
* **Add or update an MCP server**:
  ```bash
  # Adds a local server under .vibe-coder/mcp.json (default)
  vibe mcp add --env API_KEY=secret weather-server node path/to/server.js
  
  # Adds a global server under configDir/mcp.json
  vibe mcp add --global --env DEBUG=true logger-server python path/to/logger.py
  ```
* **Remove a server**:
  ```bash
  vibe mcp remove weather-server
  vibe mcp remove --global logger-server
  ```

**Inside the session**, `/mcp` prints the same status block the startup banner
prints — every configured server with its scope (`project` overrides `global`),
its state, and its tool count, or the reason it failed:

```
> /mcp
project
  - weather-server: connected · 3 tools
global
  - logger-server: failed · start mcp server logger-server: exec: "python": executable file not found in $PATH
```

`/mcp tools` lists the model-facing tool names each server exposes
(`mcp_<server>_<tool>`). Servers are started independently and best effort, so a
broken one never takes the others down; every model-facing call is bounded by a
per-call timeout and its output is capped like any built-in tool.

Under `--isolated` (`-i`) only `project` scope loads: global `mcp.json` servers
are neither started nor shown in the startup `mcp` block or `/mcp`. Since
`vibe mcp add` writes `.vibe-coder/mcp.json` by default, `vibe mcp add <name> ...`
inside the folder is all you need for an isolated session (`vibe mcp list` and
`vibe mcp add --global` still manage the global file explicitly).

### Skills

Skills are task-specific playbooks the agent loads on demand. Two formats are
supported: the standard Agent Skills layout (`<root>/<skill-name>/SKILL.md`
with YAML frontmatter `name`/`description`, plus optional bundled files like
`references/` or `scripts/`) and legacy flat `<root>/<name>.md` files.

Discovery roots, in precedence order (the first root wins a name collision):

1. `<cwd>/.vibe-coder/skills` (project)
2. `<cwd>/skills` (project)
3. `<configDir>/skills` (user)
4. Every directory listed in `SKILLS_DIRS` — set it to point at skill folders
   you already have installed, e.g. in `vibe-coder.env`:
   ```
   SKILLS_DIRS=~/.config/opencode/skills:~/.config/devin/skills
   ```
   (also via env `VIBE_CODER_SKILLS_DIRS` or flag `--skills-dirs`; entries are
   separated by `:` on Unix, `;` on Windows, and `~` is expanded).

The system prompt carries only a catalog (name + description). When a task
matches a skill, the agent calls the `Skill` tool to load its full
instructions and the list of bundled files, which it can then open with
`Read` — files inside discovered skill roots are read-only accessible without
a permission prompt.

* **List discovered skills** (name, source, path, description):
  ```bash
  vibe skill list
  ```
  Inside a session, `/skills` shows the same list.
* **Configure `SKILLS_DIRS` interactively** — `/skills set` detects skill
  folders installed by other tools, in this order: `~/.agents/skills`
  (Agents shared), `~/.claude/skills` (Claude Code),
  `~/.config/opencode/skills` (OpenCode), `~/.config/devin/skills` (Devin)
  and `~/.codex/skills` (Codex). It prints them as numbered choices and
  replaces the current `SKILLS_DIRS` with your selection:
  ```text
  /skills set            # interactive picker (or prints usage without a TTY)
  /skills set 1,2        # pick options 1 and 2
  /skills set all        # pick every detected folder
  /skills set none       # clear SKILLS_DIRS
  /skills set ~/my-skills # use a custom folder (mixable with numbers)
  ```
  Choices take effect immediately; run `/save` to persist them to the
  config file.
* **Add a new skill**:
  ```bash
  # Adds a local skill under .vibe-coder/skills/my-skill.md (default)
  vibe skill add my-skill path/to/source.md

  # Adds a global skill under configDir/skills/my-skill.md
  vibe skill add --global my-global-skill path/to/source.md
  ```

## Slash Commands

Slash commands are entered at the `>` prompt during an interactive session. On an interactive terminal, each command's response is framed in a gray rounded box titled with the command name, so it is easy to tell a command answer from the chat; a command that asks a question prints the existing output before opening the prompt. Pipes and logs keep the plain output.

### Session

- `/save [--global]` — save settings globally to the config file (and the current session when permanent); in an isolated run `/save` is session-only and prints the exact `/save --global` command to persist providers, models, settings, and soul globally
- `/soul` — show the current persona prompt
- `/soul <texto>` — set a system-level persona (max 1024 characters) for this session
- `/soul clear` — remove the persona
- `/promote` — keep a temporal session by promoting it to permanent and saving the transcript
- `/new` — save the current session and start a brand new one
- `/clear` — show clear options (session, sessions, context)
- `/clear session` — discard the current session without saving it and start fresh
- `/clear sessions` — delete ALL saved sessions (asks Y/n; `--yes` confirms non-interactively)
- `/clear context` — unpin all persistent context files (same as `/context clear`)
- `/sessions` — list saved sessions with origin project path, modification time, and message preview (`*` = current project)
- `/session` — show a read-only analysis of this session: messages, tokens, context fill, speed, timings, tools used, and activity window
- `/sessions delete <id>` — delete a specific session
- `/sessions delete --all` — delete every saved session
- `/resume` — resume the last session for this project path
- `/resume <id>` — resume a specific session by id or unique prefix
- `/resume last` — resume the most recently modified session
- `/redo` — re-print the last assistant response (rendered) to recover the context of what you were working on
- `/compact` — force a sidecar-summarized compaction
- `/tokens` — show token usage vs the context window (attached images count too)
- `/status`, `/info` — show the current configuration in a colored, banner-style summary (session, a `Models` section with the provider and model bound to every role, UI, thinking, tools, hidden thinking, assisted state, yes/plan mode, offline mode, web guard, mission, context usage). Role labels match the `/setmodel` vocabulary (`Main`, `Sidecar`, `Rabbit/Fast`, `Decision`, `Vision`, `Embedding`) and the vision tag follows the same listing rule as the intro. Provider endpoints are left to `/providers`. The `Language servers` row reports which language servers resolved for this workspace, or why none did (`off (LSP_ENABLED=off)`, `none for this workspace`), together with whether diagnostics run automatically after an edit and the wait timeout in milliseconds
- `/stats` — show session harness metrics (requests, provider-reported and estimated tokens, timings) plus the metrics JSONL file path
- `/context <file.md|file.txt>` — pin a guide file as a persistent session instruction (when files are already pinned, it asks `[A]ppend / [R]eplace / [C]ancel`)
- `/context add <file...>` — accumulate another guide file
- `/context replace <file...>` — drop all pinned files and pin these instead
- `/context list` — show pinned files
- `/context drop <name|#|path>` — unpin one file
- `/context clear` — unpin all files

Pinned context files are injected into the system prompt on every turn, so they stay alive for the whole session: compaction and transcript truncation can never drop them. The pinned list is saved with the session and restored on `--resume`/`/resume` (file contents are re-read from disk). CLI `--context` flags accumulate: `vibe --context guide.md --context rules.txt`.

### Providers & roles

A **provider** is a named, reusable endpoint (`ollama` by default). A **role** binds to a `(provider, model)` pair. The six roles are `main`, `sidecar`, `rabbit`, `decision`, `vision` and `embedding`.

- `/providers` — list the configured providers, the model bound to each role under its provider, and an `Unassigned roles` block that says what each remaining role falls back to; models that can see images carry the cyan `vision` tag
- `/provider <NAME>` — show one provider (kind, endpoint, API key state, roles)
- `/provider add <NAME> [endpoint]` — add a reusable provider (the endpoint is prompted when omitted; if you skip it, create it later with `/provider <NAME> endpoint <url>`)
- `/provider <NAME> endpoint <url>` — set a provider endpoint (creates the provider when it does not exist); when the provider needs an API key it is requested
- `/provider <NAME> key <api-key>` — store an API key (also prompted when omitted)
- `/provider <NAME> kind <ollama|openai>` — force the protocol; otherwise it is inferred from the endpoint (`/v1` → openai)
- `/provider <NAME> test` — check reachability and count the models the provider reports
- `/provider <NAME> remove` — remove a provider (refused while a role is bound to it)
- `/models [PROVIDER]` — list every configured provider's models, numbered and tagged with colored capability tags, or only the named provider's. `/setmodel <provider> <role> <number|name>` picks from those numbers (they restart at 1 per provider)
- `/setmodel [PROVIDER] <role> <number|name>` — bind a role to a model by list number or by name (`PROVIDER` defaults to `ollama`, so `/setmodel main 5` works as before)
- `/setmodel [PROVIDER] <role> off` — unbind a role
- `/setmodel` — show the current role assignments and usage

Roles and the capability each one requires:

| Role | Required capability | Notes |
| --- | --- | --- |
| `main` | completion | The only role required to operate |
| `sidecar` | completion | Compaction, summarization, image descriptions |
| `decision` | decision | System One decision backend |
| `embedding` | embedding | Stored and validated, pending of use |
| `vision` | vision | Optional; derived from `main` then `sidecar` when unbound |

Model validation uses the model's capability tag for Ollama models. For other providers the tag is trusted and shown as **unverified**, because the provider cannot report capabilities. At startup the models are re-checked and the result is reported. Cached capability maps (`VisionByModel`, `ThinkingByModel`, `ToolsByModel`) are keyed by normalized endpoint URL plus lowercase model name (`internal/config/capability_cache.go`), so two servers exposing the same model name never overwrite each other's capabilities (legacy bare-name entries are still read as a fallback). Startup `/api/show` probing for sidecar runs only for the sidecar model on the sidecar endpoint, so a sidecar server can never change main's model flags or context window.

**Vision without a vision role:** when no model is bound to `vision`, images are routed automatically: `sidecar` when enabled and vision-capable, then `main` when it can see, and finally a bound `rabbit` (`fast`) model only when its `vision` capability is verified. A candidate that fails at runtime falls through to the next one; only when no candidate can see does the request get an honest note instead of guessing. Bind `/setmodel vision <number|name>` to make a specific model the eyes (checked first in every case).

**One client per provider:** when `main` and `sidecar` share a provider, a single client is reused instead of one per role.

**Startup offline marking:** at startup, configured model roles whose provider cannot be reached are shown in red with an `(offline)` label (also visible without color). This is a connection check, not a model-load test.

These settings persist as `PROVIDER_<NAME>_KIND`, `PROVIDER_<NAME>_ENDPOINT`, `PROVIDER_<NAME>_API_KEY`, `ROLE_<ROLE>_PROVIDER` and `ROLE_<ROLE>_MODEL`. Legacy keys (`MODEL`, `SIDECAR_MODEL`, `MODEL_ENDPOINT`, `MODEL_PROVIDER`, `SIDECAR_ENDPOINT`, `SIDECAR_PROVIDER`, `DECISION_MODEL`, `DECISION_ENDPOINT`, `OLLAMA_HOST`) are read on load and migrated; on save they are replaced by the new keys, so an older binary will no longer find them.

### Model

- `/models [PROVIDER]` — list all providers' models (or just the named one), numbered and tagged
- `/setmodel [PROVIDER] <role> <number|name>` — bind a role to a model
- `/think` — show the thinking level and model capability
- `/think off|low|medium|high|max|on` — set thinking effort for this session (`/save` persists it; on Ollama it travels as the native `think` field, on an OpenAI-compatible provider as `reasoning_effort` plus the template's `enable_thinking` switch for `off`)
- `/sidecar on|off` — toggle the sidecar for this session
- `/autocontinue on|off` — after a turn stops with pending TODOs, an active goal or an interrupted checkpoint, start the next turn automatically instead of waiting for Enter (session only, never persisted). It still stops when the work is done, when a turn needs your input or fails, and on Ctrl+C; the loop pauses after two turns that run no tool and moves nothing, and after 20 automatic turns for one prompt (the mode stays on). A stop the agent's own anti-loop guard produced gets one more turn instead of handing the prompt back on the first hit.
- **A per-turn step cap converges by itself, even with `/autocontinue` off.** The step budget (50 calls) running out is progress that hit a limit, not a task waiting for you, so two wrap-up turns follow automatically: the first reports the cost (steps, elapsed time, tool calls, open TODO items), forbids new investigation and asks for the smallest verifiable change; the second asks for a plain-text handoff (done / remaining / next action) with no tool calls. Ctrl+C stops it, a capped turn that ran no tool and left nothing pending returns to the prompt instead, and the automatic wrap-up never turns auto-continue on.
- `/autocontinue` — show the auto-continue state
- `/cancel <n>` — cancel the n-th queued prompt (the numbers shown above the input box); with nothing queued it does nothing
- `/cancel all` — cancel every queued prompt (`/cancel *` works too)
- `/top <n>` — move the n-th queued prompt to the top, so it runs next
- `/push <n>` — run the n-th queued prompt at the next step of the current turn, right after a tool call or a thinking block; it stays in the queue painted yellow until the agent takes it
- `/edit <n>` — pull the n-th queued prompt out of the list and into the input for editing (Enter queues it again)
- `/sidecar perm-on|perm-off` — persist sidecar state to `vibe-coder.env`
- `/settimeout` — show how long a permission prompt waits before it auto-denies
- `/settimeout 3m|90s|45|off` — set the permission timeout (a bare number means seconds, `off` waits until answered); `/save` persists it
- `/sidecar status` — show current sidecar state
- `/decision status` — show the decision backend and assisted mode
- `/decision test` — run a connectivity and decision test
- `/decision assisted on|off` — toggle assisted command execution mode
- `/hide-think` — hide model thinking blocks in CLI output
- `/show-think` — show model thinking blocks in CLI output (default)

### Mode

- `/ui [tui|cli]` — show or switch UI mode in-place (`tui` = hybrid Bubble Tea composer + status bar with native scrollback, `cli` = classic line-based prompt) and save to `vibe-coder.env`
- `/yes` — auto-approve subsequent permission prompts
- `/yes assisted` — enable assisted execution mode (auto-approve safe commands via the decision model)
- `/no` — require manual approval (default)
- `/plan` — enter plan mode (writes restricted to `.vibe-coder/plans/`)
- `/plan <goal>` — enter plan mode and immediately start planning that goal
- `/code` — exit plan mode and return to coding mode
- `/approve` — exit plan mode and resume act mode in the same chat
- `/goal <objective>` — start an autonomous mission (the agent plans step-by-step with verification criteria, asks clarifying questions, and executes autonomously)
- `/mission` — show the agent's active mission (goal, status, continuation turns)
- `/mission start <goal>` — alias for `/goal <objective>`
- `/mission done [summary]` — mark the active mission complete from your side (e.g. you did the work yourself)
- `/mission cancel [reason]` — stop the mission without completing it (pauses the autonomous run)
- `/offline [on|off|status]` — toggle or set offline mode; blocks network tools (`WebSearch`, `WebFetch`, `HTTPRequest`) and external shell commands (curl, wget, etc., verified via the decision model or regex heuristics) while keeping `localhost` accessible
- `/webguard [on|off|status]` — toggle or inspect the experimental web-content prompt-injection guard (default on); fetched content is sanitized, flagged, and framed as untrusted data
- `/sandbox` — ask for confirmation and start an irreversible new empty virtual sandbox session (one-way copy of the folder into an ephemeral virtual workspace; host disks hidden; internet allowed unless `/offline`)
- `/sandbox [auto|on|off|status]` — inspect or change the OS-level shell sandbox mode (`auto`, `on`, or `off`) for a normal session before entering a virtual sandbox
- `/swarm <objective>` — decompose and run an adaptive local-first worker swarm: probes endpoint readiness/residency (skip with `VIBE_SWARM_SKIP_PROBE=1`), picks `parallel`/`phased`/`single-model`/`sequential` execution with role-ordered phases and anti-thrashing `CanonicalHostKey` scheduling, isolates `author` edits in conflict-free `git worktree`s (preserving branches/patches on conflict), enforces Plan/Review and per-call permission checks, and renders a compact overview card with profile badge and downgrade notes; `/swarm status` shows the latest run and `/swarm inspect <worker-id>` prints one worker's full output

### Git

- `/commit` — stage + commit current changes (LLM-suggested message)

### Clipboard

- `/paste <prompt>` — read the system clipboard and send its content to the agent along with your prompt. Automatically detects content type:
  - **Image** (screenshot, copied picture): attached so vision-capable models can see it. A persistent session keeps it in the session media dir; a temporal or isolated session keeps it in memory only and writes no file.
  - **Text** (code, errors, URLs): injected inline between `--- clipboard ---` delimiters.
  - **Files** (copied from Finder/Explorer): paths are listed so the agent can `Read` or `Bash` them.
  - **Empty**: a system note explains the clipboard is empty.
- `/image <prompt>` — alias for `/paste` with identical behavior.
- **Ctrl+G** — attach the clipboard image to the prompt you are typing, without a slash command. It works in the composer, in the live prompt box while a run is active (the image travels with the queued prompt, shown as `📎 1 image attached`) and in `/ui cli` (shown as a `🖼 imagen` chip). A terminal only pastes text, so this gesture reads the system clipboard directly. `Ctrl+V` does the same wherever the terminal forwards it, but many terminals do not: Konsole binds `Ctrl+V` to its own Paste and swallows the key even when the clipboard holds an image, which is why `Ctrl+G` is the documented gesture. `/image` always works too.

Requires platform clipboard tools: `pngpaste` on macOS (`brew install pngpaste`), `wl-paste`/`xclip` on Linux, or PowerShell on Windows (built-in).

### Misc

- `/mcp` — show the MCP servers this session connected to, grouped by the scope their config came from (`project` overwrites `global`), each with its state and tool count or the reason it failed
- `/mcp tools` — list the wrapped tool names (`mcp_<server>_<tool>`) every connected server exposes
- `/help` — show the command reference
- `/exit`, `/quit`, `/q`, `/bye` — save and exit (Ctrl+D also exits)
- Double-tap **ESC** — stop the running agent and return to the prompt
- **Ctrl+C** — cancel the current operation (press twice quickly to force-exit)

## Built-in Tool Notes

The agent exposes tools to the model through the system prompt. Users normally
do not call these directly, but their behavior affects speed and context usage:

- `Read` accepts `start_line`, `end_line`, `offset`, `limit`, and `max_bytes`
  for partial file reads. Without those parameters it reads the full file
  with line numbers. On image files (`.jpg`, `.png`, `.gif`, `.bmp`) it
  attaches the picture to the conversation instead (vision-capable models only).
- `ReadMany` reads several known files concurrently and returns each under its
  own header. It accepts `paths` (alias `file_paths`/`files`) plus optional
  `max_bytes` (per file) and `total_bytes` (combined cap).
- `DescribeImage` has a vision-capable model look at an image file and answer
  a `question` about it (second opinion or closer look; sidecar preferred).
  A focused `question` (e.g. "Is the Save button visible?") gets an answer to
  only that; omitting it asks for a thorough general description.
- `Screenshot` captures a monitor or the active window and has a vision model
  answer a `question` about it, so the agent can verify visual results of its
  own work. The capture is analyzed in memory and never saved to disk, the
  session, or the transcript. Params: `target` (`screen`/`window`), `monitor`
  (`all`/`current`/1-based number; screen only), `question`.
- `Write` creates or overwrites a file atomically (preserving an existing
  file's permission bits), with `append=true` to append. It accepts the common
  model aliases `path`/`filename` and `content`/`text` as well as the canonical
  `file_path`/`contents`; dangerous paths and protected directories are blocked,
  while symlinked directories that stay inside the workspace are allowed.
- `Edit` applies a replacement; the TUI renders a colored unified-diff preview.
  It accepts the canonical `file_path`/`old_string`/`new_string` plus common
  aliases such as `path`/`old_text`/`new_text`.
- `Glob` accepts `head_limit` to bound large file listings.
- `Grep` accepts `head_limit`, `offset`, `glob`, `output_mode`, `multiline`,
  `-i`, `-A`, `-B`, and `-C`.
- `Diagnostics` reports the language server's errors and warnings for one file
  as it is on disk: `file_path` is required and `severity`
  (`error`/`warning`/`info`/`hint`/`all`) filters the report to that level and
  worse. Read-only, so it works in plan/review mode and never asks permission.
  A clean file answers in one line, and when the server did not answer for the
  version just sent the result says so instead of reading as clean. Servers come
  from the workspace markers plus `PATH` (gopls, typescript-language-server,
  rust-analyzer, `ruff server`/`pylsp`); when none resolves the tool is not
  registered at all.
- `Bash` runs a shell command with cleaned environment and dangerous-pattern
  guards. `InteractiveBash` starts a persistent terminal session for
  multi-step CLI workflows.
- `WebFetch` and `WebSearch` fetch web content with SSRF protection.
- `HTTPRequest` performs a generic HTTP request (default `GET`) with optional
  headers/body and a bounded response size. It is what a mission should use to
  talk to an API such as ComfyUI instead of fragile `curl` shelling.
- `NotebookEdit` edits `.ipynb` cells by JSON round-trip.
- `TodoWrite` maintains a live task list that the TUI renders as a panel. With `/goal <objective>` (or `--goal` on CLI), the runtime continues turns autonomously across step caps and auto-completes once pending TODO items finish and the model delivers its summary. Paused work resumes from an empty Enter.
- `AskUserQuestion` pauses the agent to ask the user a multi-choice question.
- `SubAgent` and `ParallelAgents` spawn child agents with bounded fan-out.
- `Glob` and `Grep` skip heavy directories such as `.git`, `node_modules`,
  `vendor`, `dist`, `build`, `target`, and `.vibe-coder`.
- `Read`, `Glob`, and `Grep` respect cancellation, so ESC ESC or Ctrl+C can stop
  long file operations cleanly.

### File checkpoints and undo

In Git repositories, `Write` and `Edit` save a private pre-edit copy under the worktree's Git directory (`vibe-coder-checkpoints/`, files created with mode `0600`). Checkpoints support tracked, staged, untracked, ignored, and newly created files without changing the index or using `git stash`.

`GitUndo` restores the latest completed checkpoint for the repository only when the current file's contents and permissions still match the recorded post-edit state. Otherwise it reports a conflict and preserves both the file and checkpoint. Undoing a newly created file removes that file, not its parent directories. Existing files recover their original contents and permissions.

Checkpoint creation rejects paths outside the repository, Git metadata, symlink paths, and source files larger than 16 MiB. Post-edit files are limited to 32 MiB for checkpoint validation. Outside Git repositories, edits still work but no checkpoints are created. Pending copies from interrupted edits are retained for manual recovery and are not automatically restored. Stashes from older versions remain untouched and must be inspected manually; `GitUndo` no longer pops them.

## Vision

`vibe` detects at startup whether the active model advertises vision
capability (`/api/tags`) and tells the agent about it in the system prompt,
so it knows whether attached images actually reach it. `/status` and the
startup banner mark the model with the `vision` tag, and `/setmodel` re-checks
on every switch (and probes `/api/show` before binding any role model to
`vision`, rejecting models that only report text capabilities). The intro
only lists a `Vision` bullet when it adds something: binding the vision role
always shows it, while an unset one disappears once the `main`, `sidecar`, or
a vision-verified `rabbit` model can already see images.

With a vision-capable model (e.g. `llava`, `qwen2-vl`, `moondream`), ask
about pictures directly — `Read` on an image file attaches it:

```bash
./vibe --model llava
> review ./photos and organize them into subfolders by clothing color
```

### Borrowed vision (main model without vision)

When the main model cannot see, vibe resolves each image through one shared
vision fallback chain: **bound `vision` role → `sidecar` (when sidecar is
enabled and can see) → `main` (when it can see) → `fast`/`rabbit` (only when
explicitly bound and vision-verified)**. `DescribeImage` and `Screenshot`
try candidates in that order until one returns a non-empty description; if
main sees natively, outgoing user images also attach directly. A model that
errors at runtime falls through to the next candidate instead of failing the
whole image, and `/sidecar off` is respected (sidecar vision is skipped).
Vision descriptions are cached per model and per file/image revision.

For a closer look, a second opinion, or a follow-up about specific
details, the model can call `DescribeImage` with a question:

```bash
./vibe --model qwen3.5:9b --sidecar moondream
> read ./photos/jacket.png, then check the buttons closely
```

Rules and limits:

- Formats: `.jpg`, `.jpeg`, `.png`, `.gif`, `.bmp` (`.webp` and others are
  rejected with a clear error — convert first).
- Each file: max 15 MB on disk, downscaled to 1024 px (longest side) before
  sending, max 5 images per message.
- Images count toward compaction triggers and `/tokens` (1500 tokens each,
  proxy value) and reserve transcript budget, so big photo tasks compact
  like long text ones.
- The transcript stores a tiny `[image path=...]` marker; bytes resolve at
  send time and are cached per session, so `--resume` re-reads them from disk.
- The sidecar never receives images (summarization, condensation, and path
  disambiguation stay text-only).

### Screenshots

The `Screenshot` tool captures the screen or the active window and sends the
pixels straight to the vision routing (same model order as `DescribeImage`).
The capture never becomes a file the model or the session can see: it is
encoded in memory, answered as text, and forgotten — no transcript marker,
no leftover image.

Backends per platform:

- **Linux Wayland** — `grim` on Hyprland (`hyprctl` supplies monitor/window
  geometry) and Sway (`swaymsg`); `spectacle` on KDE; `gnome-screenshot` on
  GNOME. `spectacle` and `gnome-screenshot` only write files, so the capture
  goes through a private `0600` file in a fresh `0700` directory under
  `$XDG_RUNTIME_DIR` (tmpfs, i.e. RAM) that is deleted right after reading.
- **Linux X11** — ImageMagick `import` captures the root window or the active
  window (`xdotool`/`xprop` for the window id); monitor selections are cropped
  in memory using `xrandr --listmonitors` geometry.
- **Windows** — pure Go via `user32`/`gdi32` (`EnumDisplayMonitors`,
  `BitBlt`, `DwmGetWindowAttribute`); no external tools needed.
- **macOS** — `screencapture` (a temp file under `$TMPDIR`, removed after
  reading; `all` means the main display) plus `osascript` for the frontmost
  window bounds. Requires Screen Recording permission for the terminal app
  (System Settings → Privacy & Security → Screen Recording).

If no backend is available the tool fails with a clear error naming what to
install instead of guessing.

## RAG Usage

Build an index:

```bash
./vibe --rag-index ./somewhere
```

Run with RAG enabled:

```bash
./vibe --rag -p "Find where permissions are enforced"
```

Retrieval is hybrid when the `embedding` role is bound: chunks are ranked by
lexical token overlap and by embedding cosine similarity, then fused with
reciprocal rank fusion. Bind an encoder with `/setmodel embedding <number|name>`
(any model advertising the `embedding` capability, e.g. `nomic-embed-text`) and
point it at an endpoint with `/provider`. With no `embedding` role — or a
provider that cannot embed, such as an OpenAI-compatible one — the engine falls
back to lexical-only retrieval and never fails.

Indexing is incremental: each file's content hash is stored, so a re-run only
re-embeds the files that changed and prunes the ones that disappeared. Source
files are split at declaration boundaries (`func`, `type`, `class`, …) instead of
fixed windows, and chunks are embedded in batches through the provider's
`/api/embed`.

RAG is an optional build feature. To compile with RAG support:

```bash
go build -tags rag -o vibe ./cmd/vibe
```

## Development

### Running tests

```bash
# Default tests (no RAG)
go test ./...

# With RAG support
go test -tags rag ./...
```

Hermetic end-to-end scenarios (anti-loop with an in-process fake Ollama, and
the CLI flows) run inside `go test`. Longer, model/network-driven harnesses for
autonomous missions, web research, system tasks, and code editing live under
[`e2e/`](e2e/README.md) and are run manually; see that README for what each one
covers and how to run it.

### Helper scripts

| Script | Purpose |
|--------|---------|
| `install-dev.ps1` / `install-dev.sh` | Dev build + install with timestamp + short Git hash; the shell script also adds the Go bin directory to your `PATH` (skip that with `VIBE_NO_PATH=1`) |
| `run.ps1` / `run.sh` | Build + run with forwarded CLI flags |
| `release.ps1` / `release.sh` | Build + validate linux/amd64, linux/arm64, darwin/amd64, darwin/arm64, windows/amd64 archives and `checksums.txt`, then tag and publish the GitHub Release (replacing an existing one only after validation) |
| `build-all.ps1` / `build-all.sh` | Build-only: cross-compile the same archives + `checksums.txt` into `dist/` |

### Project layout

```
cmd/vibe/                # Entry point and CLI wiring
internal/
  agent/                 # Agent loop, chat orchestration, tool execution
  config/                # Config loader (defaults < file < env < CLI)
  git/                   # Git checkpoint + auto-test
  mcp/                   # MCP stdio JSON-RPC client
  ollama/                # Ollama HTTP client (streaming NDJSON)
  onboarding/            # First-run interactive setup
  permissions/           # Permission tiers, command gravity, in-session memory, persistence
  prompt/                # System prompt builder + instruction-file walk
  rag/                   # Optional SQLite RAG engine (build tag: rag)
  safety/                # Dangerous-command blocklist + env scrub
  session/               # Session persistence, compaction, project index
  sidecar/               # Sidecar model worker pool
  skills/                # Skill discovery (SKILL.md + flat .md) + catalog
  slash/                 # Slash command dispatcher
  terminal/              # Interactive Bash session manager
  tools/                 # Built-in tool registry + implementations
  tui/                   # Plain and hybrid TUI implementations
  version/               # Build-time version string
  watcher/               # File-change poller
```

## Architecture Overview

`vibe` is structured as a thin `cmd/` layer over focused `internal/`
packages:

1. **Config** (`internal/config`) loads settings with the precedence
   `defaults < vibe-coder.env < environment < CLI flags`.
2. **Agent** (`internal/agent`) runs the multi-turn loop over three cohesive
   internal subcomponents (`workState`, `turnGuards`, `wirePipeline`), keeping
   chat transport separate from send-time wire assembly and caching.
3. **Autonomous runner** (`internal/runner`) owns outer turn execution,
   empty-response retries, `/goal` mission loops, auto-continue, and step-cap
   wrap-up turns independently of `cmd/vibe`.
4. **Session & memory** (`internal/session`, `internal/contextfiles`,
   `internal/rag`, `internal/vmem`) follow a 3-layer model: pinned user
   instructions (`contextfiles`), working memory (`SessionNotes` + `TodoWrite`
   + resume checkpoint in JSONL), and bounded retrieval (`internal/rag` for
   workspace code + `internal/vmem` for archived session recall, sharing one
   token budget and unified post-edit invalidation).
5. **Tools** (`internal/tools`) register themselves into a central
   registry. The agent exposes their schemas to the model through the system
   prompt. MCP tools are discovered at startup — each server independently,
   best effort — and injected dynamically.
6. **TUI** (`internal/tui`) abstracts rendering behind a `UI` interface.
   `HybridUI` is the default (a Bubble Tea + Lipgloss composer over the plain
   transcript); `PlainUI` alone is the classic prompt, selected with `--cli`.
7. **LLM port & provider adapters** (`internal/llm`, `internal/ollama`,
   `internal/openai`) define provider-neutral interfaces (`Client`, `Embedder`,
   `ModelInspector`, `ToolSupportChecker`) and shared domain types in
   `internal/llm`, while `internal/ollama` (native NDJSON) and
   `internal/openai` (`/v1` SSE) act as pure backend adapters.
8. **Safety & OS sandbox** (`internal/safety`, `internal/sandbox`) enforce a
   strict environment allowlist (`CleanEnv`) and native OS isolation
   (macOS Seatbelt, Linux `bwrap`) across shell tools and auto-tests.
9. **Local-first swarm** (`internal/swarm`) coordinates typed workers
   (`reader`, `author`, `verifier`) with pre-flight `/api/ps` VRAM and
   warm-up probing (`probe.go`), adaptive phase scheduling and anti-thrashing
   `CanonicalHostKey` gating (`planner.go`, `scheduler.go`), conflict-free
   `git worktree` isolation with preserved patches on conflict, per-call
   permission enforcement, and compact overview cards with profile badges via
   `tui.SwarmReporter`.

## Contributing

Contributions are welcome. Please read [`CONTRIBUTING.md`](CONTRIBUTING.md)
for the development setup, coding conventions, and the pull-request
checklist. In short:

1. Fork the repository and create a topic branch.
2. Keep changes small, focused, and covered by tests.
3. Run `gofmt -l .`, `go vet ./...`, and `go test ./...` before opening a PR.
4. Describe the motivation and the behavior change in the PR body.

Bug reports and feature requests use the
[issue templates](https://github.com/jonathanhecl/vibe-coder/issues/new/choose).
This project follows the [Contributor Covenant](CODE_OF_CONDUCT.md) code of
conduct.

## Security

Please do not open public issues for security problems. See
[`SECURITY.md`](SECURITY.md) for supported versions and the private
reporting process.

## License

Released under the [MIT License](LICENSE).
