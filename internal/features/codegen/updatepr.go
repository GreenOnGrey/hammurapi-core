package codegen

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/GreenOnGrey/hammurapi-core/internal/apperr"
	"github.com/GreenOnGrey/hammurapi-core/internal/cycledata"
	"github.com/GreenOnGrey/hammurapi-core/internal/domain"
	"github.com/GreenOnGrey/hammurapi-core/internal/features/features"
	"github.com/GreenOnGrey/hammurapi-core/internal/features/workflows"
	"github.com/GreenOnGrey/hammurapi-core/internal/platform/events"
	"github.com/GreenOnGrey/hammurapi-core/internal/platform/httpx"
	"github.com/GreenOnGrey/hammurapi-core/internal/specdata"
)

// UpdatePR updates the branch of an open PR with the default branch
// (FTR.HMR.CMN-0007 R10, R27): without conflicts Hammurapi does it through
// the provider API; with conflicts the update_pr scenario runs the agent.
func (s *Service) UpdatePR(ctx context.Context, p *domain.Principal, key, service string) (string, error) {
	f, err := features.Load(ctx, s.store, key)
	if err != nil {
		return "", err
	}
	if err := features.RequireExpert(p, f.DomainKey); err != nil {
		return "", err
	}
	if f.Phase != domain.PhaseCodegen && f.Phase != domain.PhaseValidation {
		return "", apperr.Conflict("update_pr_unavailable", "the PR is updated on code generation and validation")
	}
	cd := cycledata.New(s.store.Q())
	svcs, err := cd.FeatureServices(ctx, f.ID)
	if err != nil {
		return "", err
	}
	var svc *cycledata.Service
	for i := range svcs {
		if svcs[i].Key == service {
			svc = &svcs[i]
		}
	}
	if svc == nil {
		return "", apperr.NotFound("service_not_found", "the service is not a service of the feature")
	}
	pr, err := cd.ServicePR(ctx, f.ID, svc.ID)
	if errors.Is(err, cycledata.ErrNotFound) {
		return "", apperr.Conflict("update_pr_unavailable", "the service has no open PR")
	}
	if err != nil {
		return "", err
	}
	if pr.State != "open" {
		return "", apperr.Conflict("update_pr_unavailable", "the PR of the service is not open")
	}
	var id string
	err = s.store.InTx(ctx, func(tx specdata.Store) error {
		if _, err := tx.Q().Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('hammurapi.update-pr:' || $1::text || ':' || $2::text))`, f.ID, svc.ID); err != nil {
			return err
		}
		var active int
		if err := tx.Q().QueryRow(ctx, `SELECT count(*) FROM agent_tasks WHERE service_id = $1 AND status IN ('queued','running')`, svc.ID).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return apperr.Conflict("task_running", "a task of the service is running")
		}
		var parent *uuid.UUID
		if run, err := workflows.LatestRun(ctx, tx.Q(), Kind, f.ID); err != nil {
			return err
		} else if run != nil && (run.State == "tasks_running" || run.State == "blocked") {
			parent = &run.ID
		}
		taskID, err := StartTask(ctx, tx.Q(), TaskSpec{Type: TaskUpdatePR, FeatureID: &f.ID, ServiceID: svc.ID, Initiator: &p.UserID,
			Input: TaskInput{PRNumber: pr.Number, Reason: "manual"}, Parent: parent})
		if err != nil {
			return err
		}
		id = taskID.String()
		return nil
	})
	if err != nil {
		return "", err
	}
	if s.events != nil {
		s.events.Publish(ctx, events.Event{Type: events.FeatureUpdated, Data: map[string]any{"uniqueId": f.UniqueID, "phase": f.Phase}})
	}
	return id, nil
}

func (s *Service) updatePRRoute(r chi.Router) {
	r.Post("/features/{key}/codegen/services/{service}/update-pr", httpx.Handler(func(w http.ResponseWriter, r *http.Request) error {
		p, err := httpx.MustPrincipal(r)
		if err != nil {
			return err
		}
		id, err := s.UpdatePR(r.Context(), p, chi.URLParam(r, "key"), chi.URLParam(r, "service"))
		if err != nil {
			return err
		}
		httpx.JSON(w, http.StatusAccepted, map[string]string{"taskId": id})
		return nil
	}))
}
