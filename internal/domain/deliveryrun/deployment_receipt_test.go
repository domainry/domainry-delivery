package deliveryrun_test

import (
	"testing"

	delivery "github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
)

func TestNewDeploymentCannotReuseOutcomeOrInspection(t *testing.T) {
	adapter := delivery.Actor{ID: "adapter", Kind: delivery.ActorSystem}
	run := approvedDeployment(t)
	pending := deploymentReceipt(&run, "unknown", "cloud://v1")
	mustApply(t, &run, adapter, "release.deploy_result", pending)
	review := map[string]any{
		"release_id": run.Releases[0].ID, "outcome": "success",
		"launch_url": "https://product.example", "receipt_ref": " cloud://v1 ",
	}
	assertCode(t, apply(&run, human("m-release"), "release.reconcile", review), "deployment_receipt_reused")
	review["receipt_ref"] = "review://v1"
	mustApply(t, &run, human("m-release"), "release.reconcile", review)
	for _, ref := range []string{" cloud://v1 ", "review://v1"} {
		for _, outcome := range []string{"failure", "success", "unknown", "cancelled"} {
			payload := deploymentReceipt(&run, outcome, ref)
			switch outcome {
			case "failure":
				payload["failure_kind"] = "platform"
			case "success":
				payload["launch_url"] = "https://other.example"
			}
			assertCode(t, apply(&run, adapter, "release.deploy_result", payload), "deployment_receipt_reused")
		}
	}
	if run.Stage != delivery.StageLive || len(run.Releases[0].DeploymentAttempts) != 1 {
		t.Fatal("replayed result displaced the live version")
	}
	mustApply(t, &run, adapter, "release.deploy_result", deploymentReceipt(&run, "unpublished", "cloud://v1"))
	mustApply(t, &run, adapter, "release.deploy_result", deploymentReceipt(&run, "unknown", "cloud://v2"))
	for _, ref := range []string{"cloud://v1", "review://v1", "cloud://v2"} {
		review["receipt_ref"] = ref
		assertCode(t, apply(&run, human("m-release"), "release.reconcile", review), "deployment_receipt_reused")
	}
	review["receipt_ref"] = "review://v2"
	mustApply(t, &run, human("m-release"), "release.reconcile", review)
	last := run.Releases[0].DeploymentAttempts[2]
	if run.Stage != delivery.StageLive || last.ReceiptRef != "cloud://v2" || last.ReviewRef != "review://v2" {
		t.Fatalf("fresh version did not go live with its own evidence: %+v", last)
	}
}

func TestDeploymentRetryRequiresFreshReceiptAcrossReleases(t *testing.T) {
	adapter := delivery.Actor{ID: "adapter", Kind: delivery.ActorSystem}
	run := approvedDeployment(t)
	cancelled := deploymentReceipt(&run, "cancelled", "cloud://aborted")
	mustApply(t, &run, adapter, "release.deploy_result", cancelled)
	retry := deploymentReceipt(&run, "success", "cloud://aborted")
	retry["launch_url"] = "https://product.example"
	assertCode(t, apply(&run, adapter, "release.deploy_result", retry), "deployment_receipt_reused")
	failed := deploymentReceipt(&run, "failure", "cloud://failed")
	failed["failure_kind"] = "platform"
	mustApply(t, &run, adapter, "release.deploy_result", failed)
	mustApply(t, &run, human("m-product"), "release.prepare", map[string]any{"version": "1.0.1", "environment_ref": "production"})
	id := run.Releases[1].ID
	mustApply(t, &run, human("m-release"), "release.approve", map[string]any{"release_id": id})
	retry["release_id"], retry["receipt_ref"] = id, "cloud://failed"
	assertCode(t, apply(&run, adapter, "release.deploy_result", retry), "deployment_receipt_reused")
	retry["receipt_ref"] = "cloud://new"
	mustApply(t, &run, adapter, "release.deploy_result", retry)
}

func TestSupersededDeploymentCannotResumeOrReplaceTheCurrentRelease(t *testing.T) {
	for _, phase := range []string{"draft", "approved", "live", "unpublished"} {
		t.Run(phase, func(t *testing.T) {
			adapter := delivery.Actor{ID: "adapter", Kind: delivery.ActorSystem}
			run := approvedDeployment(t)
			old := run.Releases[0].ID
			failed := deploymentReceipt(&run, "failure", "cloud://failed")
			failed["failure_kind"] = "platform"
			mustApply(t, &run, adapter, "release.deploy_result", failed)
			mustApply(t, &run, human("m-product"), "release.prepare", map[string]any{"version": "1.0.1", "environment_ref": "production"})
			current := run.Releases[1].ID
			if phase != "draft" {
				mustApply(t, &run, human("m-release"), "release.approve", map[string]any{"release_id": current})
			}
			publish := deploymentReceipt(&run, "success", "cloud://current")
			publish["release_id"], publish["launch_url"] = current, "https://example.test"
			if phase == "live" || phase == "unpublished" {
				mustApply(t, &run, adapter, "release.deploy_result", publish)
			}
			if phase == "unpublished" {
				mustApply(t, &run, adapter, "release.deploy_result", map[string]any{
					"release_id": current, "environment_ref": "production", "outcome": "unpublished", "receipt_ref": "cloud://current",
				})
			}
			if hasProjectedAction(delivery.ProjectionFor(run), "release.deploy_result", old) {
				t.Error("an earlier failed release became retryable again")
			}
			publish["release_id"], publish["receipt_ref"] = old, "cloud://late"
			assertCode(t, apply(&run, adapter, "release.deploy_result", publish), "release_stale")
			failed["receipt_ref"] = "cloud://late-failure"
			assertCode(t, apply(&run, adapter, "release.deploy_result", failed), "release_stale")
			if len(run.Releases[0].DeploymentAttempts) != 1 || string(run.Releases[1].Status) != phase {
				t.Fatal("stale operation changed release history")
			}
		})
	}
}
