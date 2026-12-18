package git

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// FTR.HMR.DEV-0004 qa PRV-01: GetPR reads GitHub's reviewDecision and maps it to the local review states.
func TestGitHubReviewDecision(t *testing.T) {
	cases := map[string]string{
		"CHANGES_REQUESTED": ReviewChangesRequested,
		"APPROVED":          ReviewApproved,
		"REVIEW_REQUIRED":   ReviewRequired,
		"":                  ReviewNone,
	}
	for decision, want := range cases {
		t.Run(decision, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v3/repos/o/r/pulls/7":
					_, _ = w.Write([]byte(`{"number":7,"html_url":"http://pr/7","title":"t","state":"open","head":{"ref":"b","sha":"h"},"mergeable":true}`))
				case "/api/graphql":
					var req struct {
						Query     string         `json:"query"`
						Variables map[string]any `json:"variables"`
					}
					_ = json.NewDecoder(r.Body).Decode(&req)
					if req.Variables["owner"] != "o" || req.Variables["name"] != "r" || req.Variables["number"] != float64(7) {
						t.Errorf("variables %v", req.Variables)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"reviewDecision": decision}}},
					})
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			info, err := NewGitHub(srv.URL, srv.URL, "o/r", "", "").GetPR(context.Background(), "tok", 7)
			if err != nil || info.Review != want {
				t.Fatalf("decision %q: review %q %v", decision, info.Review, err)
			}
		})
	}
}

// FTR.HMR.DEV-0004 qa PRV-01: an unavailable review decision does not fail the PR sync.
func TestGitHubReviewDecisionErrorIgnored(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/o/r/pulls/7":
			_, _ = w.Write([]byte(`{"number":7,"title":"t","state":"open","head":{"ref":"b","sha":"h"}}`))
		case "/api/graphql":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	info, err := NewGitHub(srv.URL, srv.URL, "o/r", "", "").GetPR(context.Background(), "tok", 7)
	if err != nil || info.Review != "" || info.HeadSHA != "h" {
		t.Fatalf("info %+v %v", info, err)
	}
}

// FTR.HMR.DEV-0004 qa PRV-01: a dismissed GitHub review is normalized into a review event.
func TestParseHookDismissedReview(t *testing.T) {
	gh := NewGitHub("", "", "o/r", "", "")
	h := http.Header{}
	h.Set("X-GitHub-Event", "pull_request_review")
	h.Set("X-GitHub-Delivery", "d1")
	body := []byte(`{"action":"dismissed","repository":{"full_name":"o/r"},"review":{"state":"dismissed","user":{"login":"anna"}},"pull_request":{"number":7}}`)
	ev, err := gh.ParseHook(h, body)
	if err != nil || ev == nil || ev.Kind != "review" || ev.Review == nil {
		t.Fatalf("ev %+v err %v", ev, err)
	}
	if ev.Review.Number != 7 || ev.Review.State != "dismissed" || ev.Review.Author != "anna" || ev.Review.EventID != "github:d1" {
		t.Fatalf("review %+v", ev.Review)
	}
}
