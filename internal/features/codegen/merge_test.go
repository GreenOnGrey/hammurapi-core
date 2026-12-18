package codegen

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.uber.org/mock/gomock"

	"github.com/GreenOnGrey/hammurapi-core/internal/platform/git"
	gmocks "github.com/GreenOnGrey/hammurapi-core/internal/platform/git/mocks"
)

// FTR.HMR.CMN-0007 qa CT-03: a clean three-way merge keeps changes of both sides.
func TestMergeTextClean(t *testing.T) {
	base := []byte("a\nb\nc\n")
	ours := []byte("A\nb\nc\n")
	theirs := []byte("a\nb\nC\n")
	got, conflicts := mergeText(base, ours, theirs, "trunk")
	if conflicts != 0 || string(got) != "A\nb\nC\n" {
		t.Fatalf("clean merge: conflicts=%d got %q", conflicts, got)
	}
	if got, n := mergeText(base, ours, ours, "trunk"); n != 0 || string(got) != string(ours) {
		t.Fatalf("same change: %d %q", n, got)
	}
	if got, n := mergeText(base, base, theirs, "trunk"); n != 0 || string(got) != string(theirs) {
		t.Fatalf("one side only: %d %q", n, got)
	}
}

// FTR.HMR.CMN-0007 qa CT-03: conflicting changes get diff3 markers with the
// default branch name and the common ancestor.
func TestMergeTextConflict(t *testing.T) {
	base := []byte("one\ntwo\nthree\n")
	ours := []byte("one\nOURS\nthree\n")
	theirs := []byte("one\nTHEIRS\nthree\n")
	got, conflicts := mergeText(base, ours, theirs, "trunk")
	if conflicts != 1 {
		t.Fatalf("conflicts=%d\n%s", conflicts, got)
	}
	for _, want := range []string{
		"one\n<<<<<<< ours\nOURS\n||||||| base\ntwo\n=======\nTHEIRS\n>>>>>>> trunk\nthree\n",
	} {
		if string(got) != want {
			t.Fatalf("got\n%s\nwant\n%s", got, want)
		}
	}
	// Insertions at the same point conflict too.
	got, conflicts = mergeText([]byte("a\n"), []byte("a\nx\n"), []byte("a\ny\n"), "main")
	if conflicts != 1 || !strings.Contains(string(got), "<<<<<<< ours\nx\n||||||| base\n=======\ny\n>>>>>>> main\n") {
		t.Fatalf("insert conflict: %d %q", conflicts, got)
	}
}

// FTR.HMR.CMN-0007 qa CT-28: an insertion on the border of the other side's
// changed range is a conflict and must not panic with a reversed slice.
func TestCT28MergeTextBoundaryInsertion(t *testing.T) {
	cases := []struct {
		name, ours, theirs string
	}{
		{"insertion before the changed line", "a\nB\nc\n", "a\nx\nb\nc\n"},
		{"insertion after the changed line", "a\nB\nc\n", "a\nb\nx\nc\n"},
		{"insertion at the start of a deleted block", "a\nc\n", "a\nx\nb\nc\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, conflicts := mergeText([]byte("a\nb\nc\n"), []byte(c.ours), []byte(c.theirs), "main")
			if conflicts != 1 || !strings.Contains(string(got), "<<<<<<< ours\n") || !strings.Contains(string(got), ">>>>>>> main\n") {
				t.Fatalf("conflicts=%d got %q", conflicts, got)
			}
		})
	}
}

// FTR.HMR.CMN-0007 qa CT-28: random edits never panic and keep markers balanced.
func TestCT28MergeTextNeverPanics(t *testing.T) {
	// Deterministic pseudo-random versions of a few lines: every merge must
	// return, and conflict markers must be balanced.
	seed := uint64(42)
	next := func(n int) int {
		seed = seed*6364136223846793005 + 1442695040888963407
		return int((seed >> 33) % uint64(n))
	}
	lines := []string{"a\n", "b\n", "c\n", "d\n", "e\n"}
	randomVersion := func() []byte {
		var b strings.Builder
		for _, l := range lines {
			switch next(5) {
			case 0:
				// delete the line
			case 1:
				b.WriteString("X\n")
				b.WriteString(l)
			case 2:
				b.WriteString(l)
				b.WriteString("Y\n")
			default:
				b.WriteString(l)
			}
		}
		return []byte(b.String())
	}
	for i := 0; i < 2000; i++ {
		base := []byte("a\nb\nc\nd\ne\n")
		ours, theirs := randomVersion(), randomVersion()
		got, conflicts := mergeText(base, ours, theirs, "main")
		if conflicts < 0 || conflicts > len(lines)*2 {
			t.Fatalf("case %d: conflicts=%d", i, conflicts)
		}
		if strings.Count(string(got), "<<<<<<< ours\n") != conflicts || strings.Count(string(got), ">>>>>>> main\n") != conflicts {
			t.Fatalf("case %d: unbalanced markers conflicts=%d got=%q", i, conflicts, got)
		}
	}
}

func TestMergeTextNoFinalNewline(t *testing.T) {
	got, conflicts := mergeText([]byte("a\nb"), []byte("a\nB"), []byte("A\nb"), "main")
	if conflicts != 0 || string(got) != "A\nB" {
		t.Fatalf("no newline: %d %q", conflicts, got)
	}
	got, conflicts = mergeText([]byte("a\nb"), []byte("a\nB"), []byte("a\nC"), "main")
	if conflicts != 1 || !strings.HasSuffix(string(got), ">>>>>>> main\n") {
		t.Fatalf("conflict without newline: %d %q", conflicts, got)
	}
}

func testSnapshot(files map[string]string) treeSnapshot {
	out := treeSnapshot{}
	for p, body := range files {
		out[p] = mergeEntry{sha: git.BlobSHA([]byte(body))}
	}
	return out
}

// FTR.HMR.CMN-0007 qa CT-03: the merged copy starts from the default branch,
// keeps its changes in files the PR did not touch, adds the PR changes and
// marks only the real conflicts.
func TestMergeTreeSnapshots(t *testing.T) {
	base := testSnapshot(map[string]string{
		"main-only": "v1", "branch-only": "v1", "both-clean": "a\nb\nc\n", "both-conflict": "one\ntwo\n",
		"delete-branch": "x", "delete-main": "y\n", "untouched": "u",
	})
	ours := testSnapshot(map[string]string{
		"main-only": "v1", "branch-only": "v2", "both-clean": "A\nb\nc\n", "both-conflict": "BOTH\ntwo\n",
		"delete-main": "y\n", "untouched": "u", "new-branch": "nb",
	})
	theirs := testSnapshot(map[string]string{
		"main-only": "main-v2", "branch-only": "v1", "both-clean": "a\nb\nC\n", "both-conflict": "OTHER\ntwo\n",
		"delete-branch": "x", "untouched": "u", "new-main": "nm",
	})
	contents := map[string]string{}
	for _, m := range []map[string]string{
		{"main-only": "v1", "branch-only": "v1", "both-clean": "a\nb\nc\n", "both-conflict": "one\ntwo\n", "delete-branch": "x", "delete-main": "y\n", "untouched": "u"},
		{"main-only": "v1", "branch-only": "v2", "both-clean": "A\nb\nc\n", "both-conflict": "BOTH\ntwo\n", "delete-main": "y\n", "untouched": "u", "new-branch": "nb"},
		{"main-only": "main-v2", "branch-only": "v1", "both-clean": "a\nb\nC\n", "both-conflict": "OTHER\ntwo\n", "delete-branch": "x", "untouched": "u", "new-main": "nm"},
	} {
		for _, body := range m {
			contents[git.BlobSHA([]byte(body))] = body
		}
	}
	p := gmocks.NewMockProvider(gomock.NewController(t))
	p.EXPECT().Blob(gomock.Any(), "tok", gomock.Any()).DoAndReturn(func(_ context.Context, _, sha string) ([]byte, error) {
		body, ok := contents[sha]
		if !ok {
			return nil, git.ErrNotFound
		}
		return []byte(body), nil
	}).AnyTimes()
	src := newBlobSource(p, "tok")
	merged, conflicts, err := mergeTreeSnapshots(context.Background(), src, base, ours, theirs, "trunk")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(conflicts, ",") != "both-conflict" {
		t.Fatalf("conflicts: %v", conflicts)
	}
	if _, ok := merged["delete-branch"]; ok {
		t.Fatal("branch deletion kept the file")
	}
	if _, ok := merged["delete-main"]; ok {
		t.Fatal("default branch deletion kept the file")
	}
	if string(merged["main-only"].content) != "" || merged["main-only"].hasContent {
		t.Fatalf("main-only file was overridden: %+v", merged["main-only"])
	}
	if string(merged["new-main"].content) != "" || merged["new-main"].hasContent {
		t.Fatalf("new main file was overridden: %+v", merged["new-main"])
	}
	if got := string(merged["both-clean"].content); got != "A\nb\nC\n" {
		t.Fatalf("clean both: %q", got)
	}
	if got := string(merged["branch-only"].content); got != "v2" {
		t.Fatalf("branch-only: %q", got)
	}
	if got := string(merged["new-branch"].content); got != "nb" {
		t.Fatalf("new branch: %q", got)
	}
	conflict := string(merged["both-conflict"].content)
	for _, want := range []string{"<<<<<<< ours\nBOTH\n", "||||||| base\none\n", "=======\nOTHER\n", ">>>>>>> trunk\ntwo\n"} {
		if !strings.Contains(conflict, want) {
			t.Fatalf("conflict lacks %q:\n%s", want, conflict)
		}
	}
	m := &updatePRMerge{BaseBranch: "trunk", Base: theirs, Merged: merged, Conflicts: conflicts}
	overrides, omit := m.workingCopy()
	if !omit["delete-branch"] || omit["delete-main"] {
		t.Fatalf("omit: %v", omit)
	}
	if _, ok := overrides["main-only"]; ok {
		t.Fatal("main-only must stay in the default branch archive")
	}
	if string(overrides["branch-only"]) != "v2" || string(overrides["both-clean"]) != "A\nb\nC\n" {
		t.Fatalf("overrides: %v", overrides)
	}
	// Changes relative to the default branch contain only what the PR adds.
	diff, err := diffSnapshots(context.Background(), src, theirs, merged)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ch := range diff {
		if ch.Delete {
			got = append(got, "-"+ch.Path)
		} else {
			got = append(got, ch.Path)
		}
	}
	want := "both-clean both-conflict branch-only -delete-branch new-branch"
	if strings.Join(got, " ") != want {
		t.Fatalf("diff:\n got %s\nwant %s", strings.Join(got, " "), want)
	}
}

// CT-03: a file changed on one side and deleted on the other is a conflict.
func TestMergeTreeDeleteModifyConflict(t *testing.T) {
	base := testSnapshot(map[string]string{"a": "v1", "b": "v1"})
	ours := testSnapshot(map[string]string{"b": "v1"}) // deleted a
	theirs := testSnapshot(map[string]string{"a": "v2", "b": "v1"})
	p := gmocks.NewMockProvider(gomock.NewController(t))
	p.EXPECT().Blob(gomock.Any(), "tok", gomock.Any()).DoAndReturn(func(_ context.Context, _, sha string) ([]byte, error) {
		if sha == git.BlobSHA([]byte("v2")) {
			return []byte("v2"), nil
		}
		return nil, git.ErrNotFound
	}).AnyTimes()
	merged, conflicts, err := mergeTreeSnapshots(context.Background(), newBlobSource(p, "tok"), base, ours, theirs, "main")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(conflicts, ",") != "a" {
		t.Fatalf("conflicts: %v", conflicts)
	}
	if _, ok := merged["a"]; !ok {
		t.Fatal("the default branch version should stay for the agent to decide")
	}
	m := &updatePRMerge{Merged: merged, Conflicts: conflicts}
	// Keeping the default branch copy is a valid resolution of delete/modify.
	if left := m.unresolved(cloneSnapshot(merged)); len(left) != 0 {
		t.Fatalf("delete/modify keep: %v", left)
	}
	resolved := cloneSnapshot(merged)
	delete(resolved, "a")
	if left := m.unresolved(resolved); len(left) != 0 {
		t.Fatalf("delete/modify delete: %v", left)
	}
}

// CT-03: an unchanged conflict or markers left in the file fail validation.
func TestUpdatePRUnresolved(t *testing.T) {
	base := []byte("a\nb\n")
	ours := []byte("a\nOURS\n")
	theirs := []byte("a\nTHEIRS\n")
	body, n := mergeText(base, ours, theirs, "trunk")
	if n != 1 {
		t.Fatalf("expected conflict")
	}
	initial := treeSnapshot{"f": mergeEntry{}.withContent(body)}
	m := &updatePRMerge{Merged: initial, Conflicts: []string{"f"}}
	if left := m.unresolved(cloneSnapshot(initial)); len(left) != 1 {
		t.Fatalf("unchanged conflict not found: %v", left)
	}
	edited := cloneSnapshot(initial)
	edited["f"] = mergeEntry{}.withContent([]byte("a\nOURS\nTHEIRS\n"))
	if left := m.unresolved(edited); len(left) != 0 {
		t.Fatalf("resolved still reported: %v", left)
	}
	leftMarkers := cloneSnapshot(initial)
	leftMarkers["f"] = mergeEntry{}.withContent([]byte("a\n<<<<<<< ours\nOURS\n"))
	if left := m.unresolved(leftMarkers); len(left) != 1 {
		t.Fatalf("markers left not reported: %v", left)
	}
}

func snapshotEntries(files map[string]string) []git.TreeEntry {
	var out []git.TreeEntry
	for p, body := range files {
		out = append(out, git.TreeEntry{Path: p, SHA: git.BlobSHA([]byte(body))})
	}
	return out
}

// CT-03: validation rejects an unchanged conflict and a moved branch, and
// returns the feature changes relative to the default branch after resolution.
func TestUpdatePRFinalChanges(t *testing.T) {
	ctx := context.Background()
	base := map[string]string{"main.go": "m1\n", "shared.txt": "one\ntwo\n", "feature.txt": "f1\n"}
	mb := map[string]string{"main.go": "m1\n", "shared.txt": "one\ntwo\n", "feature.txt": "f1\n"}
	branch := map[string]string{"main.go": "m1\n", "shared.txt": "OURS\ntwo\n", "feature.txt": "f2\n"}
	main := map[string]string{"main.go": "m2\n", "shared.txt": "MAIN\ntwo\n", "feature.txt": "f1\n"}
	contents := map[string]string{}
	for _, m := range []map[string]string{base, branch, main} {
		for _, body := range m {
			contents[git.BlobSHA([]byte(body))] = body
		}
	}
	conflictBody, n := mergeText([]byte(base["shared.txt"]), []byte(branch["shared.txt"]), []byte(main["shared.txt"]), "trunk")
	if n != 1 {
		t.Fatalf("expected conflict")
	}
	contents[git.BlobSHA(conflictBody)] = string(conflictBody)
	d := &Description{Type: TaskUpdatePR, Branch: "hammurapi/F/1/svc", Input: TaskInput{
		BaseBranch: "trunk", BaseSHA: "basesha", BranchSHA: "branchsha", MergeBaseSHA: "mbsha",
	}}
	newProvider := func(ctrl *gomock.Controller) *gmocks.MockProvider {
		p := gmocks.NewMockProvider(ctrl)
		p.EXPECT().BranchHead(ctx, "tok", d.Branch).Return("branchsha", nil).AnyTimes()
		p.EXPECT().BranchHead(ctx, "tok", "trunk").Return("basesha", nil).AnyTimes()
		p.EXPECT().Tree(ctx, "tok", "mbsha", "").Return(snapshotEntries(mb), nil)
		p.EXPECT().Tree(ctx, "tok", "branchsha", "").Return(snapshotEntries(branch), nil)
		p.EXPECT().Tree(ctx, "tok", "basesha", "").Return(snapshotEntries(main), nil)
		p.EXPECT().Blob(ctx, "tok", gomock.Any()).DoAndReturn(func(_ context.Context, _, sha string) ([]byte, error) {
			return []byte(contents[sha]), nil
		}).AnyTimes()
		return p
	}

	// The agent leaves the conflict file unchanged: rejection.
	p := newProvider(gomock.NewController(t))
	_, err := updatePRFinalChanges(ctx, p, "tok", d, []git.FileChange{{Path: "feature.txt", Content: []byte("f2\n")}})
	var uf *updatePRFailure
	if !errors.As(err, &uf) || uf.class != ClassConflict || !strings.Contains(err.Error(), "shared.txt") {
		t.Fatalf("unresolved conflict: %v", err)
	}

	// The agent resolved the conflict: the changes are only the feature files.
	p = newProvider(gomock.NewController(t))
	raw := []git.FileChange{
		{Path: "shared.txt", Content: []byte("OURS\nMAIN\ntwo\n")},
		{Path: "feature.txt", Content: []byte("f2\n")},
	}
	changes, err := updatePRFinalChanges(ctx, p, "tok", d, raw)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ch := range changes {
		got = append(got, ch.Path)
	}
	if strings.Join(got, " ") != "feature.txt shared.txt" {
		t.Fatalf("changes: %v", got)
	}
	if d.MergeParentSHA != "basesha" {
		t.Fatalf("merge parent: %q", d.MergeParentSHA)
	}
	// main.go stays the default branch version: it is not in feature changes.
	for _, ch := range changes {
		if ch.Path == "main.go" {
			t.Fatal("main-only change leaked into feature changes")
		}
		if ch.Path == "shared.txt" && string(ch.Content) != "OURS\nMAIN\ntwo\n" {
			t.Fatalf("shared content: %q", ch.Content)
		}
	}

	// A moved default branch or PR branch rejects the result.
	p = gmocks.NewMockProvider(gomock.NewController(t))
	p.EXPECT().BranchHead(ctx, "tok", d.Branch).Return("other", nil)
	_, err = updatePRFinalChanges(ctx, p, "tok", d, raw)
	if !errors.As(err, &uf) || uf.class != ClassBranchMoved {
		t.Fatalf("moved branch: %v", err)
	}
}
