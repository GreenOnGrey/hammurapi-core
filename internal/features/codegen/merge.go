package codegen

// Three-way merge of a PR branch with the default branch for update_pr
// (FTR.HMR.CMN-0007 R10, tech decision 33). Working copies of tasks have no
// .git, so Hammurapi computes the merge from the three trees of the provider:
// the common ancestor, the PR branch and the default branch. The agent gets
// the default branch with the PR changes applied and markers only in conflicts.

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/GreenOnGrey/hammurapi-core/internal/platform/git"
)

const (
	conflictOurs   = "<<<<<<< ours"
	conflictBase   = "||||||| base"
	conflictSep    = "======="
	conflictTheirs = ">>>>>>> "
)

// mergeEntry is a file of a tree snapshot: either a provider blob id or the
// content already read (for files changed by the branch or by the agent).
type mergeEntry struct {
	sha        string
	content    []byte
	hasContent bool
}

func (e mergeEntry) withContent(body []byte) mergeEntry {
	return mergeEntry{sha: git.BlobSHA(body), content: body, hasContent: true}
}

type treeSnapshot map[string]mergeEntry

func snapshotFromTree(entries []git.TreeEntry) treeSnapshot {
	out := make(treeSnapshot, len(entries))
	for _, e := range entries {
		out[e.Path] = mergeEntry{sha: e.SHA}
	}
	return out
}

func cloneSnapshot(src treeSnapshot) treeSnapshot {
	out := make(treeSnapshot, len(src))
	for p, e := range src {
		out[p] = e
	}
	return out
}

// blobSource reads blobs of one repository by their git blob id; the same id
// is the same content in every tree of the repository.
type blobSource struct {
	p     git.Provider
	token string
	cache map[string][]byte
}

func newBlobSource(p git.Provider, token string) *blobSource {
	return &blobSource{p: p, token: token, cache: map[string][]byte{}}
}

func (s *blobSource) load(ctx context.Context, e mergeEntry) ([]byte, error) {
	if e.hasContent {
		return e.content, nil
	}
	if b, ok := s.cache[e.sha]; ok {
		return b, nil
	}
	if e.sha == "" {
		return nil, nil
	}
	b, err := s.p.Blob(ctx, s.token, e.sha)
	if err != nil {
		return nil, err
	}
	s.cache[e.sha] = b
	return b, nil
}

// diffSnapshots lists the changes from one tree to another as provider changes.
func diffSnapshots(ctx context.Context, src *blobSource, from, to treeSnapshot) ([]git.FileChange, error) {
	seen := make(map[string]bool, len(from)+len(to))
	paths := make([]string, 0, len(from)+len(to))
	for p := range from {
		if !seen[p] {
			seen[p], paths = true, append(paths, p)
		}
	}
	for p := range to {
		if !seen[p] {
			seen[p], paths = true, append(paths, p)
		}
	}
	sort.Strings(paths)
	var out []git.FileChange
	for _, p := range paths {
		a, aok := from[p]
		b, bok := to[p]
		if aok && bok && a.sha == b.sha {
			continue
		}
		if !bok {
			out = append(out, git.FileChange{Path: p, Delete: true})
			continue
		}
		body, err := src.load(ctx, b)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		out = append(out, git.FileChange{Path: p, Content: body})
	}
	return out, nil
}

// mergeTreeSnapshots merges the default branch tree (theirs) with the PR
// branch tree (ours) from their common ancestor (base). The result starts from
// theirs, so changes of the default branch in untouched files are kept.
func mergeTreeSnapshots(ctx context.Context, src *blobSource, base, ours, theirs treeSnapshot, baseLabel string) (treeSnapshot, []string, error) {
	merged := cloneSnapshot(theirs)
	seen := make(map[string]bool, len(base)+len(ours)+len(theirs))
	paths := make([]string, 0, len(base)+len(ours)+len(theirs))
	for _, m := range []treeSnapshot{base, ours, theirs} {
		for p := range m {
			if !seen[p] {
				seen[p], paths = true, append(paths, p)
			}
		}
	}
	sort.Strings(paths)
	var conflicts []string
	same := func(x mergeEntry, xok bool, y mergeEntry, yok bool) bool {
		return xok == yok && (!xok || x.sha == y.sha)
	}
	for _, p := range paths {
		b, bok := base[p]
		o, ook := ours[p]
		t, tok := theirs[p]
		switch {
		case same(b, bok, o, ook):
			// The PR did not change the file: the default branch version stays.
		case same(b, bok, t, tok):
			// The default branch did not change the file: take the PR version.
			if !ook {
				delete(merged, p)
				continue
			}
			body, err := src.load(ctx, o)
			if err != nil {
				return nil, nil, fmt.Errorf("read %s: %w", p, err)
			}
			o.content, o.hasContent = body, true
			merged[p] = o
		case same(o, ook, t, tok):
			// Both sides made the same change: theirs is already in merged.
		default:
			// Both sides changed the file differently.
			if !ook || !tok {
				conflicts = append(conflicts, p)
				if ook { // deleted in the default branch, modified in the PR: keep the PR copy to resolve
					body, err := src.load(ctx, o)
					if err != nil {
						return nil, nil, fmt.Errorf("read %s: %w", p, err)
					}
					o.content, o.hasContent = body, true
					merged[p] = o
				}
				// deleted in the PR, modified in the default branch: theirs stays for the agent to decide
				continue
			}
			bodyO, err := src.load(ctx, o)
			if err != nil {
				return nil, nil, fmt.Errorf("read %s: %w", p, err)
			}
			bodyT, err := src.load(ctx, t)
			if err != nil {
				return nil, nil, fmt.Errorf("read %s: %w", p, err)
			}
			var bodyB []byte
			if bok {
				if bodyB, err = src.load(ctx, b); err != nil {
					return nil, nil, fmt.Errorf("read %s: %w", p, err)
				}
			}
			if isBinary(bodyB) || isBinary(bodyO) || isBinary(bodyT) {
				conflicts = append(conflicts, p)
				o.content, o.hasContent = bodyO, true
				merged[p] = o
				continue
			}
			out, n := mergeText(bodyB, bodyO, bodyT, baseLabel)
			if n > 0 {
				conflicts = append(conflicts, p)
			}
			merged[p] = mergeEntry{}.withContent(out)
		}
	}
	return merged, conflicts, nil
}

func isBinary(b []byte) bool { return bytes.IndexByte(b, 0) >= 0 }

type lineHunk struct {
	start, end int
	repl       []string
}

type lineMatch struct{ a, b int }

// splitLines keeps the line endings: merge results preserve the last newline.
func splitLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	var out []string
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			out = append(out, string(b))
			break
		}
		out = append(out, string(b[:i+1]))
		b = b[i+1:]
	}
	return out
}

// mergeText merges two versions of a text from their common ancestor. It
// returns the merged bytes and the number of conflict regions, which carry
// conflict markers in the form of diff3.
func mergeText(base, ours, theirs []byte, baseLabel string) ([]byte, int) {
	if bytes.Equal(ours, theirs) {
		return append([]byte(nil), ours...), 0
	}
	if bytes.Equal(base, ours) {
		return append([]byte(nil), theirs...), 0
	}
	if bytes.Equal(base, theirs) {
		return append([]byte(nil), ours...), 0
	}
	a, o, t := splitLines(base), splitLines(ours), splitLines(theirs)
	hunksO := sideHunks(a, o)
	hunksT := sideHunks(a, t)
	var out strings.Builder
	pos := 0
	i, j := 0, 0
	conflicts := 0
	for i < len(hunksO) || j < len(hunksT) {
		var co, ct *lineHunk
		if i < len(hunksO) {
			co = &hunksO[i]
		}
		if j < len(hunksT) {
			ct = &hunksT[j]
		}
		if co != nil && ct != nil && hunksOverlap(*co, *ct) {
			gs, ge := co.start, co.end
			if ct.start < gs {
				gs = ct.start
			}
			if ct.end > ge {
				ge = ct.end
			}
			io, it := i, j
			for {
				changed := false
				for io < len(hunksO) && overlapsSpan(hunksO[io], gs, ge) {
					if hunksO[io].start < gs {
						gs = hunksO[io].start
					}
					if hunksO[io].end > ge {
						ge = hunksO[io].end
					}
					io++
					changed = true
				}
				for it < len(hunksT) && overlapsSpan(hunksT[it], gs, ge) {
					if hunksT[it].start < gs {
						gs = hunksT[it].start
					}
					if hunksT[it].end > ge {
						ge = hunksT[it].end
					}
					it++
					changed = true
				}
				if !changed {
					break
				}
			}
			if gs < pos {
				gs = pos
			}
			writeLines(&out, a[pos:gs])
			oursBody := sideText(a, hunksO[i:io], gs, ge)
			theirsBody := sideText(a, hunksT[j:it], gs, ge)
			if string(oursBody) == string(theirsBody) {
				out.Write(oursBody)
			} else {
				conflicts++
				writeConflict(&out, oursBody, theirsBody, a[gs:ge], baseLabel)
			}
			pos = ge
			i, j = io, it
			continue
		}
		if ct == nil || (co != nil && co.start <= ct.start) {
			writeLines(&out, a[pos:co.start])
			writeLines(&out, co.repl)
			pos = co.end
			i++
		} else {
			writeLines(&out, a[pos:ct.start])
			writeLines(&out, ct.repl)
			pos = ct.end
			j++
		}
	}
	writeLines(&out, a[pos:])
	return []byte(out.String()), conflicts
}

func sideText(base []string, hs []lineHunk, start, end int) []byte {
	cur := start
	var out strings.Builder
	for _, h := range hs {
		if h.start < start {
			continue
		}
		if h.start > end {
			break
		}
		writeLines(&out, base[cur:h.start])
		writeLines(&out, h.repl)
		cur = h.end
	}
	if cur < end {
		writeLines(&out, base[cur:end])
	}
	return []byte(out.String())
}

func writeLines(b *strings.Builder, lines []string) {
	for _, l := range lines {
		b.WriteString(l)
	}
}

func writeSection(b *strings.Builder, body []byte) {
	if len(body) == 0 {
		return
	}
	b.Write(body)
	if body[len(body)-1] != '\n' {
		b.WriteByte('\n')
	}
}

func writeConflict(b *strings.Builder, ours, theirs []byte, base []string, label string) {
	b.WriteString(conflictOurs + "\n")
	writeSection(b, ours)
	b.WriteString(conflictBase + "\n")
	var baseBuf strings.Builder
	writeLines(&baseBuf, base)
	writeSection(b, []byte(baseBuf.String()))
	b.WriteString(conflictSep + "\n")
	writeSection(b, theirs)
	if label == "" {
		label = "default branch"
	}
	b.WriteString(conflictTheirs + label + "\n")
}

func hunksOverlap(a, b lineHunk) bool {
	switch {
	case a.start == a.end && b.start == b.end:
		return a.start == b.start
	case a.start == a.end:
		// An insertion on the border of a changed range conflicts with it,
		// as in git merge-file; returning false here also lets the other hunk
		// advance the output past the insertion point.
		return b.start <= a.start && a.start <= b.end
	case b.start == b.end:
		return a.start <= b.start && b.start <= a.end
	default:
		return a.start < b.end && b.start < a.end
	}
}

func overlapsSpan(h lineHunk, s, e int) bool {
	switch {
	case s == e:
		if h.start == h.end {
			return h.start == s
		}
		return h.start <= s && s <= h.end
	case h.start == h.end:
		return s <= h.start && h.start <= e
	default:
		return h.start < e && h.end > s
	}
}

func sideHunks(base, side []string) []lineHunk {
	matches, ok := lineMatches(base, side)
	if !ok {
		return []lineHunk{{start: 0, end: len(base), repl: side}}
	}
	var out []lineHunk
	ai, bi := 0, 0
	for _, m := range matches {
		if m.a > ai || m.b > bi {
			out = append(out, lineHunk{start: ai, end: m.a, repl: side[bi:m.b]})
		}
		ai, bi = m.a+1, m.b+1
	}
	if ai < len(base) || bi < len(side) {
		out = append(out, lineHunk{start: ai, end: len(base), repl: side[bi:]})
	}
	return out
}

// lineMatches returns the matching lines of two line sequences with Myers'
// difference algorithm; ok=false when the difference is too large to build.
func lineMatches(a, b []string) ([]lineMatch, bool) {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		return nil, true
	}
	out, ok := myers(a, b)
	if !ok {
		return nil, false
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].a != out[j].a {
			return out[i].a < out[j].a
		}
		return out[i].b < out[j].b
	})
	return out, true
}

func myers(a, b []string) ([]lineMatch, bool) {
	n, m := len(a), len(b)
	max := n + m
	offset := max + 1
	v := make([]int, 2*max+3)
	states := make([][]int, 0, 64)
	stored := 1 // state 0 has one diagonal
	found := -1
	for d := 0; d <= max; d++ {
		if d > 2000 {
			return nil, false
		}
		for k := -d; k <= d; k += 2 {
			idx := offset + k
			var x int
			if k == -d || (k != d && v[idx-1] < v[idx+1]) {
				x = v[idx+1]
			} else {
				x = v[idx-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[idx] = x
			if x >= n && y >= m {
				found = d
				break
			}
		}
		stored += 2*d + 1
		if stored > 4_000_000 {
			return nil, false
		}
		row := make([]int, 2*d+1)
		for k := -d; k <= d; k++ {
			row[k+d] = v[offset+k]
		}
		states = append(states, row)
		if found >= 0 {
			break
		}
	}
	if found < 0 {
		return nil, false
	}
	var out []lineMatch
	x, y := n, m
	for d := found; d >= 0; d-- {
		prevX, prevY := 0, 0
		if d > 0 {
			prev := states[d-1]
			at := func(k int) int { return prev[k+(d-1)] }
			k := x - y
			prevK := k - 1
			switch {
			case k == -d:
				prevK = k + 1
			case k == d:
				prevK = k - 1
			case at(k-1) < at(k+1):
				prevK = k + 1
			}
			prevX = at(prevK)
			prevY = prevX - prevK
		}
		for x > prevX && y > prevY {
			x--
			y--
			out = append(out, lineMatch{a: x, b: y})
		}
		x, y = prevX, prevY
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, true
}

// updatePRMerge is the three trees and their merge for one update_pr run.
type updatePRMerge struct {
	BaseBranch   string
	BaseSHA      string
	BranchSHA    string
	MergeBaseSHA string
	Base         treeSnapshot
	Branch       treeSnapshot
	MergeBase    treeSnapshot
	Merged       treeSnapshot
	Conflicts    []string
}

// mergeUpdatePRBranch reads the three trees of a PR update and merges the
// PR branch into the default branch from their common ancestor.
func (c *Code) mergeUpdatePRBranch(ctx context.Context, p git.Provider, token, baseBranch, branch, branchSHA string) (*updatePRMerge, error) {
	baseSHA, err := p.BranchHead(ctx, token, baseBranch)
	if err != nil {
		return nil, fmt.Errorf("default branch head: %w", err)
	}
	mergeBaseSHA, err := p.MergeBase(ctx, token, baseSHA, branchSHA)
	if err != nil {
		return nil, fmt.Errorf("merge base of %s and %s: %w", baseBranch, branch, err)
	}
	return loadUpdatePRMerge(ctx, p, token, baseBranch, baseSHA, branchSHA, mergeBaseSHA)
}

func loadUpdatePRMerge(ctx context.Context, p git.Provider, token, baseBranch, baseSHA, branchSHA, mergeBaseSHA string) (*updatePRMerge, error) {
	trees := make([]treeSnapshot, 3)
	for i, ref := range []string{mergeBaseSHA, branchSHA, baseSHA} {
		entries, err := p.Tree(ctx, token, ref, "")
		if err != nil {
			return nil, fmt.Errorf("tree of %s: %w", ref, err)
		}
		trees[i] = snapshotFromTree(entries)
	}
	src := newBlobSource(p, token)
	merged, conflicts, err := mergeTreeSnapshots(ctx, src, trees[0], trees[1], trees[2], baseBranch)
	if err != nil {
		return nil, err
	}
	return &updatePRMerge{BaseBranch: baseBranch, BaseSHA: baseSHA, BranchSHA: branchSHA, MergeBaseSHA: mergeBaseSHA,
		MergeBase: trees[0], Branch: trees[1], Base: trees[2], Merged: merged, Conflicts: conflicts}, nil
}

// workingCopy returns the files to override in and remove from the default
// branch snapshot to build the working copy of update_pr.
func (m *updatePRMerge) workingCopy() (map[string][]byte, map[string]bool) {
	overrides := map[string][]byte{}
	for p, e := range m.Merged {
		if e.hasContent {
			overrides[p] = e.content
		}
	}
	omit := map[string]bool{}
	for p := range m.Base {
		if _, ok := m.Merged[p]; !ok {
			omit[p] = true
		}
	}
	return overrides, omit
}

// applyAgentChanges applies the changes of the agent, made over the merged
// working copy, to that copy.
func (m *updatePRMerge) applyAgentChanges(raw []git.FileChange) treeSnapshot {
	final := cloneSnapshot(m.Merged)
	for _, ch := range raw {
		if ch.Delete {
			delete(final, ch.Path)
			continue
		}
		final[ch.Path] = mergeEntry{}.withContent(ch.Content)
	}
	return final
}

// unresolved lists the files of the original conflicts that the agent did not
// resolve: a file with conflict markers is unchanged since the merged copy or
// still has markers. Conflicts without markers (a file changed on one side and
// deleted on the other, or binary files) keep one side of the merge, which is
// a valid resolution.
func (m *updatePRMerge) unresolved(final treeSnapshot) []string {
	var out []string
	for _, p := range m.Conflicts {
		start, sok := m.Merged[p]
		fin, fok := final[p]
		if !fok {
			continue // deleted: a resolution for a deletion conflict
		}
		if fin.hasContent && hasConflictMarkers(fin.content) {
			out = append(out, p)
			continue
		}
		if sok && start.hasContent && hasConflictMarkers(start.content) && start.sha == fin.sha {
			out = append(out, p)
		}
	}
	return out
}

func hasConflictMarkers(b []byte) bool {
	for _, line := range splitLines(b) {
		switch {
		case strings.HasPrefix(line, "<<<<<<< "), strings.HasPrefix(line, "||||||| "), strings.HasPrefix(line, ">>>>>>> "):
			return true
		}
	}
	return false
}

type updatePRFailure struct {
	class string
	err   error
}

func (e *updatePRFailure) Error() string { return e.err.Error() }

// updatePRFinalChanges validates the agent's resolution of the merge conflicts
// and returns the changes of the result relative to the default branch tree.
func updatePRFinalChanges(ctx context.Context, p git.Provider, token string, d *Description, raw []git.FileChange) ([]git.FileChange, error) {
	in := d.Input
	head, err := p.BranchHead(ctx, token, d.Branch)
	if err != nil {
		return nil, &updatePRFailure{ClassGit, fmt.Errorf("branch head: %w", err)}
	}
	if head != in.BranchSHA {
		return nil, &updatePRFailure{ClassBranchMoved, fmt.Errorf("the branch %s changed after the run of the agent", d.Branch)}
	}
	baseHead, err := p.BranchHead(ctx, token, in.BaseBranch)
	if err != nil {
		return nil, &updatePRFailure{ClassGit, fmt.Errorf("default branch head: %w", err)}
	}
	if baseHead != in.BaseSHA {
		return nil, &updatePRFailure{ClassBranchMoved, fmt.Errorf("the default branch %s changed after the run of the agent", in.BaseBranch)}
	}
	merged, err := loadUpdatePRMerge(ctx, p, token, in.BaseBranch, in.BaseSHA, in.BranchSHA, in.MergeBaseSHA)
	if err != nil {
		return nil, &updatePRFailure{ClassGit, fmt.Errorf("merge the default branch: %w", err)}
	}
	final := merged.applyAgentChanges(raw)
	if left := merged.unresolved(final); len(left) > 0 {
		return nil, &updatePRFailure{ClassConflict, fmt.Errorf("conflicts with %s remain in %s", in.BaseBranch, strings.Join(left, ", "))}
	}
	changes, err := diffSnapshots(ctx, newBlobSource(p, token), merged.Base, final)
	if err != nil {
		return nil, &updatePRFailure{ClassGit, err}
	}
	d.MergeParentSHA = in.BaseSHA
	return changes, nil
}
