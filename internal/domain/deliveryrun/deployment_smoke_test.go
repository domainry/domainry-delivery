package deliveryrun_test

import (
	"strings"
	"testing"

	delivery "github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
)

func approvedDeployment(t *testing.T) delivery.DeliveryRun {
	t.Helper()
	run := completedRun(t)
	passIndependentQuality(t, &run)
	passBusinessAcceptance(t, &run)
	mustApply(t, &run, agent("op-agent"), "release_checks.replace", map[string]any{
		"environment_ref": "production",
		"checks":          []map[string]any{{"id": "RC-01", "title": "Production configuration verified", "required": true}},
	})
	mustApply(t, &run, agent("op-agent"), "release_check.record", map[string]any{
		"check_id": "RC-01", "status": "passed", "note": "Configuration verified",
		"evidence_refs": []string{"workspace:" + run.DeliveryUnits[0].IntegratedGitRevision + "#evidence:evidence/release/RC-01.md"},
	})
	mustApply(t, &run, human("m-product"), "release.prepare", map[string]any{"version": "1.0.0", "environment_ref": "production"})
	mustApply(t, &run, human("m-release"), "release.approve", map[string]any{"release_id": run.Releases[0].ID})
	return run
}

func deploymentReceipt(run *delivery.DeliveryRun, outcome, ref string) map[string]any {
	return map[string]any{"release_id": run.Releases[0].ID, "environment_ref": "production", "outcome": outcome, "receipt_ref": ref}
}

func TestSmokePassedRequiresFreshDurableDeployment(t *testing.T) {
	run := approvedDeployment(t)
	actor := delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}
	id := run.Releases[0].ID
	const smoke = "verdent://deployments/d1/versions/v1"
	probe := deploymentReceipt(&run, "smoke_passed", smoke)
	probe["launch_url"] = "https://temporary.example"
	assertCode(t, apply(&run, actor, "release.deploy_result", probe), "deployment_smoke_not_live")
	delete(probe, "launch_url")
	mustApply(t, &run, actor, "release.deploy_result", probe)
	release := &run.Releases[0]
	actions := delivery.ProjectionFor(run)
	if run.Stage != delivery.StageRelease || release.Status != "smoke_passed" || len(release.DeploymentAttempts) != 1 ||
		release.DeploymentAttempts[0].ResolvedAt == nil || !hasProjectedAction(actions, "release.deploy_result", id) ||
		hasProjectedAction(actions, "release.reconcile", id) || delivery.SummaryFor(run).LatestActionableReleaseCreatedAt == nil {
		t.Fatalf("smoke check made the wrong transition: %+v", release)
	}
	assertCode(t, apply(&run, human("m-release"), "release.reconcile", map[string]any{
		"release_id": id, "outcome": "success", "receipt_ref": "review", "launch_url": "https://temporary.example",
	}), "release_not_reconcilable")
	for _, outcome := range []string{"success", "unknown", "smoke_passed"} {
		payload := deploymentReceipt(&run, outcome, smoke)
		if outcome == "success" {
			payload["launch_url"] = "https://durable.example"
		}
		assertCode(t, apply(&run, actor, "release.deploy_result", payload), "deployment_smoke_receipt_reused")
	}
	success := deploymentReceipt(&run, "success", "verdent://deployments/d1/versions/v2")
	success["launch_url"] = "https://durable.example"
	release.DeploymentAttempts[0].Outcome = delivery.DeploymentUnknown
	assertCode(t, apply(&run, actor, "release.deploy_result", success), "release_not_deployable")
	if hasProjectedAction(delivery.ProjectionFor(run), "release.deploy_result", id) {
		t.Fatal("retry offered without the original smoke result")
	}
	release.DeploymentAttempts[0].Outcome = delivery.DeploymentSmokePassed
	run.ReleaseChecks[0].EnvironmentRef = "other"
	assertCode(t, apply(&run, actor, "release.deploy_result", success), "release_check_environment_mismatch")
	if hasProjectedAction(delivery.ProjectionFor(run), "release.deploy_result", id) {
		t.Fatal("retry offered for a different environment's release checks")
	}
	run.ReleaseChecks[0].EnvironmentRef = "production"
	mustApply(t, &run, actor, "release.deploy_result", success)
	if run.Stage != delivery.StageLive || len(release.DeploymentAttempts) != 2 || release.DeploymentAttempts[0].ReceiptRef != smoke {
		t.Fatal("durable deployment did not preserve the smoke receipt")
	}
	assertCode(t, apply(&run, actor, "release.deploy_result", deploymentReceipt(&run, "smoke_passed", "new-probe")), "deployment_smoke_not_live")
	if run.Stage != delivery.StageLive {
		t.Fatal("a smoke check displaced the live service")
	}
}

func TestReconcileRetainsProviderReceiptAndReview(t *testing.T) {
	for _, outcome := range []string{"success", "failure"} {
		t.Run(outcome, func(t *testing.T) {
			run := approvedDeployment(t)
			request := deploymentReceipt(&run, "unknown", "provider://original")
			request["launch_url"] = "https://product.example"
			mustApply(t, &run, delivery.Actor{ID: "adapter", Kind: delivery.ActorSystem}, "release.deploy_result", request)
			release := &run.Releases[0]
			id := release.DeploymentAttempts[0].ID
			decision := map[string]any{"release_id": release.ID, "outcome": outcome, "receipt_ref": "inspection://one"}
			wantURL := ""
			if outcome == "success" {
				for _, changed := range []string{"https://another.example", "https://product.example/other", "https://product.example/?a=1"} {
					decision["launch_url"] = changed
					assertCode(t, apply(&run, human("m-release"), "release.reconcile", decision), "deployment_reconciliation_url_mismatch")
				}
				decision["launch_url"] = "https://product.example/"
				wantURL = "https://product.example"
			}
			mustApply(t, &run, human("m-release"), "release.reconcile", decision)
			attempt := release.DeploymentAttempts[0]
			if len(release.DeploymentAttempts) != 1 || attempt.ID != id || attempt.ResolvedAt == nil ||
				attempt.ReceiptRef != "provider://original" || attempt.ReviewRef != "inspection://one" ||
				attempt.LaunchURL != wantURL || (run.Stage == delivery.StageLive) != (outcome == "success") {
				t.Fatalf("unexpected reviewed deployment: %+v", attempt)
			}
		})
	}
}

func TestReconcileSuccessfulDeploymentRechecksOriginalGates(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		change     func(*delivery.DeliveryRun)
	}{
		{"model", "product_revision_release_mismatch", func(run *delivery.DeliveryRun) { run.Releases[0].ModelSHA256 = strings.Repeat("f", 64) }},
		{"revision", "release_stale", func(run *delivery.DeliveryRun) { run.Releases[0].CodeRevision = "other" }},
		{"quality", "release_gate_failed", func(run *delivery.DeliveryRun) { run.QualityRuns = nil }},
		{"acceptance", "release_gate_failed", func(run *delivery.DeliveryRun) { run.AcceptanceReview = nil }},
		{"release check", "release_checks_incomplete", func(run *delivery.DeliveryRun) { run.ReleaseChecks[0].Status = "failed" }},
		{"environment", "release_check_environment_mismatch", func(run *delivery.DeliveryRun) { run.ReleaseChecks[0].EnvironmentRef = "other" }},
		{"attempt", "release_not_reconcilable", func(run *delivery.DeliveryRun) { run.Releases[0].DeploymentAttempts[0].Outcome = "success" }},
		{"attempt environment", "release_not_reconcilable", func(run *delivery.DeliveryRun) { run.Releases[0].DeploymentAttempts[0].EnvironmentRef = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := approvedDeployment(t)
			actor := delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}
			mustApply(t, &run, actor, "release.deploy_result", deploymentReceipt(&run, "unknown", "provider://original"))
			tc.change(&run)
			release := &run.Releases[0]
			assertCode(t, apply(&run, human("m-release"), "release.reconcile", map[string]any{
				"release_id": release.ID, "receipt_ref": "inspection://result", "outcome": "success", "launch_url": "https://product.example",
			}), tc.code)
			if release.Status != delivery.ReleaseNeedsReconciliation || release.DeploymentAttempts[0].ResolvedAt != nil {
				t.Fatalf("invalid review resolved the attempt: %+v", release)
			}
		})
	}
}

func TestReconcileRequiresEvidenceSeparateFromSmoke(t *testing.T) {
	run := approvedDeployment(t)
	actor := delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}
	mustApply(t, &run, actor, "release.deploy_result", deploymentReceipt(&run, "smoke_passed", "provider://probe"))
	request := deploymentReceipt(&run, "unknown", "provider://original")
	request["launch_url"] = "https://user:secret@product.example"
	assertCode(t, apply(&run, actor, "release.deploy_result", request), "deployment_launch_url_invalid")
	delete(request, "launch_url")
	mustApply(t, &run, actor, "release.deploy_result", request)
	decision := map[string]any{"release_id": run.Releases[0].ID, "outcome": "success", "launch_url": "https://product.example", "receipt_ref": " "}
	assertCode(t, apply(&run, human("m-release"), "release.reconcile", decision), "deployment_reconciliation_receipt_required")
	decision["receipt_ref"] = "provider://probe"
	assertCode(t, apply(&run, human("m-release"), "release.reconcile", decision), "deployment_smoke_receipt_reused")
}
