package codegen

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.uber.org/mock/gomock"

	"github.com/GreenOnGrey/hammurapi-core/internal/cycledata"
	"github.com/GreenOnGrey/hammurapi-core/internal/domain"
	"github.com/GreenOnGrey/hammurapi-core/internal/platform/git"
	gmocks "github.com/GreenOnGrey/hammurapi-core/internal/platform/git/mocks"
)

func commitDescription() *Description {
	return &Description{Type: TaskImplement, Branch: "hammurapi/FTR.FMS.CAR-0005/booking", Feature: "FTR.FMS.CAR-0005",
		FeatureTitle: "Usage", Service: "booking", Autonomy: domain.AutonomyPR}
}

func noPauses(t *testing.T) {
	t.Helper()
	old := newBranchRetries
	newBranchRetries = []time.Duration{0, 0, 0}
	t.Cleanup(func() { newBranchRetries = old })
}

// FTR.HMR.DEV-0004 qa GIT-01, PRT-01: a 404 right after the branch is created is retried, and the PR keeps the title of Hammurapi.
func TestCommitRetriesNotFoundOnNewBranch(t *testing.T) {
	noPauses(t)
	ctx := context.Background()
	d := commitDescription()
	p := gmocks.NewMockProvider(gomock.NewController(t))
	changes := []git.FileChange{{Path: "a.go", Content: []byte("package a")}}
	gomock.InOrder(
		p.EXPECT().DefaultBranch(ctx, "tok").Return("main", nil),
		p.EXPECT().BranchHead(ctx, "tok", d.Branch).Return("", git.ErrNotFound),
		p.EXPECT().BranchHead(ctx, "tok", "main").Return("base", nil),
		p.EXPECT().CreateBranch(ctx, "tok", d.Branch, "base").Return(nil),
		p.EXPECT().Commit(ctx, "tok", d.Branch, gomock.Any(), changes).Return("", git.ErrNotFound),
		p.EXPECT().Commit(ctx, "tok", d.Branch, gomock.Any(), changes).Return("c1", nil),
		p.EXPECT().FindOpenPR(ctx, "tok", d.Branch).Return(nil, git.ErrNotFound),
		p.EXPECT().CreatePR(ctx, "tok", d.Branch, "main", "FTR.FMS.CAR-0005 booking: Usage", gomock.Any()).
			Return(&git.PR{Number: 7, URL: "u"}, nil),
	)
	res := commit(ctx, p, "tok", d, Result{Summary: "I'll start by exploring the repository"}, changes, "done")
	if res.Status != "succeeded" || res.HeadSHA != "c1" || res.PRNumber != 7 {
		t.Fatalf("result: %+v", res)
	}
	if res.PRTitle != "FTR.FMS.CAR-0005 booking: Usage" {
		t.Fatalf("PR title: %q", res.PRTitle)
	}
	// FTR.HMR.DEV-0004 qa LOG-03: the steps of Hammurapi for the log, the head of the branch for a retry
	if got := stepsOf(res); got != "branch:ok commit:ok pr:ok" || res.BranchHead != "c1" {
		t.Fatalf("steps %s, head %s", got, res.BranchHead)
	}
}

func stepsOf(r Result) string {
	var b []string
	for _, s := range r.Steps {
		b = append(b, s.Step+":"+s.Status)
	}
	return strings.Join(b, " ")
}

// FTR.HMR.DEV-0004 qa GIT-02: on an existing branch a 404 is not a lag; the error names the branch and the answer.
func TestCommitNotFoundOnExistingBranch(t *testing.T) {
	noPauses(t)
	ctx := context.Background()
	d := commitDescription()
	p := gmocks.NewMockProvider(gomock.NewController(t))
	changes := []git.FileChange{{Path: "a.go", Content: []byte("package a")}}
	gomock.InOrder(
		p.EXPECT().DefaultBranch(ctx, "tok").Return("main", nil),
		p.EXPECT().BranchHead(ctx, "tok", d.Branch).Return("head", nil),
		p.EXPECT().Commit(ctx, "tok", d.Branch, gomock.Any(), changes).Return("", errors.Join(errors.New("create the tree"), git.ErrNotFound)),
	)
	res := commit(ctx, p, "tok", d, Result{}, changes, "done")
	if res.Status != "failed" || res.ErrorClass != ClassGit {
		t.Fatalf("result: %+v", res)
	}
	for _, want := range []string{"commit to " + d.Branch, "create the tree", "HTTP 404"} {
		if !strings.Contains(res.Error, want) {
			t.Fatalf("error %q lacks %q", res.Error, want)
		}
	}
	if strings.Contains(res.Error, "git: not found") {
		t.Fatalf("error reads as a missing binary: %q", res.Error)
	}
	if got := stepsOf(res); got != "branch:ok commit:failed" || res.BranchHead != "head" || !strings.Contains(res.Steps[1].Detail, "create the tree") {
		t.Fatalf("LOG-03 steps %s, head %s", got, res.BranchHead)
	}
}

// FTR.HMR.SPEC-0005 qa TCS-09: the cases of the service are to write, the cases of other services are for reference.
func TestPromptSplitsTestCasesByService(t *testing.T) {
	d := commitDescription()
	d.Service = "nabu-web"
	d.TestCases = []cycledata.TestCase{{ID: "TCS-10", Level: "E", ReqIDs: []string{"R2"}, Title: "Screen"},
		{ID: "CTR-01", Level: "I", ReqIDs: []string{"R3"}, Title: "Contract", Services: []string{"nabu-core", "nabu-web"}}}
	d.OtherTestCases = []cycledata.TestCase{{ID: "MIG-01", Level: "I", ReqIDs: []string{"R1"}, Title: "Migration", Services: []string{"nabu-core"}}}
	p := Prompt(d)
	mine := strings.Index(p, "Test cases — put the ID")
	other := strings.Index(p, "Test cases of other services, for reference only")
	if mine < 0 || other < mine {
		t.Fatalf("blocks: mine %d, other %d", mine, other)
	}
	if strings.Contains(p[mine:other], "MIG-01") || !strings.Contains(p[mine:other], "CTR-01") || !strings.Contains(p[other:], "MIG-01 [nabu-core]") {
		t.Fatalf("prompt:\n%s", p[mine:])
	}
}

// FTR.HMR.DEV-0004 qa RTC-02, RTC-05, RTC-06: «Повторить коммит» commits the kept changes onto the head the
// failed attempt left, refuses a branch that moved, creates a branch that is missing.
func TestRetrySteps(t *testing.T) {
	noPauses(t)
	ctx := context.Background()
	d := commitDescription()
	changes := []git.FileChange{{Path: "a.go", Content: []byte("package a")}}
	prev := Result{Summary: "done", BranchHead: "base", Steps: []Step{{Step: StepBranch, Status: StepOK}, {Step: StepCommit, Status: StepFailed}}}

	p := gmocks.NewMockProvider(gomock.NewController(t))
	gomock.InOrder(
		p.EXPECT().BranchHead(ctx, "tok", d.Branch).Return("base", nil),
		p.EXPECT().DefaultBranch(ctx, "tok").Return("main", nil),
		p.EXPECT().BranchHead(ctx, "tok", d.Branch).Return("base", nil),
		p.EXPECT().Commit(ctx, "tok", d.Branch, gomock.Any(), changes).Return("c2", nil),
		p.EXPECT().FindOpenPR(ctx, "tok", d.Branch).Return(nil, git.ErrNotFound),
		p.EXPECT().CreatePR(ctx, "tok", d.Branch, "main", gomock.Any(), gomock.Any()).Return(&git.PR{Number: 9, URL: "u"}, nil),
	)
	res := retrySteps(ctx, p, "tok", d, prev, changes)
	if res.Status != "succeeded" || res.PRNumber != 9 || !res.noUsage {
		t.Fatalf("RTC-02 %+v", res)
	}
	if got := stepsOf(res); got != "branch:ok commit:failed branch:ok commit:ok pr:ok" || res.Steps[1].Retry || !res.Steps[2].Retry || !res.Steps[4].Retry {
		t.Fatalf("RTC-02 steps %s %+v", got, res.Steps)
	}

	p = gmocks.NewMockProvider(gomock.NewController(t))
	p.EXPECT().BranchHead(ctx, "tok", d.Branch).Return("pushed", nil)
	res = retrySteps(ctx, p, "tok", d, prev, changes)
	if res.Status != "failed" || res.ErrorClass != ClassBranchMoved || stepsOf(res) != "branch:ok commit:failed branch:failed" {
		t.Fatalf("RTC-05 %+v", res)
	}

	p = gmocks.NewMockProvider(gomock.NewController(t))
	gomock.InOrder(
		p.EXPECT().BranchHead(ctx, "tok", d.Branch).Return("", git.ErrNotFound),
		p.EXPECT().DefaultBranch(ctx, "tok").Return("main", nil),
		p.EXPECT().BranchHead(ctx, "tok", d.Branch).Return("", git.ErrNotFound),
		p.EXPECT().BranchHead(ctx, "tok", "main").Return("m1", nil),
		p.EXPECT().CreateBranch(ctx, "tok", d.Branch, "m1").Return(nil),
		p.EXPECT().Commit(ctx, "tok", d.Branch, gomock.Any(), changes).Return("c3", nil),
		p.EXPECT().FindOpenPR(ctx, "tok", d.Branch).Return(nil, git.ErrNotFound),
		p.EXPECT().CreatePR(ctx, "tok", d.Branch, "main", gomock.Any(), gomock.Any()).Return(&git.PR{Number: 10, URL: "u"}, nil),
	)
	if res := retrySteps(ctx, p, "tok", d, Result{BranchHead: "base"}, changes); res.Status != "succeeded" {
		t.Fatalf("RTC-06 %+v", res)
	}
}

// FTR.HMR.DEV-0004 qa PRT-04: an open PR of the branch is updated, not created again.
func TestCommitUsesExistingPR(t *testing.T) {
	noPauses(t)
	ctx := context.Background()
	d := commitDescription()
	changes := []git.FileChange{{Path: "a.go", Content: []byte("package a")}}
	p := gmocks.NewMockProvider(gomock.NewController(t))
	gomock.InOrder(
		p.EXPECT().DefaultBranch(ctx, "tok").Return("main", nil),
		p.EXPECT().BranchHead(ctx, "tok", d.Branch).Return("head", nil),
		p.EXPECT().Commit(ctx, "tok", d.Branch, gomock.Any(), changes).Return("c2", nil),
		p.EXPECT().FindOpenPR(ctx, "tok", d.Branch).Return(&git.PRInfo{Number: 22, URL: "http://pr/22", Title: "Existing", State: "open"}, nil),
	)
	res := commit(ctx, p, "tok", d, Result{}, changes, "done")
	if res.Status != "succeeded" || res.PRNumber != 22 || res.PRURL != "http://pr/22" || res.PRTitle != "Existing" {
		t.Fatalf("result %+v", res)
	}
	if got := stepsOf(res); got != "branch:ok commit:ok pr:ok" || res.Steps[2].Detail != "updated #22" {
		t.Fatalf("steps %s %+v", got, res.Steps)
	}
}

// PRT-04: a create refused as a duplicate finds the existing PR and succeeds.
func TestCommitFallsBackToExistingPR(t *testing.T) {
	noPauses(t)
	ctx := context.Background()
	d := commitDescription()
	changes := []git.FileChange{{Path: "a.go", Content: []byte("package a")}}
	p := gmocks.NewMockProvider(gomock.NewController(t))
	gomock.InOrder(
		p.EXPECT().DefaultBranch(ctx, "tok").Return("main", nil),
		p.EXPECT().BranchHead(ctx, "tok", d.Branch).Return("head", nil),
		p.EXPECT().Commit(ctx, "tok", d.Branch, gomock.Any(), changes).Return("c2", nil),
		p.EXPECT().FindOpenPR(ctx, "tok", d.Branch).Return(nil, git.ErrNotFound),
		p.EXPECT().CreatePR(ctx, "tok", d.Branch, "main", gomock.Any(), gomock.Any()).
			Return(nil, &git.APIError{Provider: "github", Status: 422, Message: "A pull request already exists"}),
		p.EXPECT().FindOpenPR(ctx, "tok", d.Branch).Return(&git.PRInfo{Number: 22, URL: "http://pr/22", Title: "Existing", State: "open"}, nil),
	)
	res := commit(ctx, p, "tok", d, Result{}, changes, "done")
	if res.Status != "succeeded" || res.PRNumber != 22 || res.PRURL != "http://pr/22" {
		t.Fatalf("result %+v", res)
	}
	if got := stepsOf(res); got != "branch:ok commit:ok pr:ok" || res.Steps[2].Detail != "updated #22" {
		t.Fatalf("steps %s %+v", got, res.Steps)
	}
}

// FTR.HMR.CMN-0007 qa CT-03: update_pr commits the resolved merge as a merge
// commit with the default branch head as the second parent.
func TestCommitUpdatePRUsesMergeCommit(t *testing.T) {
	noPauses(t)
	ctx := context.Background()
	d := commitDescription()
	d.Type = TaskUpdatePR
	d.DefaultBranch = "trunk"
	d.Input.PRNumber = 15
	d.MergeParentSHA = "basehead"
	changes := []git.FileChange{{Path: "a.go", Content: []byte("package a")}}
	p := gmocks.NewMockProvider(gomock.NewController(t))
	gomock.InOrder(
		p.EXPECT().DefaultBranch(ctx, "tok").Return("trunk", nil),
		p.EXPECT().BranchHead(ctx, "tok", d.Branch).Return("head", nil),
		p.EXPECT().CommitMerge(ctx, "tok", d.Branch, gomock.Any(), changes, "basehead").Return("c9", nil),
		p.EXPECT().GetPR(ctx, "tok", 15).Return(&git.PRInfo{Number: 15, URL: "http://pr/15", Branch: d.Branch, State: "open"}, nil),
	)
	res := commit(ctx, p, "tok", d, Result{Summary: "resolved"}, changes, "resolved")
	if res.Status != "succeeded" || res.HeadSHA != "c9" || res.PRNumber != 15 || res.PRURL != "http://pr/15" {
		t.Fatalf("result: %+v", res)
	}
	if got := stepsOf(res); got != "branch:ok commit:ok pr:ok" || res.Steps[2].Detail != "updated #15" {
		t.Fatalf("steps %s %+v", got, res.Steps)
	}
}
