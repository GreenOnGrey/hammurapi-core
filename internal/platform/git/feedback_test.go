package git

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func serve(t *testing.T, routes map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for suffix, body := range routes {
			if strings.HasSuffix(r.URL.Path, suffix) {
				if s, ok := body.(string); ok {
					_, _ = w.Write([]byte(s))
					return
				}
				if code, ok := body.(int); ok {
					w.WriteHeader(code)
					return
				}
				_ = json.NewEncoder(w).Encode(body)
				return
			}
		}
		http.NotFound(w, r)
	}))
}

// FTR.HMR.DEV-0004 qa REG-02: the feedback of a GitHub PR — comments of every kind in their order, the failed
// checks with the end of the log of an Actions job, a failed commit status; a log without permission is skipped.
func TestGitHubPRFeedback(t *testing.T) {
	log := strings.Repeat("ok line\n", 200) + "--- FAIL: TestQA03_Discount (0.01s)\n    discount_test.go:12: got 5, want 10\n"
	srv := serve(t, map[string]any{
		"/issues/7/comments": []map[string]any{{"user": map[string]any{"login": "ira"}, "body": "Please rename the handler", "created_at": "2026-11-10T10:00:00Z"}},
		"/pulls/7/reviews": []map[string]any{
			{"user": map[string]any{"login": "max"}, "body": "", "state": "APPROVED", "submitted_at": "2026-11-10T09:00:00Z"},
			{"user": map[string]any{"login": "max"}, "body": "The discount is wrong", "state": "CHANGES_REQUESTED", "submitted_at": "2026-11-10T11:00:00Z"}},
		"/pulls/7/comments": []map[string]any{{"user": map[string]any{"login": "max"}, "body": "off by one", "path": "discount.go", "line": 12, "created_at": "2026-11-10T08:00:00Z"}},
		"/commits/abc/check-runs": map[string]any{"check_runs": []map[string]any{
			{"id": 11, "name": "test", "status": "completed", "conclusion": "failure", "html_url": "http://ci/11", "app": map[string]any{"slug": "github-actions"},
				"output": map[string]any{"title": "1 failed", "summary": "", "text": ""}},
			{"id": 12, "name": "lint", "status": "completed", "conclusion": "success", "app": map[string]any{"slug": "github-actions"}},
			{"id": 13, "name": "e2e", "status": "completed", "conclusion": "timed_out", "app": map[string]any{"slug": "github-actions"}}}},
		"/actions/jobs/11/logs": log,
		"/actions/jobs/13/logs": http.StatusForbidden,
		"/commits/abc/statuses": []map[string]any{
			{"context": "deploy", "state": "failure", "description": "preview failed", "target_url": "http://d"},
			{"context": "deploy", "state": "success"},
			{"context": "cov", "state": "success"}},
	})
	defer srv.Close()
	fb, err := NewGitHub(srv.URL, srv.URL, "o/r", "", "").PRFeedback(context.Background(), "tok", 7, "abc")
	if err != nil {
		t.Fatal(err)
	}
	var who []string
	for _, c := range fb.Comments {
		who = append(who, c.Author+":"+c.Body)
	}
	if got := strings.Join(who, " | "); got != "max:off by one | ira:Please rename the handler | max:Changes requested. The discount is wrong" {
		t.Fatalf("comments %q", got)
	}
	if fb.Comments[0].Path != "discount.go" || fb.Comments[0].Line != 12 {
		t.Fatalf("line comment %+v", fb.Comments[0])
	}
	if len(fb.Failed) != 3 || fb.Failed[0].Name != "test" || fb.Failed[1].Name != "e2e" || fb.Failed[2].Name != "deploy" {
		t.Fatalf("failed %+v", fb.Failed)
	}
	if l := fb.Failed[0].Log; !strings.HasSuffix(l, "got 5, want 10") || strings.Count(l, "\n") >= feedbackLogLines || fb.Failed[0].Output != "1 failed" {
		t.Fatalf("the end of the log %q", l)
	}
	if fb.Failed[1].Log != "" {
		t.Fatalf("a log without permission %q", fb.Failed[1].Log)
	}
	// without a head only the comments are read
	if fb, err := NewGitHub(srv.URL, srv.URL, "o/r", "", "").PRFeedback(context.Background(), "tok", 7, ""); err != nil || len(fb.Failed) != 0 || len(fb.Comments) != 3 {
		t.Fatalf("no sha: %+v %v", fb, err)
	}
}

// REG-03: the feedback of a GitLab MR — notes without the system ones, the failed jobs of the last pipeline.
func TestGitLabPRFeedback(t *testing.T) {
	srv := serve(t, map[string]any{
		"/merge_requests/4/notes": []map[string]any{
			{"body": "added 1 commit", "system": true, "created_at": "2026-11-10T12:00:00Z", "author": map[string]any{"username": "bot"}},
			{"body": "use the new API", "system": false, "created_at": "2026-11-10T11:00:00Z", "author": map[string]any{"username": "ira"},
				"position": map[string]any{"new_path": "api.go", "new_line": 3}}},
		"/repository/commits/abc": map[string]any{"last_pipeline": map[string]any{"id": 90}},
		"/pipelines/90/jobs": []map[string]any{
			{"id": 1, "name": "unit", "stage": "test", "web_url": "http://j/1", "failure_reason": "script_failure"},
			{"id": 2, "name": "flaky", "stage": "test", "allow_failure": true}},
		"/jobs/1/trace": "FAIL api_test.go\n",
	})
	defer srv.Close()
	fb, err := NewGitLab(srv.URL, srv.URL, "g/r", "", "").PRFeedback(context.Background(), "tok", 4, "abc")
	if err != nil {
		t.Fatal(err)
	}
	if len(fb.Comments) != 1 || fb.Comments[0].Author != "ira" || fb.Comments[0].Path != "api.go" || fb.Comments[0].Line != 3 {
		t.Fatalf("notes %+v", fb.Comments)
	}
	if len(fb.Failed) != 1 || fb.Failed[0].Name != "test: unit" || fb.Failed[0].Log != "FAIL api_test.go" || fb.Failed[0].Output != "script_failure" {
		t.Fatalf("jobs %+v", fb.Failed)
	}
}

// PRT-04: find the open PR of the branch on GitHub and GitLab.
func TestFindOpenPR(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/repos/o/r/pulls"):
			if r.URL.Query().Get("state") != "open" || r.URL.Query().Get("head") != "o:hammurapi/FTR.1/core" {
				t.Fatalf("github query %q", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 21, "html_url": "http://pr/21", "title": "Other", "head": map[string]any{"ref": "other", "sha": "s1"}},
				{"number": 22, "html_url": "http://pr/22", "title": "Core", "head": map[string]any{"ref": "hammurapi/FTR.1/core", "sha": "s2"}},
			})
		case strings.HasSuffix(r.URL.Path, "/merge_requests"):
			if r.URL.Query().Get("state") != "opened" || r.URL.Query().Get("source_branch") != "hammurapi/FTR.1/core" {
				t.Fatalf("gitlab query %q", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"iid": 22, "web_url": "http://mr/22", "title": "Core", "source_branch": "hammurapi/FTR.1/core", "sha": "s2"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	gh, err := NewGitHub(srv.URL, srv.URL, "o/r", "", "").FindOpenPR(context.Background(), "tok", "hammurapi/FTR.1/core")
	if err != nil || gh.Number != 22 || gh.URL != "http://pr/22" || gh.HeadSHA != "s2" {
		t.Fatalf("github %+v %v", gh, err)
	}
	gl, err := NewGitLab(srv.URL, srv.URL, "g/r", "", "").FindOpenPR(context.Background(), "tok", "hammurapi/FTR.1/core")
	if err != nil || gl.Number != 22 || gl.URL != "http://mr/22" || gl.HeadSHA != "s2" {
		t.Fatalf("gitlab %+v %v", gl, err)
	}
}

func TestClip(t *testing.T) {
	if got := clip("привет мир", 7); got != "при …" {
		t.Fatalf("%q", got)
	}
}

// FTR.HMR.DEV-0004 qa PRM-08, FTR.HMR.CMN-0007 qa CT-26: FailedChecks of GitHub returns every failed check run across pages
// and the latest failed commit statuses, with the whole log of an Actions job (not only its end).
func TestGitHubFailedChecks(t *testing.T) {
	early := "ERROR speclint: qa-not-in-code ACT-04\n"
	long := strings.Repeat("a line of the log\n", 500) + "final failure line\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/commits/abc/check-runs"):
			page := r.URL.Query().Get("page")
			runs := []map[string]any{}
			if page == "1" {
				for i := 0; i < 5; i++ {
					runs = append(runs, map[string]any{"id": 1000 + i, "name": "fail-" + strconv.Itoa(i), "status": "completed", "conclusion": "failure",
						"html_url": "http://ci/" + strconv.Itoa(i), "app": map[string]any{"slug": "github-actions"},
						"output": map[string]any{"title": "failed " + strconv.Itoa(i)}})
				}
				for i := 0; i < 95; i++ {
					runs = append(runs, map[string]any{"id": 2000 + i, "name": "ok-" + strconv.Itoa(i), "status": "completed", "conclusion": "success"})
				}
			} else {
				for i := 5; i < 10; i++ {
					runs = append(runs, map[string]any{"id": 1000 + i, "name": "fail-" + strconv.Itoa(i), "status": "completed", "conclusion": "failure",
						"app": map[string]any{"slug": "github-actions"}})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 105, "check_runs": runs})
		case strings.Contains(r.URL.Path, "/actions/jobs/") && strings.HasSuffix(r.URL.Path, "/logs"):
			if strings.Contains(r.URL.Path, "/actions/jobs/1000/") {
				_, _ = w.Write([]byte(early + long))
				return
			}
			_, _ = w.Write([]byte("short log\n"))
		case strings.HasSuffix(r.URL.Path, "/commits/abc/statuses"):
			page := r.URL.Query().Get("page")
			statuses := []map[string]any{}
			if page == "1" {
				for i := 0; i < 99; i++ {
					statuses = append(statuses, map[string]any{"context": "ok-" + strconv.Itoa(i), "state": "success"})
				}
				statuses = append(statuses, map[string]any{"context": "deploy", "state": "failure", "description": "old", "target_url": "http://d1"})
			} else {
				statuses = append(statuses, map[string]any{"context": "deploy", "state": "success"},
					map[string]any{"context": "release", "state": "error", "description": "new release failed", "target_url": "http://d2"})
			}
			_ = json.NewEncoder(w).Encode(statuses)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	checks, err := NewGitHub(srv.URL, srv.URL, "o/r", "", "").FailedChecks(context.Background(), "tok", "abc")
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) != 12 {
		t.Fatalf("failed checks %d: %+v", len(checks), checks)
	}
	if checks[0].Name != "fail-0" || checks[9].Name != "fail-9" || checks[10].Name != "deploy" || checks[10].Output != "old" ||
		checks[11].Name != "release" || checks[11].Output != "new release failed" {
		t.Fatalf("failed checks %+v", checks)
	}
	if !strings.HasPrefix(checks[0].Log, early) || !strings.Contains(checks[0].Log, "final failure line") || len(checks[0].Log) < len(early+long)-1 {
		t.Fatalf("the full log is cut: %d bytes", len(checks[0].Log))
	}
	if checks[0].Output != "failed 0" || checks[0].URL != "http://ci/0" {
		t.Fatalf("output %+v", checks[0])
	}
}

// FTR.HMR.DEV-0004 qa PRM-08, FTR.HMR.CMN-0007 qa CT-26: FailedChecks of GitLab returns all failed jobs across pages with
// their full traces; allow_failure jobs are not failures.
func TestGitLabFailedChecks(t *testing.T) {
	early := "ERROR speclint: qa-not-in-code ACT-04\n"
	long := strings.Repeat("trace line\n", 600) + "final\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/repository/commits/abc"):
			_ = json.NewEncoder(w).Encode(map[string]any{"last_pipeline": map[string]any{"id": 90}})
		case strings.HasSuffix(r.URL.Path, "/pipelines/90/jobs"):
			page := r.URL.Query().Get("page")
			jobs := []map[string]any{}
			if page == "1" {
				for i := 1; i <= 10; i++ {
					jobs = append(jobs, map[string]any{"id": i, "name": "job-" + strconv.Itoa(i), "stage": "test", "web_url": "http://j/" + strconv.Itoa(i), "failure_reason": "script_failure"})
				}
				for i := 0; i < 90; i++ {
					jobs = append(jobs, map[string]any{"id": 500 + i, "name": "flaky-" + strconv.Itoa(i), "stage": "test", "allow_failure": true})
				}
			} else {
				jobs = append(jobs, map[string]any{"id": 11, "name": "job-11", "stage": "lint", "web_url": "http://j/11", "failure_reason": "script_failure"})
			}
			_ = json.NewEncoder(w).Encode(jobs)
		case strings.Contains(r.URL.Path, "/jobs/") && strings.HasSuffix(r.URL.Path, "/trace"):
			if strings.HasSuffix(r.URL.Path, "/jobs/1/trace") {
				_, _ = w.Write([]byte(early + long))
				return
			}
			_, _ = w.Write([]byte("FAIL\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	checks, err := NewGitLab(srv.URL, srv.URL, "g/r", "", "").FailedChecks(context.Background(), "tok", "abc")
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) != 11 {
		t.Fatalf("failed checks %d: %+v", len(checks), checks)
	}
	if checks[0].Name != "test: job-1" || checks[10].Name != "lint: job-11" {
		t.Fatalf("failed checks %+v", checks)
	}
	if !strings.HasPrefix(checks[0].Log, early) || !strings.Contains(checks[0].Log, "final") || len(checks[0].Log) < len(early+long)-1 {
		t.Fatalf("the full trace is cut: %d bytes", len(checks[0].Log))
	}
}
