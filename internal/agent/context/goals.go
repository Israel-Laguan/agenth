package context

import (
	"context"
	"log/slog"
	"sync"

	"agentd/internal/models"
)

// DefaultStallThreshold is the number of turns with < 10% progress
// before a goal is considered stalled. It is intentionally above
// config.DefaultMaxToolIterations (10) so a full tool-heavy burst is
// less likely to trigger a stall handoff before progress markers appear.
const DefaultStallThreshold = 25

// AgentGoal lives in models (T-066/T-082); this alias keeps the harness
// compiling unchanged until it leaves.
type AgentGoal = models.AgentGoal

// GoalTracker manages goal lifecycle within an agentic session.
type GoalTracker struct {
	mu             sync.Mutex
	goal           *AgentGoal
	stallThreshold int
	taskID         string
	projectID      string
	store          CriteriaUpdater
}

// CriteriaUpdater is the minimal store interface needed to persist
// completed success criteria. It is satisfied by *kanban.Store.
type CriteriaUpdater interface {
	UpdateCriteriaMet(ctx context.Context, id string, met []string) error
}

// GoalTrackerOption configures a GoalTracker.
type GoalTrackerOption func(*GoalTracker)

// WithStallThreshold overrides the default stall threshold.
func WithStallThreshold(threshold int) GoalTrackerOption {
	return func(gt *GoalTracker) {
		if threshold > 0 {
			gt.stallThreshold = threshold
		}
	}
}

// WithCriteriaStore wires a CriteriaUpdater so that AfterTurn persists
// CompletedCriteria to the database after each turn.
func WithCriteriaStore(s CriteriaUpdater) GoalTrackerOption {
	return func(gt *GoalTracker) {
		gt.store = s
	}
}

// NewGoalTracker creates a GoalTracker for the given task.
func NewGoalTracker(taskID, projectID string, opts ...GoalTrackerOption) *GoalTracker {
	gt := &GoalTracker{
		stallThreshold: DefaultStallThreshold,
		taskID:         taskID,
		projectID:      projectID,
	}
	for _, o := range opts {
		o(gt)
	}
	return gt
}

// SetGoal initialises the tracker with a goal. Calling SetGoal again
// replaces the existing goal.
func (gt *GoalTracker) SetGoal(goal AgentGoal) {
	gt.mu.Lock()
	defer gt.mu.Unlock()
	snap := goal
	snap.SuccessCriteria = append([]string(nil), goal.SuccessCriteria...)
	snap.Constraints = append([]string(nil), goal.Constraints...)
	snap.CompletedCriteria = append([]string(nil), goal.CompletedCriteria...)
	snap.BlockedCriteria = append([]string(nil), goal.BlockedCriteria...)
	gt.goal = &snap
}

// Goal returns a snapshot of the current goal, or nil if none is set.
func (gt *GoalTracker) Goal() *AgentGoal {
	gt.mu.Lock()
	defer gt.mu.Unlock()
	if gt.goal == nil {
		return nil
	}
	snap := *gt.goal
	snap.SuccessCriteria = append([]string(nil), gt.goal.SuccessCriteria...)
	snap.Constraints = append([]string(nil), gt.goal.Constraints...)
	snap.CompletedCriteria = append([]string(nil), gt.goal.CompletedCriteria...)
	snap.BlockedCriteria = append([]string(nil), gt.goal.BlockedCriteria...)
	return &snap
}

// AfterTurn is called after each agentic loop iteration. It increments
// TurnsActive, applies the model's reported progress, and checks for
// stall conditions. Returns true if the goal is stalled.
func (gt *GoalTracker) AfterTurn(ctx context.Context, completed, blocked []string) bool {
	gt.mu.Lock()
	if gt.goal == nil {
		gt.mu.Unlock()
		return false
	}

	gt.goal.TurnsActive++
	gt.goal.MarkCompleted(completed)
	gt.goal.MarkBlocked(blocked)
	stalled := gt.goal.IsStalled(gt.stallThreshold)
	met := append([]string(nil), gt.goal.CompletedCriteria...)
	store := gt.store
	taskID := gt.taskID
	gt.mu.Unlock()

	if store != nil && len(met) > 0 {
		if err := store.UpdateCriteriaMet(ctx, taskID, met); err != nil {
			slog.Warn("failed to persist criteria_met", "task_id", taskID, "error", err)
		}
	}

	return stalled
}
