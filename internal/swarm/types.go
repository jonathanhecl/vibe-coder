// Package swarm provides a local-first, hub-and-spoke multi-agent orchestrator
// designed for single-GPU and multi-host local inference. It routes readers and
// verifiers to a fast/speed model tier, isolates concurrent authors in git
// worktrees, schedules inference per endpoint to prevent VRAM thrashing, and
// publishes compact overview snapshots to an Observer without streaming raw
// worker tokens.
package swarm

import (
	"strings"
	"time"
)

// Role identifies the capability boundary assigned to a swarm worker.
type Role string

const (
	RoleReader   Role = "reader"
	RoleAuthor   Role = "author"
	RoleVerifier Role = "verifier"
)

// ParseRole normalizes a user- or model-supplied role name.
func ParseRole(raw string) (Role, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "reader", "research", "researcher", "explorer":
		return RoleReader, true
	case "author", "writer", "coder", "editor":
		return RoleAuthor, true
	case "verifier", "tester", "verify", "check":
		return RoleVerifier, true
	default:
		return "", false
	}
}

// ModelTier selects which model endpoint runs a worker.
type ModelTier string

const (
	TierAuto  ModelTier = "auto"
	TierSpeed ModelTier = "speed"
	TierMain  ModelTier = "main"
)

// ParseModelTier normalizes a model routing tier.
func ParseModelTier(raw string) (ModelTier, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return TierAuto, true
	case "speed", "fast", "sidecar":
		return TierSpeed, true
	case "main", "primary", "strong":
		return TierMain, true
	default:
		return "", false
	}
}

// ExecutionProfile identifies the scheduling strategy chosen for a swarm batch.
type ExecutionProfile string

const (
	ProfileParallel    ExecutionProfile = "parallel"
	ProfilePhased      ExecutionProfile = "phased"
	ProfileSingleModel ExecutionProfile = "single-model"
	ProfileSequential  ExecutionProfile = "sequential"
)

// WorkerState describes a worker's lifecycle phase.
type WorkerState string

const (
	StateQueued    WorkerState = "queued"
	StateRunning   WorkerState = "running"
	StateDone      WorkerState = "done"
	StateFailed    WorkerState = "failed"
	StateCancelled WorkerState = "cancelled"
)

// TaskSpec defines one bounded task handed to a swarm worker.
type TaskSpec struct {
	ID       string
	Role     Role
	Title    string
	Prompt   string
	Tier     ModelTier
	MaxTurns int
}

// WorkerStatus is the overview-friendly status record of one worker.
type WorkerStatus struct {
	ID           string
	Role         Role
	Title        string
	Tier         ModelTier
	OrigTier     ModelTier
	ModelName    string
	State        WorkerState
	Activity     string
	Isolated     bool
	Worktree     string
	ChangedFiles []string
	StartedAt    time.Time
	FinishedAt   time.Time
	Output       string
	Err          string
	Turns        int
}

// Elapsed returns the worker's run duration (or elapsed so far while running).
func (w WorkerStatus) Elapsed(now time.Time) time.Duration {
	if w.StartedAt.IsZero() {
		return 0
	}
	if !w.FinishedAt.IsZero() {
		return w.FinishedAt.Sub(w.StartedAt)
	}
	if now.IsZero() {
		now = time.Now()
	}
	return now.Sub(w.StartedAt)
}

// Snapshot is an immutable view of a swarm batch suitable for UI rendering.
type Snapshot struct {
	Goal        string
	Active      bool
	Profile     string
	PlanNote    string
	Phase       int
	TotalPhases int
	StartedAt   time.Time
	FinishedAt  time.Time
	Workers     []WorkerStatus
	DoneCount   int
	TotalCount  int
	FailedCount int
}

// Elapsed returns total elapsed time for the swarm batch.
func (s Snapshot) Elapsed(now time.Time) time.Duration {
	if s.StartedAt.IsZero() {
		return 0
	}
	if !s.FinishedAt.IsZero() {
		return s.FinishedAt.Sub(s.StartedAt)
	}
	if now.IsZero() {
		now = time.Now()
	}
	return now.Sub(s.StartedAt)
}

// Observer receives overview snapshots whenever swarm worker state changes.
type Observer func(Snapshot)
