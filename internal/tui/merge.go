package tui

import (
	"context"
	"errors"
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/mpepping/ghpr/internal/githubapi"
)

const (
	// defaultRecheckDelay is the pause between asking GitHub again whether a
	// pull request can be merged. GitHub computes that in the background, and
	// only after somebody asks.
	defaultRecheckDelay = 2 * time.Second
	// mergeChecks bounds how often a batch asks before merging anyway.
	mergeChecks = 15
	// retargetChecks bounds how often a batch waits for GitHub to move a
	// stacked pull request to its new base.
	retargetChecks = 5
	// maxRechecks bounds how often the list re-queries unknown states.
	maxRechecks = 4
)

// skippedError explains why a batch left a pull request alone.
type skippedError struct{ reason string }

func (e skippedError) Error() string { return "skipped: " + e.reason }

func isSkipped(err error) bool {
	var skipped skippedError
	return errors.As(err, &skipped)
}

// mergeBatch merges related pull requests one by one, keeping track of what
// earlier merges mean for the later ones.
type mergeBatch struct {
	service   GitHubService
	relations map[string]relation
	delay     time.Duration
	included  map[string]bool
	outcomes  map[string]githubapi.MergeOutcome
	// merged holds the pull requests that landed, per repository.
	merged map[string][]githubapi.PullRequest
}

func (m Model) newMergeBatch(pulls []githubapi.PullRequest) *mergeBatch {
	batch := &mergeBatch{
		service:   m.service,
		relations: m.relations,
		delay:     m.recheckDelay,
		included:  make(map[string]bool, len(pulls)),
		outcomes:  make(map[string]githubapi.MergeOutcome, len(pulls)),
		merged:    make(map[string][]githubapi.PullRequest),
	}
	for _, pr := range pulls {
		batch.included[pr.Key()] = true
	}
	return batch
}

// merge merges pr, or returns a skippedError when an earlier result in the
// batch means that it cannot be merged now.
func (b *mergeBatch) merge(ctx context.Context, pr githubapi.PullRequest) (githubapi.MergeOutcome, error) {
	parent := b.relations[pr.Key()].parent
	if parent != nil && !b.included[parent.Key()] {
		parent = nil
	}
	if parent != nil {
		switch b.outcomes[parent.Key()] {
		case githubapi.MergeOutcomeMerged, githubapi.MergeOutcomeDryRun:
		case githubapi.MergeOutcomeScheduled:
			return "", skippedError{fmt.Sprintf("depends on #%d, which is still waiting to auto-merge", parent.Number)}
		default:
			return "", skippedError{fmt.Sprintf("depends on #%d, which was not merged", parent.Number)}
		}
	}

	behind := false
	if earlier := b.merged[pr.Repository()]; len(earlier) > 0 {
		state, err := b.awaitState(ctx, pr, parent)
		if err != nil {
			return "", err
		}
		if parent != nil && (state.BaseRef == "" || state.BaseRef == b.relations[pr.Key()].base) {
			return "", skippedError{fmt.Sprintf("#%d was merged, but this still targets its branch %s; delete that branch or change the base",
				parent.Number, b.relations[pr.Key()].base)}
		}
		if state.Mergeable == githubapi.MergeableConflicting {
			return "", skippedError{fmt.Sprintf("needs a rebase after %s", numbers(b.causes(pr, earlier)))}
		}
		behind = state.Behind
	}

	outcome, err := b.service.ApproveAndMerge(ctx, pr)
	// The merge itself can succeed while the clean-up after it fails.
	if err == nil || outcome == githubapi.MergeOutcomeMerged {
		b.outcomes[pr.Key()] = outcome
	}
	if outcome == githubapi.MergeOutcomeMerged {
		b.merged[pr.Repository()] = append(b.merged[pr.Repository()], pr)
	}
	if err != nil && behind {
		err = fmt.Errorf("%w (the branch is behind its base; press u to update it)", err)
	}
	return outcome, err
}

// awaitState waits until GitHub has worked out whether pr can be merged after
// the previous merge. If that takes too long it returns the last known state,
// and the merge is left to succeed or fail by itself.
func (b *mergeBatch) awaitState(ctx context.Context, pr githubapi.PullRequest, parent *githubapi.PullRequest) (githubapi.PullRequestState, error) {
	var state githubapi.PullRequestState
	for check := 1; check <= mergeChecks; check++ {
		select {
		case <-time.After(b.delay):
		case <-ctx.Done():
			return state, ctx.Err()
		}
		states, err := b.service.PullRequestStates(ctx, []githubapi.PullRequest{pr})
		if err != nil {
			// The state is only advisory, so a failed query must not block.
			if fresh, ok := states[pr.Key()]; ok {
				state = fresh
			}
			return state, ctx.Err()
		}
		state = states[pr.Key()]
		if parent != nil && state.BaseRef == b.relations[pr.Key()].base {
			if check >= retargetChecks {
				return state, nil
			}
			continue
		}
		if state.Mergeable != githubapi.MergeableUnknown {
			return state, nil
		}
	}
	return state, nil
}

// causes picks the earlier merges that most likely explain a conflict in pr.
func (b *mergeBatch) causes(pr githubapi.PullRequest, earlier []githubapi.PullRequest) []githubapi.PullRequest {
	related := b.relations[pr.Key()]
	suspects := make(map[string]bool, len(related.overlaps)+1)
	for _, other := range related.overlaps {
		suspects[other.Key()] = true
	}
	if related.parent != nil {
		suspects[related.parent.Key()] = true
	}
	var causes []githubapi.PullRequest
	for _, other := range earlier {
		if suspects[other.Key()] {
			causes = append(causes, other)
		}
	}
	if len(causes) == 0 {
		return earlier
	}
	return causes
}

// recheckStatesMsg asks for another look at pull requests whose mergeability
// GitHub had not computed yet.
type recheckStatesMsg struct {
	generation int
}

func (m Model) unknownPulls() []githubapi.PullRequest {
	var unknown []githubapi.PullRequest
	for _, pr := range m.pulls {
		state, loaded := m.states[pr.Key()]
		// An unknown build marks a failed query, which is reported instead.
		if loaded && state.Mergeable == githubapi.MergeableUnknown && state.Build != githubapi.BuildStatusUnknown {
			unknown = append(unknown, pr)
		}
	}
	return unknown
}

// scheduleRecheck re-queries unknown states after a pause, a bounded number of
// times per refresh.
func (m Model) scheduleRecheck() (Model, tea.Cmd) {
	if m.rechecks >= maxRechecks || len(m.unknownPulls()) == 0 {
		return m, nil
	}
	m.rechecks++
	generation := m.generation
	return m, tea.Tick(m.recheckDelay, func(time.Time) tea.Msg {
		return recheckStatesMsg{generation: generation}
	})
}

func (m Model) startRecheck(message recheckStatesMsg) (tea.Model, tea.Cmd) {
	// A query that is still running schedules the next recheck itself.
	if message.generation != m.generation || m.stateNext < len(m.stateQueue) {
		return m, nil
	}
	m.stateQueue = m.unknownPulls()
	m.stateNext = 0
	return m, m.loadNextStateBatch()
}

// forgetMergeability marks the remaining pull requests in repositories that
// just received a merge as unknown, because their earlier verdict is outdated.
func (m Model) forgetMergeability(results []actionResult) Model {
	touched := make(map[string]bool)
	for _, result := range results {
		if result.outcome == string(githubapi.MergeOutcomeMerged) {
			touched[result.pr.Repository()] = true
		}
	}
	if len(touched) == 0 {
		return m
	}
	m.rechecks = 0
	for _, pr := range m.pulls {
		if state, loaded := m.states[pr.Key()]; loaded && touched[pr.Repository()] {
			state.Mergeable = githubapi.MergeableUnknown
			state.Behind = false
			m.states[pr.Key()] = state
		}
	}
	return m
}
