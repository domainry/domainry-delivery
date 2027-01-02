package deliveryrun

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	commanddomain "github.com/domainry/domainry-delivery/internal/domain/command"
)

const (
	commandAcceptanceEnvironmentReady = commanddomain.AcceptanceEnvironmentReady
	commandAcceptanceBugReport        = commanddomain.AcceptanceBugReport
	commandAcceptanceBugTriage        = commanddomain.AcceptanceBugTriage
	commandAcceptanceBugFixReady      = commanddomain.AcceptanceBugFixReady
	commandAcceptanceBugResolve       = commanddomain.AcceptanceBugResolve
	commandAcceptanceBugReopen        = commanddomain.AcceptanceBugReopen
	commandAcceptanceConfirm          = commanddomain.AcceptanceConfirm
	maxAcceptanceBugs                 = 100
	maxAcceptanceTitleRunes           = 120
	maxAcceptanceTextRunes            = 4_000
)

func ensureAcceptanceReview(run *DeliveryRun, actor Actor, now time.Time) {
	if activeDeliveryUnit(run) != nil || run.ExecutableRevision == nil {
		return
	}
	revision, ready := verifiedJourneyRevision(run)
	if !ready || run.ExecutableRevision.CodeRevision != revision || !qualityReviewComplete(run, revision) {
		return
	}
	if run.AcceptanceReview != nil {
		review := run.AcceptanceReview
		if !acceptanceReviewRequiresRenewal(run) {
			return
		}
		review.changeCandidate(run.ExecutableRevision, now)
		if run.Mode == DeliveryModeExistingSourceVerification {
			review.EnvironmentRevision = revision
			review.EnvironmentRef = run.SourceRef
		}
		run.recordAcceptance(actor, AcceptanceEvent{
			Kind: "acceptance_reopened", Note: "Verified product changes require renewed business acceptance.",
		}, "acceptance_reopened", "User acceptance reopened", revision, now)
		return
	}
	review := &AcceptanceReview{
		ID: newID("acceptance"), Status: AcceptanceReviewOpen, CandidateGitRevision: revision, CandidateBuildID: run.ExecutableRevision.BuildID,
		Bugs: []AcceptanceBug{}, Events: []AcceptanceEvent{}, OpenedAt: now,
	}
	if run.Mode == DeliveryModeExistingSourceVerification {
		review.EnvironmentRevision = revision
		review.EnvironmentRef = run.SourceRef
	}
	run.AcceptanceReview = review
	note := "Acceptance environment is awaiting startup."
	if run.Mode == DeliveryModeExistingSourceVerification {
		note = "The verified historical source evidence is ready for confirmation."
	}
	run.recordAcceptance(actor, AcceptanceEvent{Kind: "acceptance_opened", Note: note},
		"acceptance_opened", "User acceptance opened", revision, now)
}

func acceptanceActions(run *DeliveryRun) []AvailableAction {
	review := run.AcceptanceReview
	if run.Stage != StageAcceptance || review == nil {
		return []AvailableAction{}
	}
	if review.Status == AcceptanceReviewAccepted {
		if acceptanceReviewRequiresRenewal(run) {
			return []AvailableAction{catalogAction(commandAcceptanceEnvironmentReady, review.ID)}
		}
		return []AvailableAction{}
	}
	if review.Status != AcceptanceReviewOpen {
		return []AvailableAction{}
	}
	if activeDeliveryUnit(run) != nil {
		return []AvailableAction{}
	}
	revision, verified := verifiedJourneyRevision(run)
	if !verified || run.ExecutableRevision == nil || run.ExecutableRevision.CodeRevision != revision {
		return []AvailableAction{}
	}
	if !qualityReviewComplete(run, revision) {
		return qualityActions(run)
	}
	if run.Mode == DeliveryModeExistingSourceVerification {
		if review.environmentReady(run) && review.allBugsResolved() {
			return []AvailableAction{catalogAction(commandAcceptanceConfirm, review.ID)}
		}
		return []AvailableAction{}
	}
	actions := make([]AvailableAction, 0, len(review.Bugs)+3)
	if !review.matchesBuild(run.ExecutableRevision) {
		for _, bug := range review.Bugs {
			if bug.Status == AcceptanceBugFixing {
				actions = append(actions, catalogAction(commandAcceptanceBugFixReady, bug.ID))
			}
		}
		return actions
	}
	if !review.environmentReady(run) {
		return []AvailableAction{catalogAction(commandAcceptanceEnvironmentReady, review.ID)}
	}
	actions = append(actions, catalogAction(commandAcceptanceBugReport, review.ID))
	for _, bug := range review.Bugs {
		switch bug.Status {
		case AcceptanceBugReported:
			actions = append(actions, catalogAction(commandAcceptanceBugTriage, bug.ID))
		case AcceptanceBugReadyForRetest:
			actions = append(actions, catalogAction(commandAcceptanceBugResolve, bug.ID), catalogAction(commandAcceptanceBugReopen, bug.ID))
		case AcceptanceBugResolved:
			actions = append(actions, catalogAction(commandAcceptanceBugReopen, bug.ID))
		case AcceptanceBugFixing:
		}
	}
	if review.allBugsResolved() {
		actions = append(actions, catalogAction(commandAcceptanceConfirm, review.ID))
	}
	return actions
}

func recordAcceptanceEnvironment(run *DeliveryRun, command Command, now time.Time) error {
	if run.Mode == DeliveryModeExistingSourceVerification {
		return Invalid("historical_source_acceptance_runtime_forbidden")
	}
	if run.Stage != StageAcceptance || activeDeliveryUnit(run) != nil || run.ExecutableRevision == nil {
		return Invalid("acceptance_stage_invalid")
	}
	var payload struct {
		GitRevision    string `json:"git_revision"`
		EnvironmentRef string `json:"environment_ref"`
		RuntimeURL     string `json:"runtime_url"`
	}
	if err := decode(command.Payload, &payload); err != nil {
		return err
	}
	payload.GitRevision = strings.TrimSpace(payload.GitRevision)
	payload.EnvironmentRef = strings.TrimSpace(payload.EnvironmentRef)
	payload.RuntimeURL = strings.TrimSpace(payload.RuntimeURL)
	parsed, parseErr := url.Parse(payload.RuntimeURL)
	if payload.GitRevision != run.ExecutableRevision.CodeRevision || !run.matchesAcceptanceEnvironment(payload.EnvironmentRef) ||
		parseErr != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return Invalid("acceptance_environment_invalid")
	}
	revision, ready := verifiedJourneyRevision(run)
	if !ready || revision != payload.GitRevision || !allQualityPass(run, revision) {
		return Invalid("acceptance_environment_revision_stale")
	}
	// A renewal retires the previous decision. Validate the new preview
	// before changing the decision, its retests or the event history.
	ensureAcceptanceReview(run, command.Actor, now)
	review, err := openAcceptanceReview(run)
	if err != nil {
		return err
	}
	if !review.matchesBuild(run.ExecutableRevision) {
		return Invalid("acceptance_environment_revision_stale")
	}
	review.EnvironmentRevision = revision
	review.EnvironmentRef = payload.EnvironmentRef
	review.RuntimeURL = parsed.String()
	run.recordAcceptance(command.Actor, AcceptanceEvent{Kind: "environment_ready", Note: payload.EnvironmentRef},
		"acceptance_environment_ready", "Acceptance environment ready", payload.EnvironmentRef, now)
	return nil
}

func confirmAcceptance(run *DeliveryRun, command Command, now time.Time) error {
	review, err := readyAcceptanceReview(run)
	if err != nil {
		return err
	}
	var payload struct {
		GitRevision string            `json:"git_revision"`
		Note        string            `json:"note"`
		Effort      *AcceptanceEffort `json:"effort,omitempty"`
	}
	if err := decode(command.Payload, &payload); err != nil {
		return err
	}
	payload.GitRevision = strings.TrimSpace(payload.GitRevision)
	payload.Note = strings.TrimSpace(payload.Note)
	if payload.GitRevision != review.CandidateGitRevision || payload.Note == "" || !review.allBugsResolved() {
		return Invalid("acceptance_not_confirmable")
	}
	if payload.Effort != nil && *payload.Effort == (AcceptanceEffort{}) {
		return Invalid("acceptance_effort_empty")
	}
	review.Status = AcceptanceReviewAccepted
	review.AcceptedBy = command.Actor.ID
	review.AcceptedAt = &now
	run.recordAcceptance(command.Actor, AcceptanceEvent{Kind: "acceptance_confirmed", Note: payload.Note, Effort: payload.Effort},
		"acceptance_confirmed", "User acceptance confirmed", payload.Note, now)
	return nil
}

func openAcceptanceReview(run *DeliveryRun) (*AcceptanceReview, error) {
	if run.Stage != StageAcceptance || activeDeliveryUnit(run) != nil || run.AcceptanceReview == nil || run.AcceptanceReview.Status != AcceptanceReviewOpen {
		return nil, Invalid("acceptance_stage_invalid")
	}
	return run.AcceptanceReview, nil
}

func readyAcceptanceReview(run *DeliveryRun) (*AcceptanceReview, error) {
	review, err := openAcceptanceReview(run)
	if err != nil {
		return nil, err
	}
	// After repair QA finishes and before fix.ready, the previous environment
	// still matches the previous review. It no longer represents the executable.
	revision, verified := verifiedJourneyRevision(run)
	if !verified || run.ExecutableRevision == nil || run.ExecutableRevision.CodeRevision != revision ||
		!review.matchesBuild(run.ExecutableRevision) || !qualityReviewComplete(run, revision) {
		return nil, Invalid("acceptance_revision_stale")
	}
	if !review.environmentReady(run) {
		if run.Mode == DeliveryModeExistingSourceVerification {
			return nil, Invalid("historical_source_acceptance_evidence_not_ready")
		}
		return nil, Invalid("acceptance_environment_not_ready")
	}
	return review, nil
}

func (review *AcceptanceReview) allBugsResolved() bool {
	for _, bug := range review.Bugs {
		if bug.Status != AcceptanceBugResolved || bug.ReadyForRetestRevision != review.CandidateGitRevision {
			return false
		}
	}
	return true
}

func acceptanceReleaseGate(run *DeliveryRun) ReleaseGate {
	review := run.AcceptanceReview
	resolved := 0
	total := 0
	accepted := false
	detail := "not opened"
	if review != nil {
		total = len(review.Bugs)
		for _, bug := range review.Bugs {
			if bug.Status == AcceptanceBugResolved && bug.ReadyForRetestRevision == review.CandidateGitRevision {
				resolved++
			}
		}
		accepted = acceptanceReviewCurrent(run)
		detail = fmt.Sprintf("%d / %d bugs resolved · %s", resolved, total, review.CandidateGitRevision)
	}
	return ReleaseGate{Code: "business_acceptance_passed", Label: "Business acceptance passed", Detail: detail, OK: accepted}
}

func acceptanceReviewCurrent(run *DeliveryRun) bool {
	revision, ready := verifiedJourneyRevision(run)
	return ready && run.ExecutableRevision != nil && run.ExecutableRevision.CodeRevision == revision &&
		run.AcceptanceReview.confirmedFor(run) && qualityReviewComplete(run, revision)
}

// The review and activity log describe the same occurrence. Freeze the
// candidate here because a later repair can reuse both review and revision.
func (run *DeliveryRun) recordAcceptance(actor Actor, event AcceptanceEvent, activityKind, title, detail string, now time.Time) {
	review := run.AcceptanceReview
	event.ID = appendActivity(run, actor, activityKind, title, detail, now)
	event.BuildID = review.CandidateBuildID
	event.GitRevision = review.CandidateGitRevision
	event.ActorID = actor.ID
	event.OccurredAt = now
	event.EvidenceRefs = clone(event.EvidenceRefs)
	review.Events = append(review.Events, event)
}
