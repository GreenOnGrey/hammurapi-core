package cycledata

import (
	"testing"
)

// FTR.HMR.DEV-0004 qa PRV-02: the provider review decision updates the local review state,
// keeps the local rules and clears a dismissed review.
func TestReconcileReview(t *testing.T) {
	cases := []struct {
		name     string
		pr       PR
		decision string
		want     string
		changed  bool
	}{
		{"changes requested over required", PR{Review: ReviewRequired, ByAgent: true}, ReviewChangesRequested, ReviewChangesRequested, true},
		{"changes requested over not required", PR{Review: ReviewNotRequired, ByAgent: true}, ReviewChangesRequested, ReviewChangesRequested, true},
		{"approved over required", PR{Review: ReviewRequired, ByAgent: true}, ReviewApproved, ReviewApproved, true},
		{"approved keeps not required", PR{Review: ReviewNotRequired, ByAgent: true}, ReviewApproved, ReviewNotRequired, false},
		{"required keeps not required", PR{Review: ReviewNotRequired, ByAgent: true}, ReviewRequired, ReviewNotRequired, false},
		{"dismissed agent PR returns to required", PR{Review: ReviewChangesRequested, ByAgent: true}, ReviewNone, ReviewRequired, true},
		{"dismissed human PR returns to none", PR{Review: ReviewChangesRequested, ByAgent: false}, ReviewNone, ReviewNone, true},
		{"dismissed keeps not required", PR{Review: ReviewNotRequired, ByAgent: true}, ReviewNone, ReviewNotRequired, false},
		{"unknown provider decision changes nothing", PR{Review: ReviewRequired, ByAgent: true}, "", ReviewRequired, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, changed := ReconcileReview(c.pr, c.decision)
			if got != c.want || changed != c.changed {
				t.Fatalf("got %q changed %v, want %q changed %v", got, changed, c.want, c.changed)
			}
		})
	}
}
