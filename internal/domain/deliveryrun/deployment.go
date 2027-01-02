package deliveryrun

import (
	"net/url"
	"strings"
	"time"
)

func (release *Release) canRetryDeployment() bool {
	if len(release.DeploymentAttempts) == 0 {
		return false
	}
	last := release.DeploymentAttempts[len(release.DeploymentAttempts)-1]
	if last.EnvironmentRef != release.EnvironmentRef || last.ResolvedAt == nil {
		return false
	}
	switch release.Status {
	case ReleaseSmokePassed:
		return last.Outcome == DeploymentSmokePassed && last.LaunchURL == "" && last.ReceiptRef != ""
	case ReleaseFailed:
		return last.Outcome == DeploymentFailure && last.FailureKind == deploymentFailurePlatform
	default:
		return false
	}
}

func recordDeployment(run *DeliveryRun, command Command, now time.Time) error {
	var payload struct {
		ReleaseID      string            `json:"release_id"`
		Outcome        DeploymentOutcome `json:"outcome"`
		EnvironmentRef string            `json:"environment_ref"`
		LaunchURL      string            `json:"launch_url"`
		ReceiptRef     string            `json:"receipt_ref"`
		FailureKind    string            `json:"failure_kind"`
		FailureOwner   string            `json:"failure_owner"`
		DeliveryUnitID string            `json:"delivery_unit_id"`
		Diagnostics    []GateDiagnostic  `json:"diagnostics"`
	}
	if err := decode(command.Payload, &payload); err != nil {
		return err
	}
	release, err := run.releaseForCommand(strings.TrimSpace(payload.ReleaseID))
	if err != nil {
		return err
	}
	switch release.Status {
	case ReleaseApproved, ReleaseCancelled, ReleaseLive, ReleaseUnpublished:
	case ReleaseFailed, ReleaseSmokePassed:
		if !release.canRetryDeployment() {
			return Invalid("release_not_deployable")
		}
	default:
		return Invalid("release_not_deployable")
	}
	payload.EnvironmentRef = strings.TrimSpace(payload.EnvironmentRef)
	payload.ReceiptRef = strings.TrimSpace(payload.ReceiptRef)
	if !validOutcome(payload.Outcome) || payload.EnvironmentRef == "" || payload.EnvironmentRef != release.EnvironmentRef || payload.ReceiptRef == "" {
		return Invalid("deployment_receipt_missing")
	}
	if payload.Outcome == DeploymentSmokePassed && (release.Status == ReleaseLive || strings.TrimSpace(payload.LaunchURL) != "") {
		return Invalid("deployment_smoke_not_live")
	}
	// Removal refers to the exact existing deployment, checked below.
	if payload.Outcome != DeploymentUnpublished {
		if err := run.requireUnusedDeploymentReceipt(payload.Outcome, payload.ReceiptRef); err != nil {
			return err
		}
	}
	payload.FailureKind = strings.TrimSpace(payload.FailureKind)
	payload.FailureOwner = strings.TrimSpace(payload.FailureOwner)
	payload.DeliveryUnitID = strings.TrimSpace(payload.DeliveryUnitID)
	if err := validateDeploymentFailureRouting(run, payload.Outcome, payload.FailureKind, payload.FailureOwner, payload.DeliveryUnitID, payload.Diagnostics); err != nil {
		return err
	}
	// A trusted platform failure must close a stale approved attempt so the
	// candidate can be repaired. Success and source-changing repair routing
	// still require the full exact-revision gates.
	if payload.Outcome == DeploymentUnpublished {
		if release.Status != ReleaseLive && release.Status != ReleaseUnpublished || len(release.DeploymentAttempts) == 0 {
			return Invalid("deployment_unpublish_not_live")
		}
		previous := release.DeploymentAttempts[len(release.DeploymentAttempts)-1]
		if (previous.Outcome != DeploymentSuccess && previous.Outcome != DeploymentUnpublished) || previous.ReceiptRef != payload.ReceiptRef || previous.EnvironmentRef != payload.EnvironmentRef || strings.TrimSpace(payload.LaunchURL) != "" {
			return Invalid("deployment_unpublish_receipt_mismatch")
		}
	} else if payload.Outcome != DeploymentFailure || payload.FailureKind != deploymentFailurePlatform {
		if err := ensureReleaseStillValid(run, release); err != nil {
			return err
		}
	}
	launchURL, err := normalizeLaunchURL(payload.LaunchURL, payload.Outcome == DeploymentSuccess)
	if err != nil {
		return err
	}
	release.DeploymentAttempts = append(release.DeploymentAttempts, DeploymentAttempt{
		ID: newID("deploy"), Outcome: payload.Outcome, EnvironmentRef: payload.EnvironmentRef,
		LaunchURL: launchURL, ReceiptRef: payload.ReceiptRef, FailureKind: payload.FailureKind,
		FailureOwner: payload.FailureOwner, DeliveryUnitID: payload.DeliveryUnitID, Diagnostics: clone(payload.Diagnostics), StartedAt: now,
	})
	attempt := &release.DeploymentAttempts[len(release.DeploymentAttempts)-1]
	if payload.Outcome != DeploymentUnknown {
		attempt.ResolvedAt = &now
	}
	switch payload.Outcome {
	case DeploymentSuccess:
		release.Status = ReleaseLive
	case DeploymentFailure:
		release.Status = ReleaseFailed
		if payload.FailureKind == deploymentFailureSource {
			if err := routeDeploymentFailure(run, command.Actor, release, attempt, now); err != nil {
				return err
			}
		}
	case DeploymentCancelled:
		release.Status = ReleaseCancelled
	case DeploymentSmokePassed:
		release.Status = ReleaseSmokePassed
	case DeploymentUnpublished:
		release.Status = ReleaseUnpublished
	case DeploymentUnknown:
		release.Status = ReleaseNeedsReconciliation
	}
	appendActivity(run, command.Actor, "release_deployed", release.ID+" deployment outcome: "+string(payload.Outcome), "The deployment receipt is bound to the original attempt.", now)
	return nil
}

func reconcileDeployment(run *DeliveryRun, command Command, now time.Time) error {
	var payload struct {
		ReleaseID  string            `json:"release_id"`
		Outcome    DeploymentOutcome `json:"outcome"`
		LaunchURL  string            `json:"launch_url"`
		ReceiptRef string            `json:"receipt_ref"`
	}
	if err := decode(command.Payload, &payload); err != nil {
		return err
	}
	if payload.Outcome != DeploymentSuccess && payload.Outcome != DeploymentFailure {
		return Invalid("reconciliation_unresolved")
	}
	release, err := run.releaseForCommand(strings.TrimSpace(payload.ReleaseID))
	if err != nil {
		return err
	}
	if release.Status != ReleaseNeedsReconciliation || len(release.DeploymentAttempts) == 0 {
		return Invalid("release_not_reconcilable")
	}
	attempt := &release.DeploymentAttempts[len(release.DeploymentAttempts)-1]
	if attempt.Outcome != DeploymentUnknown || attempt.ResolvedAt != nil || attempt.ReceiptRef == "" || attempt.EnvironmentRef != release.EnvironmentRef {
		return Invalid("release_not_reconcilable")
	}
	review := strings.TrimSpace(payload.ReceiptRef)
	if review == "" {
		return Invalid("deployment_reconciliation_receipt_required")
	}
	if err := run.requireUnusedDeploymentReceipt(payload.Outcome, review); err != nil {
		return err
	}
	if payload.Outcome == DeploymentSuccess {
		if err := ensureReleaseStillValid(run, release); err != nil {
			return err
		}
	}
	launchURL := strings.TrimSpace(payload.LaunchURL)
	if payload.Outcome == DeploymentFailure {
		launchURL = ""
	} else if attempt.LaunchURL != "" {
		if launchURL != "" && !sameDeploymentURL(attempt.LaunchURL, launchURL) {
			return Invalid("deployment_reconciliation_url_mismatch")
		}
		launchURL = attempt.LaunchURL
	}
	normalizedLaunchURL, err := normalizeLaunchURL(launchURL, payload.Outcome == DeploymentSuccess)
	if err != nil {
		return err
	}
	attempt.Outcome = payload.Outcome
	attempt.LaunchURL = normalizedLaunchURL
	attempt.ResolvedAt = &now
	attempt.ReviewRef = review
	if payload.Outcome == DeploymentSuccess {
		release.Status = ReleaseLive
	} else {
		release.Status = ReleaseFailed
	}
	appendActivity(run, command.Actor, "release_reconciled", release.ID+" original deployment attempt reconciled", string(payload.Outcome), now)
	return nil
}

func normalizeLaunchURL(value string, required bool) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		if required {
			return "", Invalid("deployment_launch_url_required")
		}
		return "", nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return "", Invalid("deployment_launch_url_invalid")
	}
	return parsed.String(), nil
}

// Deck serializes an empty HTTP path as "/". Keep the original receipt URL
// and require the reviewed path, query and fragment to match it.
func sameDeploymentURL(original, reviewed string) bool {
	a, err := url.Parse(original)
	if err != nil {
		return false
	}
	b, err := url.Parse(reviewed)
	if err != nil {
		return false
	}
	for _, u := range []*url.URL{a, b} {
		if u.Path == "" {
			u.Path = "/"
		}
		u.Host = strings.ToLower(u.Host)
	}
	return a.String() == b.String()
}

// The command store already handles retries with the same client ID.
// Each new deployment or inspection needs independent evidence for this run,
// even after cancellation, removal or reissuing the approved target.
func (run *DeliveryRun) requireUnusedDeploymentReceipt(outcome DeploymentOutcome, ref string) error {
	for _, release := range run.Releases {
		for _, attempt := range release.DeploymentAttempts {
			if attempt.ReceiptRef != ref && attempt.ReviewRef != ref {
				continue
			}
			if outcome == DeploymentSmokePassed || attempt.Outcome == DeploymentSmokePassed {
				return Invalid("deployment_smoke_receipt_reused")
			}
			return Invalid("deployment_receipt_reused")
		}
	}
	return nil
}

func validOutcome(outcome DeploymentOutcome) bool {
	return outcome == DeploymentSuccess || outcome == DeploymentFailure || outcome == DeploymentCancelled || outcome == DeploymentUnknown || outcome == DeploymentUnpublished || outcome == DeploymentSmokePassed
}
