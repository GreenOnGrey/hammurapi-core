package cycledata

// Review states of a PR (FTR.HMR.DEV-0004 R17).
const (
	ReviewNone             = "none"
	ReviewRequired         = "required"
	ReviewChangesRequested = "changes_requested"
	ReviewApproved         = "approved"
	ReviewNotRequired      = "not_required"
)

// ReconcileReview applies the provider's aggregate review decision to the
// local state. The local rules "required" and "not_required" survive an empty
// provider decision; a dismissed review clears changes_requested/approved.
func ReconcileReview(pr PR, decision string) (string, bool) {
	cur := pr.Review
	switch decision {
	case ReviewChangesRequested:
		if cur == ReviewChangesRequested {
			return cur, false
		}
		return ReviewChangesRequested, true
	case ReviewApproved:
		if cur == ReviewApproved || cur == ReviewNotRequired {
			return cur, false
		}
		return ReviewApproved, true
	case ReviewRequired:
		if cur == ReviewRequired || cur == ReviewNotRequired {
			return cur, false
		}
		return ReviewRequired, true
	case ReviewNone:
		next := ReviewNone
		if cur == ReviewNotRequired {
			next = cur
		} else if pr.ByAgent {
			next = ReviewRequired
		}
		if next == cur {
			return cur, false
		}
		return next, true
	}
	return cur, false
}
