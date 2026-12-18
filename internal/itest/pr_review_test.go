//go:build integration

package itest

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"

	"github.com/GreenOnGrey/hammurapi-core/internal/cycledata"
	"github.com/GreenOnGrey/hammurapi-core/internal/features/webhooks"
	"github.com/GreenOnGrey/hammurapi-core/internal/platform/git"
	gmocks "github.com/GreenOnGrey/hammurapi-core/internal/platform/git/mocks"
	"github.com/GreenOnGrey/hammurapi-core/internal/platform/postgres"
	"github.com/GreenOnGrey/hammurapi-core/internal/specdata"
)

// FTR.HMR.DEV-0004 qa PRV-02: a dismissed review asks the provider for the
// current review decision and clears the stale changes_requested state.
func TestWebhookReviewDismissed(t *testing.T) {
	ctx := context.Background()
	url, drop, err := freshDB(ctx, "prreview")
	must(t, err)
	defer drop()
	db, err := postgres.Connect(ctx, url)
	must(t, err)
	defer db.Close()
	must(t, postgres.Migrate(ctx, url))

	var user, system, feature, service uuid.UUID
	must(t, db.QueryRow(ctx, `INSERT INTO users (provider_uid, username, display_name, agent_name, agent_tone)
		VALUES ('pr1', 'ira', 'Ira', 'Hammurapi', 'business') RETURNING id`).Scan(&user))
	must(t, db.QueryRow(ctx, `WITH d AS (INSERT INTO domains (key, name) VALUES ('FMS', 'Fleet') RETURNING id)
		INSERT INTO systems (domain_id, key, name) SELECT id, 'CAR', 'Cars' FROM d RETURNING id`).Scan(&system))
	must(t, db.QueryRow(ctx, `INSERT INTO features (unique_id, system_id, number, title, branch_name, pr_number, pr_url, phase, created_by)
		VALUES ('FTR.FMS.CAR-0005', $1, 5, 'F', 'b', 1, 'http://pr', 'codegen', $2) RETURNING id`, system, user).Scan(&feature))
	must(t, db.QueryRow(ctx, `INSERT INTO services (key, name, repo, source) VALUES ('web', 'web', 'o/web', 'manual') RETURNING id`).Scan(&service))
	cd := cycledata.New(db)
	pr := &cycledata.PR{Repo: "o/web", Number: 15, URL: "u", Title: "#15 web", Branch: "hammurapi/FTR.FMS.CAR-0005/web",
		Kind: "service", FeatureID: feature, ServiceID: &service, ByAgent: true, State: "open", Review: "changes_requested", HeadSHA: "h"}
	must(t, cd.UpsertPR(ctx, pr))
	must(t, cd.SetPRReview(ctx, pr.ID, "changes_requested"))

	ctrl := gomock.NewController(t)
	gp, web := gmocks.NewMockProvider(ctrl), gmocks.NewMockProvider(ctrl)
	gp.EXPECT().ForRepo("o/web").Return(web)
	web.EXPECT().BotToken(gomock.Any()).Return("tok", nil)
	web.EXPECT().GetPR(gomock.Any(), "tok", 15).Return(&git.PRInfo{Number: 15, State: "open", Review: git.ReviewNone}, nil)
	proc := webhooks.NewProcessor(specdata.NewPG(db), gp, nil, nil, nil, "")
	err = proc.Dispatch(ctx, &git.HookEvent{Kind: "review", Review: &git.ReviewEvent{
		EventID: "github:dismissed-1", Repo: "o/web", Number: 15, State: "dismissed", Author: "anna",
	}})
	must(t, err)
	got, err := cd.PRByRepoNumber(ctx, "o/web", 15)
	must(t, err)
	if got.Review != "required" {
		t.Fatalf("review after dismissal: %q, want required", got.Review)
	}
}
