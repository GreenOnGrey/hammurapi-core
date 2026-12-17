package git

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// FTR.HMR.CMN-0007 qa CT-03: GitHub merge base and a merge commit with the
// default branch as the second parent.
func TestGitHubMergeBaseAndCommitMerge(t *testing.T) {
	var parents []string
	var baseTree string
	var treeEntries []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/compare/"):
			if !strings.Contains(r.URL.Path, "base...head") {
				t.Errorf("compare path %s", r.URL.Path)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"merge_base_commit": map[string]string{"sha": "base"}})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/git/ref/heads/feature/X"):
			_, _ = w.Write([]byte(`{"object":{"sha":"head"}}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/git/commits/parent"):
			_, _ = w.Write([]byte(`{"tree":{"sha":"tree-parent"}}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/blobs"):
			_, _ = w.Write([]byte(`{"sha":"blob1"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/trees"):
			var req struct {
				BaseTree string           `json:"base_tree"`
				Tree     []map[string]any `json:"tree"`
			}
			_ = json.Unmarshal(body, &req)
			baseTree, treeEntries = req.BaseTree, req.Tree
			_, _ = w.Write([]byte(`{"sha":"tree-merged"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/commits"):
			var req struct {
				Parents []string `json:"parents"`
				Tree    string   `json:"tree"`
			}
			_ = json.Unmarshal(body, &req)
			parents = req.Parents
			if req.Tree != "tree-merged" {
				t.Errorf("tree %s", req.Tree)
			}
			_, _ = w.Write([]byte(`{"sha":"mergecommit"}`))
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/git/refs/heads/feature/X"):
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	gh := NewGitHub(srv.URL, srv.URL, "o/r", "", "")
	ctx := context.Background()
	mb, err := gh.MergeBase(ctx, "tok", "base", "head")
	if err != nil || mb != "base" {
		t.Fatalf("merge base: %q %v", mb, err)
	}
	sha, err := gh.CommitMerge(ctx, "tok", "feature/X", "merge", []FileChange{
		{Path: "new.go", Content: []byte("n")}, {Path: "old.go", Delete: true}}, "parent")
	if err != nil || sha != "mergecommit" {
		t.Fatalf("commit merge: %q %v", sha, err)
	}
	if strings.Join(parents, ",") != "head,parent" {
		t.Fatalf("parents: %v", parents)
	}
	if baseTree != "tree-parent" || len(treeEntries) != 2 || treeEntries[1]["sha"] != nil {
		t.Fatalf("tree: %s %v", baseTree, treeEntries)
	}
}

// CT-03: GitLab creates the commit over the default branch parent and replaces
// the branch, because its commits API has no multi-parent commits.
func TestGitLabMergeBaseAndCommitMerge(t *testing.T) {
	var payload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repository/merge_base"):
			if r.URL.Query().Get("refs[]") == "" {
				t.Errorf("merge_base query %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"id":"base"}`))
		case r.Method == http.MethodHead && strings.Contains(r.URL.Path, "/repository/files/existing.go"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repository/commits"):
			_ = json.NewDecoder(r.Body).Decode(&payload)
			_, _ = w.Write([]byte(`{"id":"mergecommit"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	gl := NewGitLab(srv.URL, srv.URL, "o/r", "", "")
	ctx := context.Background()
	mb, err := gl.MergeBase(ctx, "tok", "base", "head")
	if err != nil || mb != "base" {
		t.Fatalf("merge base: %q %v", mb, err)
	}
	sha, err := gl.CommitMerge(ctx, "tok", "feature/X", "merge", []FileChange{
		{Path: "existing.go", Content: []byte("e")}, {Path: "new.go", Content: []byte("n")}, {Path: "old.go", Delete: true}}, "parent")
	if err != nil || sha != "mergecommit" {
		t.Fatalf("commit merge: %q %v", sha, err)
	}
	if payload["start_sha"] != "parent" || payload["force"] != true {
		t.Fatalf("payload: %v", payload)
	}
	actions, _ := payload["actions"].([]any)
	if len(actions) != 3 {
		t.Fatalf("actions: %v", actions)
	}
	first := actions[0].(map[string]any)
	second := actions[1].(map[string]any)
	third := actions[2].(map[string]any)
	if first["action"] != "update" || second["action"] != "create" || third["action"] != "delete" {
		t.Fatalf("actions: %v", actions)
	}
}
