//go:build integration

package itest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/mock/gomock"

	"github.com/GreenOnGrey/hammurapi-core/internal/cycledata"
	"github.com/GreenOnGrey/hammurapi-core/internal/domain"
	"github.com/GreenOnGrey/hammurapi-core/internal/features/codegen"
	"github.com/GreenOnGrey/hammurapi-core/internal/features/prsync"
	"github.com/GreenOnGrey/hammurapi-core/internal/features/workflows"
	"github.com/GreenOnGrey/hammurapi-core/internal/platform/agent"
	"github.com/GreenOnGrey/hammurapi-core/internal/platform/git"
	gmocks "github.com/GreenOnGrey/hammurapi-core/internal/platform/git/mocks"
	"github.com/GreenOnGrey/hammurapi-core/internal/platform/nabu"
	"github.com/GreenOnGrey/hammurapi-core/internal/platform/postgres"
	"github.com/GreenOnGrey/hammurapi-core/internal/specdata"
)

type fixedBindings struct{}

func (fixedBindings) AgentFor(context.Context, agent.Scenario) string { return "code-agent" }

// updatePRNabu serves the client endpoints needed by code.start: an OAuth token, uploads and runs.
func updatePRNabu(t *testing.T) (*httptest.Server, func() nabu.RunInput) {
	t.Helper()
	var mu sync.Mutex
	var started []nabu.RunInput
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/oauth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "expires_in": 3600})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/client/v1/uploads/"):
			_, _ = w.Write([]byte(`{"id":"u","files":0,"bytes":0}`))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/client/v1/agents/") && strings.HasSuffix(r.URL.Path, "/runs"):
			var in nabu.RunInput
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			started = append(started, in)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"runId": "00000000-0000-0000-0000-000000000001", "eventsUrl": "http://events", "eventsToken": "et"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	last := func() nabu.RunInput {
		mu.Lock()
		defer mu.Unlock()
		if len(started) == 0 {
			return nabu.RunInput{}
		}
		return started[len(started)-1]
	}
	return srv, last
}

type updatePRFixture struct {
	ctx     context.Context
	pool    *pgxpool.Pool
	store   specdata.Store
	feature *specdata.Feature
	service uuid.UUID
	branch  string
}

func newUpdatePRFixture(t *testing.T, prefix string) (*updatePRFixture, func()) {
	t.Helper()
	ctx := context.Background()
	url, drop, err := freshDB(ctx, prefix)
	must(t, err)
	pool, err := postgres.Connect(ctx, url)
	must(t, err)
	must(t, postgres.Migrate(ctx, url))
	var user, sys, svc uuid.UUID
	must(t, pool.QueryRow(ctx, `INSERT INTO users (provider_uid, username, display_name, agent_name, agent_tone)
		VALUES ($1, 'ira', 'Ira', 'Hammurapi', 'business') RETURNING id`, prefix+"-u").Scan(&user))
	must(t, pool.QueryRow(ctx, `WITH d AS (INSERT INTO domains (key, name) VALUES ('FMS', 'Fleet') RETURNING id)
		INSERT INTO systems (domain_id, key, name) SELECT id, 'CAR', 'Cars' FROM d RETURNING id`).Scan(&sys))
	must(t, pool.QueryRow(ctx, `INSERT INTO services (key, name, repo, source) VALUES ('pricing', 'pricing', 'fms/pricing', 'manual') RETURNING id`).Scan(&svc))
	store := specdata.NewPG(pool)
	f := &specdata.Feature{UniqueID: "FTR.FMS.CAR-0005", SystemID: sys, Number: 5, Title: "Usage", Branch: "feature/FTR.FMS.CAR-0005",
		PRNumber: 15, PRURL: "u", Phase: domain.PhaseCodegen, CreatedBy: user}
	must(t, store.InsertFeature(ctx, f))
	_, err = pool.Exec(ctx, `INSERT INTO feature_services (feature_id, service_id) VALUES ($1, $2)`, f.ID, svc)
	must(t, err)
	cleanup := func() {
		pool.Close()
		drop()
	}
	return &updatePRFixture{ctx: ctx, pool: pool, store: store, feature: f, service: svc,
		branch: git.ServiceBranch(f.UniqueID, "pricing")}, cleanup
}

func describeMocks(gp *gmocks.MockProvider, repo *gmocks.MockProvider) {
	gp.EXPECT().ForRepo("fms/pricing").Return(repo).AnyTimes()
	gp.EXPECT().BotToken(gomock.Any()).Return("bt", nil).AnyTimes()
	gp.EXPECT().GetFile(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, git.ErrNotFound).AnyTimes()
	gp.EXPECT().Tree(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	repo.EXPECT().BotToken(gomock.Any()).Return("tok", nil).AnyTimes()
	repo.EXPECT().DefaultBranch(gomock.Any(), "tok").Return("trunk", nil)
}

func newUpdatePRTask(t *testing.T, f *updatePRFixture) uuid.UUID {
	t.Helper()
	id, err := codegen.StartTask(f.ctx, f.pool, codegen.TaskSpec{Type: codegen.TaskUpdatePR, FeatureID: &f.feature.ID, ServiceID: f.service,
		Input: codegen.TaskInput{PRNumber: 15}})
	must(t, err)
	return id
}

func startUpdatePR(t *testing.T, f *updatePRFixture, c *codegen.Code, id uuid.UUID) []workflows.NewEvent {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"taskId": id.String()})
	evs, err := c.Start(f.ctx, workflows.RunRef{ID: id}, raw)
	must(t, err)
	return evs
}

// FTR.HMR.CMN-0007 qa CT-26: update_pr passes all failed checks of the PR head to the agent even
// when UpdatePRBranch succeeded and there are no conflicts; the checks are read regardless of ci_status.
func TestUpdatePRStartWithFailedChecks(t *testing.T) {
	f, cleanup := newUpdatePRFixture(t, "updprfail")
	defer cleanup()
	srv, lastRun := updatePRNabu(t)
	checks := []git.FailedCheck{{Name: "speclint", URL: "http://ci/1", Output: "14 errors",
		Log: "ERROR speclint: qa-not-in-code ACT-04\nall other errors"}}
	ctrl := gomock.NewController(t)
	gp, repo := gmocks.NewMockProvider(ctrl), gmocks.NewMockProvider(ctrl)
	describeMocks(gp, repo)
	repo.EXPECT().GetPR(gomock.Any(), "tok", 15).Return(&git.PRInfo{Number: 15, URL: "http://pr/15", State: "open", Branch: f.branch, HeadSHA: "old"}, nil)
	repo.EXPECT().FailedChecks(gomock.Any(), "tok", "old").Return(checks, nil)
	repo.EXPECT().UpdatePRBranch(gomock.Any(), "tok", 15).Return(nil)
	repo.EXPECT().BranchHead(gomock.Any(), "tok", f.branch).Return("updated", nil)
	repo.EXPECT().ListFiles(gomock.Any(), "tok", f.branch, "").Return([]string{}, nil)
	c := &codegen.Code{Pool: f.pool, Store: f.store, Git: gp, Nabu: nabu.New(srv.URL, "id", "secret"), Bindings: fixedBindings{}}
	id := newUpdatePRTask(t, f)
	evs := startUpdatePR(t, f, c, id)
	if len(evs) != 1 || evs[0].Type != "started" {
		t.Fatalf("events %+v", evs)
	}
	run := lastRun()
	for _, want := range []string{"Failed CI checks of the PR", "speclint", "ERROR speclint: qa-not-in-code ACT-04", "all other errors"} {
		if !strings.Contains(run.Input, want) {
			t.Fatalf("prompt lacks %q:\n%s", want, run.Input)
		}
	}
	if strings.Contains(run.Input, "<<<<<<< ours") {
		t.Fatalf("prompt has conflict markers without conflicts:\n%s", run.Input)
	}
	tk, err := cycledata.New(f.pool).TaskByID(f.ctx, id)
	must(t, err)
	var in codegen.TaskInput
	must(t, json.Unmarshal(tk.Input, &in))
	if tk.Status != "running" || in.Feedback == nil || len(in.Feedback.Failed) != 1 || in.Feedback.Failed[0].Log != checks[0].Log {
		t.Fatalf("task %+v input %+v", tk, in)
	}
}

// FTR.HMR.CMN-0007 qa CT-27: a clean local three-way merge with failed checks launches the agent
// with the merged working copy and keeps the merge snapshot for the merge commit.
func TestUpdatePRStartCleanMergeWithFailedChecks(t *testing.T) {
	f, cleanup := newUpdatePRFixture(t, "updprmerge")
	defer cleanup()
	srv, lastRun := updatePRNabu(t)
	base, ours, theirs := map[string]string{"pr.txt": "base\n", "main.txt": "base\n"},
		map[string]string{"pr.txt": "feature\n", "main.txt": "base\n"},
		map[string]string{"pr.txt": "base\n", "main.txt": "main\n"}
	contents := map[string]string{}
	for _, m := range []map[string]string{base, ours, theirs} {
		for _, body := range m {
			contents[git.BlobSHA([]byte(body))] = body
		}
	}
	entries := func(m map[string]string) []git.TreeEntry {
		out := []git.TreeEntry{}
		for p, body := range m {
			out = append(out, git.TreeEntry{Path: p, SHA: git.BlobSHA([]byte(body))})
		}
		return out
	}
	checks := []git.FailedCheck{{Name: "test", URL: "http://ci/2", Log: "--- FAIL: TestQA05"}}
	ctrl := gomock.NewController(t)
	gp, repo := gmocks.NewMockProvider(ctrl), gmocks.NewMockProvider(ctrl)
	describeMocks(gp, repo)
	repo.EXPECT().GetPR(gomock.Any(), "tok", 15).Return(&git.PRInfo{Number: 15, URL: "http://pr/15", State: "open", Branch: f.branch, HeadSHA: "old"}, nil)
	repo.EXPECT().FailedChecks(gomock.Any(), "tok", "old").Return(checks, nil)
	repo.EXPECT().UpdatePRBranch(gomock.Any(), "tok", 15).Return(&git.APIError{Provider: "github", Status: 422, Message: "conflict"})
	repo.EXPECT().BranchHead(gomock.Any(), "tok", f.branch).Return("brhead", nil)
	repo.EXPECT().BranchHead(gomock.Any(), "tok", "trunk").Return("basehead", nil).AnyTimes()
	repo.EXPECT().IsAncestor(gomock.Any(), "tok", "basehead", "brhead").Return(false, nil)
	repo.EXPECT().MergeBase(gomock.Any(), "tok", "basehead", "brhead").Return("mbhead", nil)
	repo.EXPECT().Tree(gomock.Any(), "tok", "mbhead", "").Return(entries(base), nil)
	repo.EXPECT().Tree(gomock.Any(), "tok", "brhead", "").Return(entries(ours), nil)
	repo.EXPECT().Tree(gomock.Any(), "tok", "basehead", "").Return(entries(theirs), nil)
	repo.EXPECT().Blob(gomock.Any(), "tok", gomock.Any()).DoAndReturn(func(_ context.Context, _, sha string) ([]byte, error) {
		return []byte(contents[sha]), nil
	}).AnyTimes()
	repo.EXPECT().ListFiles(gomock.Any(), "tok", "trunk", "").Return([]string{}, nil)
	c := &codegen.Code{Pool: f.pool, Store: f.store, Git: gp, Nabu: nabu.New(srv.URL, "id", "secret"), Bindings: fixedBindings{}}
	id := newUpdatePRTask(t, f)
	evs := startUpdatePR(t, f, c, id)
	if len(evs) != 1 || evs[0].Type != "started" {
		t.Fatalf("events %+v", evs)
	}
	run := lastRun()
	for _, want := range []string{"merged into this PR; the merge has no conflicts", "Failed CI checks of the PR", "--- FAIL: TestQA05"} {
		if !strings.Contains(run.Input, want) {
			t.Fatalf("prompt lacks %q:\n%s", want, run.Input)
		}
	}
	if strings.Contains(run.Input, "<<<<<<< ours") {
		t.Fatalf("prompt has conflict markers in a clean merge:\n%s", run.Input)
	}
	tk, err := cycledata.New(f.pool).TaskByID(f.ctx, id)
	must(t, err)
	var in codegen.TaskInput
	must(t, json.Unmarshal(tk.Input, &in))
	if in.BaseBranch != "trunk" || in.BaseSHA != "basehead" || in.BranchSHA != "brhead" || in.MergeBaseSHA != "mbhead" ||
		in.Feedback == nil || len(in.Feedback.Failed) != 1 {
		t.Fatalf("merge input %+v", in)
	}
}

// FTR.HMR.DEV-0004 qa PRM-07: an error while reading the failed checks fails update_pr as a git error
// instead of treating the PR as having no failed checks.
func TestUpdatePRStartFailedChecksError(t *testing.T) {
	f, cleanup := newUpdatePRFixture(t, "updprerr")
	defer cleanup()
	ctrl := gomock.NewController(t)
	gp, repo := gmocks.NewMockProvider(ctrl), gmocks.NewMockProvider(ctrl)
	describeMocks(gp, repo)
	repo.EXPECT().GetPR(gomock.Any(), "tok", 15).Return(&git.PRInfo{Number: 15, URL: "http://pr/15", State: "open", Branch: f.branch, HeadSHA: "old"}, nil)
	repo.EXPECT().FailedChecks(gomock.Any(), "tok", "old").Return(nil, errors.New("github: 403 forbidden"))
	c := &codegen.Code{Pool: f.pool, Store: f.store, Git: gp}
	id := newUpdatePRTask(t, f)
	evs := startUpdatePR(t, f, c, id)
	if len(evs) != 0 {
		t.Fatalf("events %+v", evs)
	}
	tk, err := cycledata.New(f.pool).TaskByID(f.ctx, id)
	must(t, err)
	if tk.Status != "failed" || tk.ErrorClass == nil || *tk.ErrorClass != codegen.ClassGit || tk.Error == nil || !strings.Contains(*tk.Error, "failed checks") {
		t.Fatalf("task %+v", tk)
	}
}

// FTR.HMR.DEV-0004 qa PCI-10, PCI-04, PCI-05: a code task that moves the head of an existing PR clears its
// CI status so the sync fetches the checks of the new head (even when the old status was none).
func TestStorePRClearsCIOnNewHead(t *testing.T) {
	f, cleanup := newUpdatePRFixture(t, "updprci")
	defer cleanup()
	cd := cycledata.New(f.pool)
	pr := &cycledata.PR{Repo: "fms/pricing", Number: 15, URL: "http://pr/15", Title: "t", Branch: f.branch, Kind: "service",
		FeatureID: f.feature.ID, ServiceID: &f.service, ByAgent: true, State: "open", Review: "required", HeadSHA: "old"}
	must(t, cd.UpsertPR(f.ctx, pr))
	must(t, cd.SetPRCI(f.ctx, pr.ID, git.CINone))

	ctrl := gomock.NewController(t)
	gp, repo := gmocks.NewMockProvider(ctrl), gmocks.NewMockProvider(ctrl)
	describeMocks(gp, repo)
	calls := 0
	repo.EXPECT().GetPR(gomock.Any(), "tok", 15).DoAndReturn(func(_ context.Context, _ string, _ int) (*git.PRInfo, error) {
		calls++
		head := "old"
		if calls > 1 {
			head = "new"
		}
		return &git.PRInfo{Number: 15, URL: "http://pr/15", Title: "t", State: "open", Branch: f.branch, HeadSHA: head}, nil
	}).Times(2)
	repo.EXPECT().FailedChecks(gomock.Any(), "tok", "old").Return([]git.FailedCheck{}, nil)
	repo.EXPECT().UpdatePRBranch(gomock.Any(), "tok", 15).Return(nil)
	c := &codegen.Code{Pool: f.pool, Store: f.store, Git: gp}
	id := newUpdatePRTask(t, f)
	evs := startUpdatePR(t, f, c, id)
	if len(evs) != 0 {
		t.Fatalf("a PR without conflicts and failed checks starts no agent: %+v", evs)
	}
	tk, err := cd.TaskByID(f.ctx, id)
	must(t, err)
	if tk.Status != "succeeded" {
		t.Fatalf("task %+v", tk)
	}
	got, err := cd.PRByID(f.ctx, pr.ID)
	must(t, err)
	if got.HeadSHA != "new" || got.CIStatus != nil {
		t.Fatalf("PR after the task: head %q ci %v", got.HeadSHA, got.CIStatus)
	}

	// The next sync pass reads the checks of the new head and records the failure.
	ctrl2 := gomock.NewController(t)
	gp2, repo2 := gmocks.NewMockProvider(ctrl2), gmocks.NewMockProvider(ctrl2)
	gp2.EXPECT().ForRepo("fms/pricing").Return(repo2).AnyTimes()
	repo2.EXPECT().BotToken(gomock.Any()).Return("tok", nil).AnyTimes()
	repo2.EXPECT().GetPR(gomock.Any(), "tok", 15).Return(&git.PRInfo{Number: 15, Title: "t", State: "open", HeadSHA: "new"}, nil)
	repo2.EXPECT().CommitCI(gomock.Any(), "tok", "new").Return(git.CIFailure, nil)
	sync := &prsync.Service{Pool: f.pool, Git: gp2}
	must(t, sync.Pass(f.ctx))
	got, err = cd.PRByID(f.ctx, pr.ID)
	must(t, err)
	if got.CIStatus == nil || *got.CIStatus != git.CIFailure {
		t.Fatalf("PR ci after sync: %v", got.CIStatus)
	}
}
