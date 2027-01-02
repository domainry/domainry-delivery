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
		qualityReviewComplete(run, revision) && !review.confirmedFor(run)
}

func (review *AcceptanceReview) matchesBuild(build *ExecutableProductRevision) bool {
	return review != nil && build != nil && build.BuildID != "" &&
		review.CandidateBuildID == build.BuildID && review.CandidateGitRevision == build.CodeRevision
}

// ScreenshotBuildID is fixed by the open review, never by an upload request.
func (run *DeliveryRun) ScreenshotBuildID() (string, bool) {
	review := run.AcceptanceReview
	if run.Stage != StageAcceptance || !review.matchesBuild(run.ExecutableRevision) || review.Status != AcceptanceReviewOpen {
		return "", false
	}
	return review.CandidateBuildID, true
}

// A local preview names one registration. The source revision, review ID
// and listening address can all recur after a repair. Other providers own
// their opaque environment references.
func (run *DeliveryRun) matchesAcceptanceEnvironment(ref string) bool {
	scheme, _, qualified := strings.Cut(ref, ":")
	if qualified && strings.EqualFold(scheme, "local-acceptance") {
		build := run.ExecutableRevision
		return run.ID != "" && build != nil && build.BuildID != "" &&
			ref == "local-acceptance://"+run.ID+"/"+build.BuildID
	}
	return ref != ""
}

// A provider may reuse a URL or reference across builds. Only the latest
// preview since the candidate changed can supply evidence for this review.
func (review *AcceptanceReview) environmentReady(run *DeliveryRun) bool {
	if !review.matchesBuild(run.ExecutableRevision) || review.EnvironmentRevision != review.CandidateGitRevision {
		return false
	}
	if run.Mode == DeliveryModeExistingSourceVerification {
		return review.EnvironmentRef != "" && review.EnvironmentRef == run.SourceRef && review.RuntimeURL == ""
	}
	if review.RuntimeURL == "" || !run.matchesAcceptanceEnvironment(review.EnvironmentRef) {
		return false
	}
	for i := len(review.Events) - 1; i >= 0; i-- {
		event := review.Events[i]
		switch event.Kind {
		case "environment_ready":
			return event.ID != "" && event.BuildID == review.CandidateBuildID &&
				event.GitRevision == review.CandidateGitRevision && event.Note == review.EnvironmentRef
		case "acceptance_opened", "acceptance_reopened", "fix_ready_for_retest":
			return false
		}
	}
	return false
}

// A repair's origin identifies the work to repeat. Only the acceptor's
// decision on the current candidate can release that candidate.
func (review *AcceptanceReview) confirmedFor(run *DeliveryRun) bool {
	build := run.ExecutableRevision
	if !review.environmentReady(run) || review.Status != AcceptanceReviewAccepted || !review.allBugsResolved() ||
		review.AcceptedAt == nil || review.AcceptedBy == "" || len(review.Events) == 0 {
		return false
	}
	last := review.Events[len(review.Events)-1]
	return last.Kind == "acceptance_confirmed" && last.ID != "" && last.BuildID == build.BuildID &&
		last.GitRevision == build.CodeRevision && last.ActorID == review.AcceptedBy &&
		last.OccurredAt.Equal(*review.AcceptedAt) && strings.TrimSpace(last.Note) != ""
}

// Preserve the review, issues and decision history. Both a deployment repair
// and a bug fix invalidate the preview and the prior human retests.
func (review *AcceptanceReview) changeCandidate(build *ExecutableProductRevision, now time.Time) {
	review.Status = AcceptanceReviewOpen
	review.CandidateGitRevision = build.CodeRevision
	review.CandidateBuildID = build.BuildID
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
			bug.ReadyForRetestRevision = build.CodeRevision
			bug.UpdatedAt = now
		}
	}
}
