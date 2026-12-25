package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mpepping/ghpr/internal/githubapi"
)

// relation describes how a pull request depends on the other loaded ones.
type relation struct {
	// base is the branch the pull request merged into when it was loaded.
	base string
	// parent is the pull request this one is stacked on: its base branch is the
	// parent's head branch.
	parent *githubapi.PullRequest
	// overlaps are pull requests into the same base that change the same
	// files. Merging one of them may put this one in conflict.
	overlaps []githubapi.PullRequest
	// shared lists the files behind overlaps.
	shared []string
}

// findRelations derives the relations between pull requests whose state is
// known. It only sees loaded pull requests.
func findRelations(pulls []githubapi.PullRequest, states map[string]githubapi.PullRequestState) map[string]relation {
	type branch struct{ repository, name string }
	type changedFile struct {
		base branch
		path string
	}

	heads := make(map[branch]githubapi.PullRequest)
	editors := make(map[changedFile][]githubapi.PullRequest)
	for _, pr := range pulls {
		state := states[pr.Key()]
		// A pull request from the default branch, such as a release, is not
		// something every other pull request in the repository depends on.
		if state.HeadRef != "" && state.HeadRef != state.DefaultBranch && !state.Fork {
			head := branch{pr.Repository(), state.HeadRef}
			if _, taken := heads[head]; !taken {
				heads[head] = pr
			}
		}
		for _, path := range state.Files {
			file := changedFile{branch{pr.Repository(), state.BaseRef}, path}
			editors[file] = append(editors[file], pr)
		}
	}

	relations := make(map[string]relation, len(pulls))
	for _, pr := range pulls {
		state, loaded := states[pr.Key()]
		if !loaded {
			continue
		}
		base := branch{pr.Repository(), state.BaseRef}
		found := relation{base: state.BaseRef}
		if parent, ok := heads[base]; ok && parent.Key() != pr.Key() {
			found.parent = &parent
		}

		seen := map[string]bool{pr.Key(): true}
		for _, path := range state.Files {
			others := editors[changedFile{base, path}]
			if len(others) < 2 {
				continue
			}
			found.shared = append(found.shared, path)
			for _, other := range others {
				if !seen[other.Key()] {
					seen[other.Key()] = true
					found.overlaps = append(found.overlaps, other)
				}
			}
		}
		relations[pr.Key()] = found
	}
	return relations
}

// parentsFirst orders stacked pull requests after the one they depend on and
// otherwise keeps the given order.
func parentsFirst(pulls []githubapi.PullRequest, relations map[string]relation) []githubapi.PullRequest {
	included := make(map[string]bool, len(pulls))
	for _, pr := range pulls {
		included[pr.Key()] = true
	}

	ordered := make([]githubapi.PullRequest, 0, len(pulls))
	visited := make(map[string]bool, len(pulls))
	var visit func(githubapi.PullRequest)
	visit = func(pr githubapi.PullRequest) {
		if visited[pr.Key()] {
			return
		}
		visited[pr.Key()] = true
		if parent := relations[pr.Key()].parent; parent != nil && included[parent.Key()] {
			visit(*parent)
		}
		ordered = append(ordered, pr)
	}
	for _, pr := range pulls {
		visit(pr)
	}
	return ordered
}

// renderDependency summarises the most important relation in one cell. The
// footer spells out all of them for the highlighted pull request.
func (m Model) renderDependency(pr githubapi.PullRequest, width int) string {
	state, loaded := m.states[pr.Key()]
	if !loaded {
		return padRight(helpStyle.Render("·"), width)
	}
	related := m.relations[pr.Key()]
	switch {
	case related.parent != nil:
		return padRight(warnStyle.Render(clamp(fmt.Sprintf("↳%d", related.parent.Number), width)), width)
	case needsUpdate(state):
		return padRight(buildFailureStyle.Render("↻"), width)
	case len(related.overlaps) > 0:
		return padRight(buildPendingStyle.Render(clamp(fmt.Sprintf("~%d", len(related.overlaps)), width)), width)
	default:
		return padRight(helpStyle.Render("–"), width)
	}
}

func needsUpdate(state githubapi.PullRequestState) bool {
	return state.Behind || state.Mergeable == githubapi.MergeableConflicting
}

// dependencyLabel explains the DEP column. It is empty without relations.
func (m Model) dependencyLabel(pr githubapi.PullRequest) string {
	state := m.states[pr.Key()]
	related := m.relations[pr.Key()]

	var parts []string
	if related.parent != nil {
		parts = append(parts, fmt.Sprintf("↳ depends on #%d", related.parent.Number))
	}
	if state.Mergeable == githubapi.MergeableConflicting {
		parts = append(parts, "↻ conflicts, needs a rebase on "+branchName(state.BaseRef))
	} else if state.Behind {
		parts = append(parts, "↻ needs an update from "+branchName(state.BaseRef))
	}
	if len(related.overlaps) > 0 {
		parts = append(parts, fmt.Sprintf("~ shares files with %s: %s", numbers(related.overlaps), abbreviate(related.shared)))
	}
	return strings.Join(parts, " · ")
}

func branchName(name string) string {
	if name == "" {
		return "its base"
	}
	return name
}

func numbers(pulls []githubapi.PullRequest) string {
	names := make([]string, 0, len(pulls))
	for _, pr := range pulls {
		names = append(names, fmt.Sprintf("#%d", pr.Number))
	}
	return abbreviate(names)
}

func abbreviate(values []string) string {
	const limit = 4
	if len(values) <= limit {
		return strings.Join(values, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(values[:limit], ", "), len(values)-limit)
}

// mergeWarnings lists what may go wrong when the selection is merged in one go.
func (m Model) mergeWarnings(selected []githubapi.PullRequest) []string {
	included := make(map[string]bool, len(selected))
	for _, pr := range selected {
		included[pr.Key()] = true
	}
	isIncluded := func(pr githubapi.PullRequest) bool { return included[pr.Key()] }

	overlapping, stacked, behind := 0, 0, 0
	var warnings []string
	for _, pr := range selected {
		related := m.relations[pr.Key()]
		if slices.ContainsFunc(related.overlaps, isIncluded) {
			overlapping++
		}
		if m.states[pr.Key()].Behind {
			behind++
		}
		if related.parent == nil {
			continue
		}
		if included[related.parent.Key()] {
			stacked++
		} else {
			warnings = append(warnings, fmt.Sprintf("! #%d depends on #%d, which is not selected; it would merge into %s",
				pr.Number, related.parent.Number, branchName(related.base)))
		}
	}
	if len(warnings) > 3 {
		warnings = append(warnings[:3], fmt.Sprintf("! …and %d more that depend on an unselected pull request", len(warnings)-3))
	}
	if stacked > 0 {
		warnings = append(warnings, fmt.Sprintf("↳ %d stacked pull request(s) merge after the one they depend on", stacked))
	}
	if behind > 0 {
		warnings = append(warnings, fmt.Sprintf("↻ %d selected pull request(s) need an update from their base first", behind))
	}
	if overlapping > 0 {
		warnings = append(warnings, fmt.Sprintf("~ %d selected pull request(s) change the same files; later ones may conflict and be skipped", overlapping))
	}
	return warnings
}
