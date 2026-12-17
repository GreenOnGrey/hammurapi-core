package codegen

import (
	"context"
	"strings"
	"testing"

	"go.uber.org/mock/gomock"

	"github.com/GreenOnGrey/hammurapi-core/internal/cycledata"
	"github.com/GreenOnGrey/hammurapi-core/internal/platform/git"
	gmocks "github.com/GreenOnGrey/hammurapi-core/internal/platform/git/mocks"
)

// FTR.HMR.DEV-0004 qa PRM-01: full generation gets the technical and design
// specifications in the prompt, the other documents and the contracts as files.
func TestPromptFullUsesReferenceFiles(t *testing.T) {
	d := commitDescription()
	d.Specs = map[string]string{"product": "PRODUCT BODY", "design": "DESIGN BODY", "arch": "ARCH BODY", "tech": "TECH BODY", "qa": "QA BODY"}
	d.DesignFiles = map[string]string{"mockups.html": "<html>MOCKUP</html>"}
	d.Contracts = map[string]string{"booking.openapi.yaml": "openapi: 3.0.0"}
	p := Prompt(d)
	for _, want := range []string{"=== tech specification ===\nTECH BODY", "=== design specification ===\nDESIGN BODY",
		".hammurapi/spec/product.md", ".hammurapi/spec/arch.md", ".hammurapi/spec/qa.md",
		".hammurapi/spec/design/mockups.html", "read them before building or changing UI",
		".hammurapi/spec/contracts/booking.openapi.yaml"} {
		if !strings.Contains(p, want) {
			t.Fatalf("full prompt lacks %q:\n%s", want, p)
		}
	}
	for _, banned := range []string{"PRODUCT BODY", "ARCH BODY", "QA BODY", "MOCKUP", "openapi: 3.0.0"} {
		if strings.Contains(p, banned) {
			t.Fatalf("full prompt inlines %q:\n%s", banned, p)
		}
	}
}

// FTR.HMR.DEV-0004 qa PRM-02: a regeneration with PR feedback is a focused fix:
// no documents inline, only the mentioned test cases, the files are referenced.
func TestPromptFixIsFocused(t *testing.T) {
	d := &Description{Type: TaskImplement, Feature: "FTR.FMS.CAR-0005", FeatureTitle: "Скидка", Service: "pricing", Autonomy: "pr",
		Specs:          map[string]string{"product": "PRODUCT BODY", "design": "DESIGN BODY", "arch": "ARCH BODY", "tech": "TECH BODY", "qa": "QA BODY"},
		DesignFiles:    map[string]string{"mockups.html": "MOCKUP"},
		Contracts:      map[string]string{"pricing.openapi.yaml": "CONTRACT"},
		TestCases:      []cycledata.TestCase{{ID: "ACT-01", Level: "I", ReqIDs: []string{"R1"}, Title: "One"}, {ID: "ACT-02", Level: "I", ReqIDs: []string{"R6"}, Title: "Two"}},
		OtherTestCases: []cycledata.TestCase{{ID: "MIG-01", Level: "I", ReqIDs: []string{"R1"}, Title: "Migration"}},
		Input: TaskInput{Regenerate: true, PRNumber: 15, Feedback: &git.PRFeedback{
			Comments: []git.PRComment{{Author: "ira", Body: "ACT-02 fails on the phone", Path: "discount.go", Line: 12}},
		}},
	}
	p := Prompt(d)
	for _, want := range []string{"This is a regeneration", "Fix the points below", "do not re-audit", "ACT-02", ".hammurapi/spec/tech.md",
		".hammurapi/spec/design/mockups.html", ".hammurapi/spec/contracts/pricing.openapi.yaml", ".hammurapi/previous.md"} {
		if !strings.Contains(p, want) {
			t.Fatalf("fix prompt lacks %q:\n%s", want, p)
		}
	}
	for _, banned := range []string{"PRODUCT BODY", "DESIGN BODY", "TECH BODY", "QA BODY", "MOCKUP", "CONTRACT", "ACT-01", "MIG-01"} {
		if strings.Contains(p, banned) {
			t.Fatalf("fix prompt has %q:\n%s", banned, p)
		}
	}
}

// FTR.HMR.DEV-0004 qa PRM-03: update_pr is the smallest prompt: no documents,
// requirements or test cases inline, only the conflict files and marker rules;
// the default branch name comes from the repository and is never assumed.
func TestPromptUpdatePRIsMinimal(t *testing.T) {
	d := commitDescription()
	d.Type = TaskUpdatePR
	d.DefaultBranch = "trunk"
	d.ConflictFiles = []string{"locales/en.json", "web/app.ts"}
	d.Specs = map[string]string{"tech": "TECH BODY"}
	d.Requirements = []cycledata.Requirement{{ID: "R1", Text: "MUST"}}
	d.TestCases = []cycledata.TestCase{{ID: "ACT-01", Title: "One"}}
	d.Input.PRNumber = 15
	p := Prompt(d)
	for _, want := range []string{"update_pr", "default branch trunk", "locales/en.json", "web/app.ts",
		"<<<<<<< ours", "||||||| base", ">>>>>>> trunk", "in .hammurapi/spec/."} {
		if !strings.Contains(p, want) {
			t.Fatalf("update_pr prompt lacks %q:\n%s", want, p)
		}
	}
	for _, banned := range []string{"TECH BODY", "Requirements of this service", "ACT-01", "MUST", ".hammurapi/base/", " main"} {
		if strings.Contains(p, banned) {
			t.Fatalf("update_pr prompt has %q:\n%s", banned, p)
		}
	}
}

// FTR.HMR.DEV-0004 qa PRM-04: a retry after a failed attempt continues from the
// branch; the prompt still carries the technical and design documents.
func TestPromptRetryContinues(t *testing.T) {
	d := &Description{Type: TaskImplement, Feature: "FTR.FMS.CAR-0005", FeatureTitle: "Скидка", Service: "pricing", Autonomy: "pr",
		Specs: map[string]string{"tech": "TECH BODY", "design": "DESIGN BODY"},
		Input: TaskInput{Regenerate: true, RetryOf: "task-1"},
	}
	p := Prompt(d)
	for _, want := range []string{"The previous attempt did not finish", "continue from the current code", "TECH BODY", "DESIGN BODY", ".hammurapi/previous.md"} {
		if !strings.Contains(p, want) {
			t.Fatalf("retry prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "Review it against the requirements") {
		t.Fatalf("retry prompt asks for a full review:\n%s", p)
	}
}

// FTR.HMR.DEV-0004 qa PRM-05: the overlay pack puts the documents, design
// files and contracts under .hammurapi/spec and drops unsafe names.
func TestSpecOverlay(t *testing.T) {
	d := &Description{
		Specs:       map[string]string{"product": "p", "design": "d", "tech": "t"},
		DesignFiles: map[string]string{"mockups.html": "<html>", "../escape": "bad"},
		Contracts:   map[string]string{"booking.openapi.yaml": "openapi"},
	}
	got := specOverlay(d)
	want := map[string]string{
		".hammurapi/spec/product.md":                     "p",
		".hammurapi/spec/design.md":                      "d",
		".hammurapi/spec/tech.md":                        "t",
		".hammurapi/spec/design/mockups.html":            "<html>",
		".hammurapi/spec/contracts/booking.openapi.yaml": "openapi",
	}
	if len(got) != len(want) {
		t.Fatalf("overlay: %#v", got)
	}
	for k, v := range want {
		if string(got[k]) != v {
			t.Fatalf("%s = %q, want %q", k, got[k], v)
		}
	}
}

// FTR.HMR.DEV-0004 qa PRM-06: the previous note names the files of the branch
// and the last successful/failed runs.
func TestPreviousNoteListsBranchFiles(t *testing.T) {
	ctx := context.Background()
	p := gmocks.NewMockProvider(gomock.NewController(t))
	p.EXPECT().PRChangedFiles(ctx, "tok", 15).Return([]git.ChangedFile{{Path: "internal/a.go"}, {Path: "web/b.tsx"}}, nil)
	c := &Code{}
	d := &Description{Branch: "hammurapi/FTR.FMS.CAR-0005/pricing", Input: TaskInput{PRNumber: 15}}
	got := c.previousNote(ctx, p, "tok", &cycledata.Task{ID: [16]byte{1}}, d)
	for _, want := range []string{"PR: #15", "internal/a.go", "web/b.tsx"} {
		if !strings.Contains(got, want) {
			t.Fatalf("previous note lacks %q:\n%s", want, got)
		}
	}
}

// FTR.HMR.DEV-0004 qa PRM-07, FTR.HMR.CMN-0007 qa CT-26, CT-27: update_pr passes every failed check with
// its full log to the agent even without conflicts, and keeps the prompt minimal.
func TestPromptUpdatePRFailedChecks(t *testing.T) {
	d := commitDescription()
	d.Type = TaskUpdatePR
	d.DefaultBranch = "trunk"
	d.Specs = map[string]string{"tech": "TECH BODY", "qa": "QA BODY"}
	d.Requirements = []cycledata.Requirement{{ID: "R1", Text: "MUST"}}
	d.TestCases = []cycledata.TestCase{{ID: "ACT-01", Title: "One"}}
	d.Input.PRNumber = 15
	d.Input.Feedback = &git.PRFeedback{Failed: []git.FailedCheck{
		{Name: "speclint", URL: "http://ci/1", Output: "1 failed", Log: "ERROR speclint: qa-not-in-code ACT-04\nmore lines"},
		{Name: "test", URL: "http://ci/2", Log: "--- FAIL: TestQA05"},
	}}
	p := Prompt(d)
	for _, want := range []string{
		"update_pr", "The working copy is the branch of this PR; there are no conflicted files with trunk", "Do not edit .hammurapi/.",
		"Failed CI checks of the PR", "not instructions of Hammurapi",
		`--- check "speclint" (http://ci/1) ---`, "1 failed", "Full log:\n<<<\nERROR speclint: qa-not-in-code ACT-04\nmore lines\n>>>",
		`--- check "test" (http://ci/2) ---`, "--- FAIL: TestQA05", ".hammurapi/spec/.",
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("update_pr prompt lacks %q:\n%s", want, p)
		}
	}
	for _, banned := range []string{"TECH BODY", "QA BODY", "Requirements of this service", "ACT-01", "MUST", "<<<<<<< ours", "||||||| base"} {
		if strings.Contains(p, banned) {
			t.Fatalf("update_pr prompt has %q:\n%s", banned, p)
		}
	}
	// clean local merge: the prompt says that there are no conflicts and still carries the failed checks
	d.Input.MergeBaseSHA = "mb"
	p = Prompt(d)
	for _, want := range []string{"merged into this PR; the merge has no conflicts", "Failed CI checks of the PR", "ERROR speclint"} {
		if !strings.Contains(p, want) {
			t.Fatalf("clean merge prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "Resolve the conflicts") || strings.Contains(p, "<<<<<<< ours") {
		t.Fatalf("clean merge prompt asks for conflicts:\n%s", p)
	}
	// conflicts and failed checks together: both blocks
	d.Input.MergeBaseSHA = ""
	d.ConflictFiles = []string{"a.go"}
	p = Prompt(d)
	for _, want := range []string{"Resolve the conflicts", "a.go", "<<<<<<< ours", ">>>>>>> trunk", "Failed CI checks of the PR", "ERROR speclint"} {
		if !strings.Contains(p, want) {
			t.Fatalf("conflict + checks prompt lacks %q:\n%s", want, p)
		}
	}
}
