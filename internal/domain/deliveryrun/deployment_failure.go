package deliveryrun

import (
	"fmt"
	"strings"
	"time"
)

const (
	deploymentFailureSource   = "source"
	deploymentFailurePlatform = "platform"
)

func validateDeploymentFailureRouting(run *DeliveryRun, outcome DeploymentOutcome, failureKind, failureOwner, deliveryUnitID string, diagnostics []GateDiagnostic) error {
	if outcome != DeploymentFailure {
		if failureKind != "" || failureOwner != "" || deliveryUnitID != "" || len(diagnostics) != 0 {
			return Invalid("deployment_failure_routing_unexpected")
		}
		return nil
	}
	if failureKind == deploymentFailurePlatform {
		if failureOwner != "" || deliveryUnitID != "" || len(diagnostics) != 0 {
			return Invalid("deployment_failure_routing_invalid")
		}
		return nil
	}
	if failureKind != deploymentFailureSource || !validDeliveryGapOwner(failureOwner) || deliveryUnitByID(run, deliveryUnitID) == nil || len(diagnostics) == 0 || len(diagnostics) > 100 {
		return Invalid("deployment_failure_routing_invalid")
	}
	for index := range diagnostics {
		diagnostic := &diagnostics[index]
		diagnostic.Code = strings.TrimSpace(diagnostic.Code)
		diagnostic.Severity = strings.TrimSpace(diagnostic.Severity)
		diagnostic.Path = strings.TrimSpace(diagnostic.Path)
		diagnostic.Message = strings.TrimSpace(diagnostic.Message)
		diagnostic.Owner = strings.TrimSpace(diagnostic.Owner)
		diagnostic.Category = strings.TrimSpace(diagnostic.Category)
		diagnostic.Remediation = strings.TrimSpace(diagnostic.Remediation)
		// The public repair identity uses NUL separators between these fields.
		if strings.ContainsRune(diagnostic.Code, 0) || strings.ContainsRune(diagnostic.Category, 0) || strings.ContainsRune(diagnostic.Path, 0) {
			return Invalid("deployment_failure_diagnostics_invalid")
		}
		if diagnostic.Code == "" || len(diagnostic.Code) > 128 || diagnostic.Severity != "error" || diagnostic.Path == "" || len(diagnostic.Path) > 1024 || diagnostic.Message == "" || len(diagnostic.Message) > 2000 || diagnostic.Owner == "" || len(diagnostic.Owner) > 128 || diagnostic.Category == "" || len(diagnostic.Category) > 128 || len(diagnostic.Remediation) > 2000 {
			return Invalid("deployment_failure_diagnostics_invalid")
		}
	}
	return nil
}

// Only the last failed source deployment can own the current implementation.
// Once a new executable is recorded, subsequent QA or acceptance work has its
// own origin and must not reopen a historical deployment.
func (run *DeliveryRun) pendingDeploymentRepair(unitID string) *DeploymentAttempt {
	if len(run.Releases) == 0 || run.ExecutableRevision == nil {
		return nil
	}
	release := &run.Releases[len(run.Releases)-1]
	if release.Status != ReleaseFailed || release.CodeRevision != run.ExecutableRevision.CodeRevision || len(release.DeploymentAttempts) == 0 {
		return nil
	}
	attempt := &release.DeploymentAttempts[len(release.DeploymentAttempts)-1]
	if attempt.Outcome != DeploymentFailure || attempt.FailureKind != deploymentFailureSource || attempt.DeliveryUnitID != unitID {
		return nil
	}
	return attempt
}

func (attempt *DeploymentAttempt) repairTargets() []developmentRepairTarget {
	targets := repairTargetsFromDiagnostics(attempt.Diagnostics, attempt.FailureOwner)
	for index := range targets {
		targets[index].SourceKind = "cloud_deployment"
		targets[index].Title = "Repair cloud deployment: " + strings.TrimPrefix(targets[index].Title, "Repair ")
	}
	return targets
}

func routeDeploymentFailure(run *DeliveryRun, actor Actor, release *Release, attempt *DeploymentAttempt, now time.Time) error {
	revision, ready := verifiedJourneyRevision(run)
	if !ready || release.CodeRevision != revision || !acceptanceReviewCurrent(run) {
		return Invalid("deployment_failure_acceptance_invalid")
	}
	diagnostic := attempt.Diagnostics[0]
	if err := routeVerificationFailure(run, attempt.DeliveryUnitID, attempt.FailureOwner, attempt.repairTargets()); err != nil {
		return err
	}
	run.ReleaseChecks = []ReleaseCheck{}
	appendActivity(run, actor, "release_repair_routed", fmt.Sprintf("%s routed to %s repair", release.ID, attempt.FailureOwner), diagnostic.Message, now)
	return nil
}
