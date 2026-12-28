package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/mpepping/ghpr/internal/githubapi"
)

func pull(number int) githubapi.PullRequest {
	return githubapi.PullRequest{Owner: "acme", Repo: "app", Number: number, Title: "Change", URL: "u"}
}

func state(base, head string, files ...string) githubapi.PullRequestState {
	return githubapi.PullRequestState{
		Build: githubapi.BuildStatusSuccess, Mergeable: githubapi.MergeableClean,
		BaseRef: base, HeadRef: head, DefaultBranch: "main", Files: files,
	}
}

// scriptedService returns queued states one by one and repeats the last one.
type scriptedService struct {
	fakeService
	script  map[string][]githubapi.PullRequestState
	outcome map[string]githubapi.MergeOutcome
	queries int
}

func (s *scriptedService) PullRequestStates(_ context.Context, pulls []githubapi.PullRequest) (map[string]githubapi.PullRequestState, error) {
	s.queries++
	result := make(map[string]githubapi.PullRequestState)
	for _, pr := range pulls {
		queue := s.script[pr.Key()]
		if len(queue) == 0 {
			continue
		}
		result[pr.Key()] = queue[0]
		if len(queue) > 1 {
			s.script[pr.Key()] = queue[1:]
		}
	}
	return result, nil
}

func (s *scriptedService) ApproveAndMerge(ctx context.Context, pr githubapi.PullRequest) (githubapi.MergeOutcome, error) {
	outcome, err := s.fakeService.ApproveAndMerge(ctx, pr)
	if scripted, ok := s.outcome[pr.Key()]; ok && err == nil {
		return scripted, nil
	}
	return outcome, err
}

// modelWithStates selects every pull request and loads the given states.
func modelWithStates(t *testing.T, service GitHubService, states map[int]githubapi.PullRequestState, order ...int) Model {
	t.Helper()
	var pulls []githubapi.PullRequest
	byKey := make(map[string]githubapi.PullRequestState)
	var keys []string
	for _, number := range order {
		pr := pull(number)
		pulls = append(pulls, pr)
		keys = append(keys, pr.Key())
		byKey[pr.Key()] = states[number]
	}
	model := newTestModelWith(service, pulls)
	model = updateModel(t, model, statesLoadedMsg{generation: model.generation, keys: keys, states: byKey})
	for _, key := range keys {
		model.selected[key] = true
	}
	return model
}

// mergeAll merges the selection through the UI.
func mergeAll(t *testing.T, model Model) Model {
	t.Helper()
	model = updateModel(t, model, key("m"))
	model = updateModel(t, model, key("y"))
	for step := 0; step < 20 && model.mode == modeRunning; step++ {
		model = updateModel(t, model, <-model.batchEvents)
	}
	if model.mode == modeRunning {
		t.Fatal("batch did not finish")
	}
	return model
}

func TestFindRelations(t *testing.T) {
	t.Parallel()

	fork := state("main", "patch", "README.md")
	fork.Fork = true
	pulls := []githubapi.PullRequest{pull(1), pull(2), pull(3), pull(4), pull(5), pull(6)}
	relations := findRelations(pulls, map[string]githubapi.PullRequestState{
		"acme/app#1": state("main", "api", "go.mod", "api.go"),
		"acme/app#2": state("api", "client", "go.mod"),  // stacked on #1
		"acme/app#3": state("main", "bump", "go.mod"),   // overlaps #1, but not #2
		"acme/app#4": state("release", "main", "a.txt"), // a release is nobody's parent
		"acme/app#5": fork,
		"acme/app#6": state("patch", "other"), // same name as the fork's branch
	})

	if parent := relations["acme/app#2"].parent; parent == nil || parent.Number != 1 {
		t.Errorf("#2 parent = %v, want #1", parent)
	}
	for _, number := range []int{1, 3, 4, 5, 6} {
		if parent := relations[pull(number).Key()].parent; parent != nil {
			t.Errorf("#%d parent = #%d, want none", number, parent.Number)
		}
	}
	if got := numbers(relations["acme/app#1"].overlaps); got != "#3" {
		t.Errorf("#1 overlaps = %q, want #3", got)
	}
	if got := relations["acme/app#1"].shared; !slices.Equal(got, []string{"go.mod"}) {
		t.Errorf("#1 shared files = %v", got)
	}
	if got := relations["acme/app#2"].overlaps; len(got) != 0 {
		t.Errorf("#2 overlaps = %v, want none for a different base", got)
	}
}

func TestParentsFirstHandlesChainsAndCycles(t *testing.T) {
	t.Parallel()

	one, two, three := pull(1), pull(2), pull(3)
	chain := map[string]relation{two.Key(): {parent: &one}, three.Key(): {parent: &two}}
	if got := numbers(parentsFirst([]githubapi.PullRequest{three, two, one}, chain)); got != "#1, #2, #3" {
		t.Errorf("order = %s", got)
	}
	cycle := map[string]relation{one.Key(): {parent: &two}, two.Key(): {parent: &one}}
	if got := parentsFirst([]githubapi.PullRequest{one, two}, cycle); len(got) != 2 {
		t.Errorf("cycle order = %v", got)
	}
}

func TestDependencyColumnFooterAndConfirmation(t *testing.T) {
	t.Parallel()

	conflicting := state("main", "old", "other.go")
	conflicting.Mergeable = githubapi.MergeableConflicting
	model := modelWithStates(t, &fakeService{}, map[int]githubapi.PullRequestState{
		1: state("main", "api", "go.mod"),
		2: state("api", "client"),
		3: state("main", "bump", "go.mod"),
		4: conflicting,
	}, 1, 2, 3, 4)
	model = updateModel(t, model, tea.WindowSizeMsg{Width: 120, Height: 30})

	for index, want := range []string{"~1", "↳1", "~1", "↻"} {
		if row := model.renderRow(index); !strings.Contains(row, want) {
			t.Errorf("row %d is missing %q: %s", index, want, row)
		}
	}
	if view := model.View(); !strings.Contains(view, "shares files with #3: go.mod") {
		t.Errorf("footer does not explain the overlap:\n%s", view)
	}

	view := updateModel(t, model, key("m")).View()
	for _, want := range []string{"1 stacked pull request(s) merge after", "2 selected pull request(s) change the same files"} {
		if !strings.Contains(view, want) {
			t.Errorf("confirmation is missing %q:\n%s", want, view)
		}
	}

	delete(model.selected, "acme/app#1")
	view = updateModel(t, model, key("m")).View()
	if !strings.Contains(view, "#2 depends on #1, which is not selected; it would merge into api") {
		t.Errorf("confirmation does not warn about the unselected parent:\n%s", view)
	}
}

func TestBatchWaitsForRecheckAndSkipsConflicts(t *testing.T) {
	t.Parallel()

	unknown := state("main", "b", "go.mod")
	unknown.Mergeable = githubapi.MergeableUnknown
	conflicting := state("main", "c", "go.mod")
	conflicting.Mergeable = githubapi.MergeableConflicting
	service := &scriptedService{script: map[string][]githubapi.PullRequestState{
		"acme/app#2": {unknown, unknown, state("main", "b", "go.mod")},
		"acme/app#3": {conflicting},
	}}
	model := modelWithStates(t, service, map[int]githubapi.PullRequestState{
		1: state("main", "a", "go.mod"),
		2: state("main", "b", "go.mod"),
		3: state("main", "c", "go.mod"),
	}, 1, 2, 3)
	model = mergeAll(t, model)

	if want := []string{"acme/app#1", "acme/app#2"}; !slices.Equal(service.merged, want) {
		t.Fatalf("merge attempts = %v, want %v", service.merged, want)
	}
	if service.queries != 4 {
		t.Errorf("state queries = %d, want 4", service.queries)
	}
	if !strings.Contains(model.status, "2 merged, 1 skipped") {
		t.Errorf("status = %q", model.status)
	}
	if got := model.log[len(model.log)-1].message; !strings.Contains(got, "#3: skipped: needs a rebase after #1, #2") {
		t.Errorf("log = %q", got)
	}
	if !model.selected["acme/app#3"] {
		t.Error("the skipped pull request should remain selected")
	}
}

func TestBatchMergesStackInOrder(t *testing.T) {
	t.Parallel()

	stack := map[int]githubapi.PullRequestState{1: state("main", "api"), 2: state("api", "client")}
	for name, test := range map[string]struct {
		child   []githubapi.PullRequestState
		outcome githubapi.MergeOutcome
		fail    error
		merged  int
		want    string
	}{
		"retargeted by GitHub": {
			child:   []githubapi.PullRequestState{state("api", "client"), state("main", "client")},
			outcome: githubapi.MergeOutcomeMerged, merged: 2, want: "2 merged",
		},
		"parent branch kept": {
			child:   []githubapi.PullRequestState{state("api", "client")},
			outcome: githubapi.MergeOutcomeMerged, merged: 1, want: "1 merged, 1 skipped",
		},
		"parent still waiting": {
			outcome: githubapi.MergeOutcomeScheduled, merged: 1, want: "1 auto-merge enabled, 1 skipped",
		},
		"parent failed": {
			fail: errors.New("boom"), merged: 1, want: "1 skipped, 1 failed",
		},
		"dry run": {
			outcome: githubapi.MergeOutcomeDryRun, merged: 2, want: "2 dry run",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service := &scriptedService{
				fakeService: fakeService{fail: map[string]error{"acme/app#1": test.fail}},
				script:      map[string][]githubapi.PullRequestState{"acme/app#2": test.child},
				outcome:     map[string]githubapi.MergeOutcome{"acme/app#1": test.outcome},
			}
			if test.outcome == githubapi.MergeOutcomeDryRun {
				service.outcome["acme/app#2"] = test.outcome
			}
			// The child is listed first, as the most recently updated one.
			model := mergeAll(t, modelWithStates(t, service, stack, 2, 1))
			if service.merged[0] != "acme/app#1" || len(service.merged) != test.merged {
				t.Errorf("merge attempts = %v, want %d starting with the parent", service.merged, test.merged)
			}
			if !strings.Contains(model.status, test.want) {
				t.Errorf("status = %q, want %q", model.status, test.want)
			}
		})
	}
}

func TestUnknownStatesAreRechecked(t *testing.T) {
	t.Parallel()

	unknown := state("main", "a")
	unknown.Mergeable = githubapi.MergeableUnknown
	service := &scriptedService{script: map[string][]githubapi.PullRequestState{
		"acme/app#1": {unknown, unknown, state("main", "a")},
	}}
	model := newTestModelWith(service, []githubapi.PullRequest{pull(1)})

	command := model.loadNextStateBatch()
	for step := 0; command != nil && step < 20; step++ {
		var updated tea.Model
		updated, command = model.Update(command())
		model = updated.(Model)
	}
	if got := model.states["acme/app#1"].Mergeable; got != githubapi.MergeableClean {
		t.Errorf("mergeable = %q after rechecks, want mergeable", got)
	}

	// A state that never settles must not be queried forever.
	service.script["acme/app#1"] = []githubapi.PullRequestState{unknown}
	service.queries = 0
	updated, command := model.Update(pullsLoadedMsg{pulls: []githubapi.PullRequest{pull(1)}})
	model = updated.(Model)
	for step := 0; command != nil && step < 50; step++ {
		updated, command = model.Update(command())
		model = updated.(Model)
	}
	if command != nil || service.queries != 1+maxRechecks {
		t.Errorf("queries = %d, want %d", service.queries, 1+maxRechecks)
	}
}
