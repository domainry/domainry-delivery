package deliveryrun

import (
	"strings"
	"time"
)

func acceptanceReviewRequiresRenewal(run *DeliveryRun) bool {
	review := run.AcceptanceReview
	if review == nil || review.Status != AcceptanceReviewAccepted || activeDeliveryUnit(run) != nil {
		return false
	}
	revision, ready := verifiedJourneyRevision(run)
	return ready && run.ExecutableRevision != nil && run.ExecutableRevision.CodeRevision == revision &&
		qualityReviewComplete(run, revision) && !review.confirmedFor(revision)
}

// A repair's origin identifies the work to repeat. Only the acceptor's
// decision on the current candidate can release that candidate.
func (review *AcceptanceReview) confirmedFor(revision string) bool {
	if review == nil || review.Status != AcceptanceReviewAccepted || review.CandidateGitRevision != revision ||
		review.EnvironmentRevision != revision || review.EnvironmentRef == "" || !review.allBugsResolved() ||
		review.AcceptedAt == nil || review.AcceptedBy == "" || len(review.Events) == 0 {
		return false
	}
	last := review.Events[len(review.Events)-1]
	return last.Kind == "acceptance_confirmed" && last.GitRevision == revision && last.ActorID == review.AcceptedBy &&
		last.OccurredAt.Equal(*review.AcceptedAt) && strings.TrimSpace(last.Note) != ""
}

// Preserve the review, issues and decision history. Both a deployment repair
// and a bug fix invalidate the preview and the prior human retests.
func (review *AcceptanceReview) changeCandidate(revision string, now time.Time) {
	review.Status = AcceptanceReviewOpen
	review.CandidateGitRevision = revision
	review.EnvironmentRevision = ""
	review.EnvironmentRef = ""
	review.RuntimeURL = ""
	review.AcceptedBy = ""
	review.AcceptedAt = nil
	for i := range review.Bugs {
		bug := &review.Bugs[i]
		switch bug.Status {
		case AcceptanceBugFixing, AcceptanceBugResolved, AcceptanceBugReadyForRetest:
			bug.Status = AcceptanceBugReadyForRetest
			bug.ReadyForRetestRevision = revision
			bug.UpdatedAt = now
		}
	}
}
