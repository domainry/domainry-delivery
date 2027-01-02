package deliveryrun_test

import (
	"strings"
	"testing"

	delivery "github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
)

func TestDeploymentRepairBindsImplementationToCorrectedSnapshot(t *testing.T) {
	for _, fault := range []string{"code", "category", "path", "same-revision", "old-evidence"} {
		t.Run(fault, func(t *testing.T) {
			run := approvedDeployment(t)
			adapter := delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}
			payload := deploymentReceipt(&run, "failure", "deployment://build-failed")
			payload["failure_kind"], payload["failure_owner"] = "source", "engineer"
			payload["delivery_unit_id"] = run.DeliveryUnits[0].ID
			diagnostic := map[string]string{"code": "build", "severity": "error", "path": "cmd/main.go",
				"message": "Compilation failed", "owner": "backend", "category": "compiler"}
			payload["diagnostics"] = []map[string]string{diagnostic}
			if fault == "code" || fault == "category" || fault == "path" {
				diagnostic[fault] += "\x00extra"
				assertCode(t, apply(&run, adapter, "release.deploy_result", payload), "deployment_failure_diagnostics_invalid")
				if len(run.Releases[0].DeploymentAttempts) != 0 || len(run.DeliveryUnits[0].DevelopmentRepairItems) != 0 {
					t.Fatal("ambiguous diagnostic created a repair")
				}
				return
			}
			mustApply(t, &run, adapter, "release.deploy_result", payload)
			old, revision := run.Releases[0].CodeRevision, strings.Repeat("d", 40)
			if fault == "same-revision" {
				revision = old
			}
			assertCode(t, apply(&run, agent("rd-agent"), "delivery_unit.implementation.complete", map[string]any{
				"delivery_unit_id": run.ActiveDeliveryUnitID, "phase": "implementation", "git_revision": revision,
				"summary": "Fixed", "evidence_refs": []string{"workspace:" + old + "#evidence:implementation.json"},
			}), "deployment_repair_revision_invalid")
			if unit := run.DeliveryUnits[0]; unit.Phase != delivery.DeliveryUnitImplementation || len(unit.DevelopmentRepairItems[0].Evidence) != 0 {
				t.Fatal("invalid submission completed the repair")
			}
		})
	}
}

func TestFailedSourceDeploymentRoutesOnlyTheOwningPhaseBackToRDAgent(t *testing.T) {
	for _, initialStatus := range []string{"approved", "live"} {
		t.Run(initialStatus, func(t *testing.T) {
			run := completedRun(t)
			revision := run.DeliveryUnits[0].IntegratedGitRevision
			passIndependentQuality(t, &run)
			passBusinessAcceptance(t, &run)
			mustApply(t, &run, agent("op-agent"), "release_checks.replace", map[string]any{
				"environment_ref": "production",
				"checks":          []map[string]any{{"id": "RC-01", "title": "Production configuration verified", "required": true}},
			})
			mustApply(t, &run, agent("op-agent"), "release_check.record", map[string]any{
				"check_id": "RC-01", "status": "passed", "note": "Configuration verified",
				"evidence_refs": []string{"workspace:" + revision + "#evidence:evidence/release/RC-01.md"},
			})
			mustApply(t, &run, human("m-product"), "release.prepare", map[string]any{
				"version": "1.0.0", "environment_ref": "production",
			})
			releaseID := run.Releases[0].ID
			mustApply(t, &run, human("m-release"), "release.approve", map[string]any{"release_id": releaseID})
			if initialStatus == "live" {
				mustApply(t, &run, delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}, "release.deploy_result", map[string]any{
					"release_id": releaseID, "outcome": "success", "environment_ref": "production",
					"launch_url": "https://product.example", "receipt_ref": "verdent://deployments/deploy-1/versions/version-live",
				})
			}
			mustApply(t, &run, delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}, "release.deploy_result", map[string]any{
				"release_id": releaseID, "outcome": "failure", "environment_ref": "production",
				"launch_url": "", "receipt_ref": "verdent://deployments/deploy-1/versions/version-1",
				"failure_kind": "source", "failure_owner": "engineer", "delivery_unit_id": run.DeliveryUnits[0].ID,
				"diagnostics": []map[string]any{{
					"code": "cloud_deployment_build_failed", "severity": "error", "path": "backend",
					"message": "go build failed in the cloud image build", "owner": "backend", "category": "cloud_build",
					"remediation": "Repair the backend build without rerunning unrelated phases.",
				}},
			})

			unit := run.DeliveryUnits[0]
			if run.Stage != delivery.StageAcceptance || run.ActiveDeliveryUnitID != unit.ID || unit.Phase != delivery.DeliveryUnitImplementation {
				t.Fatalf("deployment failure did not reactivate the Engineer loop: stage=%s active=%q phase=%s", run.Stage, run.ActiveDeliveryUnitID, unit.Phase)
			}
			if unit.ImplementationStatus != delivery.DeliveryGateNeedsChange || unit.VerificationStatus != delivery.DeliveryGateNeedsChange {
				t.Fatalf("deployment repair did not invalidate the integrated result: %#v", unit)
			}
			if len(unit.DevelopmentRepairItems) != 1 || unit.DevelopmentRepairItems[0].SourceKind != "cloud_deployment" {
				t.Fatalf("deployment failure did not create the targeted Engineer repair: %#v", unit.DevelopmentRepairItems)
			}
			if len(run.ReleaseChecks) != 0 {
				t.Fatalf("old release checks survived a source repair: %#v", run.ReleaseChecks)
			}
			if run.AcceptanceReview == nil || run.AcceptanceReview.Status != delivery.AcceptanceReviewAccepted || run.AcceptanceReview.AcceptedBy == "" || run.AcceptanceReview.AcceptedAt == nil || len(run.AcceptanceReview.Bugs) != 0 {
				t.Fatalf("deployment failure corrupted the completed business acceptance: %#v", run.AcceptanceReview)
			}
			attempt := run.Releases[0].DeploymentAttempts[len(run.Releases[0].DeploymentAttempts)-1]
			if run.Releases[0].Status != delivery.ReleaseFailed || attempt.FailureKind != "source" || len(attempt.Diagnostics) != 1 {
				t.Fatalf("failed deployment receipt did not retain its repair evidence: %#v", run.Releases[0])
			}
			projection := delivery.ProjectionFor(run)
			if !hasProjectedAction(projection, "delivery_unit.implementation.complete", unit.ID) || hasProjectedAction(projection, "release.prepare", "") {
				t.Fatalf("workflow did not hand the targeted repair to RD: %#v", projection.Workflow.AvailableActions)
			}
			repairedRevision := strings.Repeat("b", 40)
			advanceUnitAtRevision(t, &run, agent("rd-agent"), "delivery_unit.implementation.complete", "implementation", repairedRevision)
			verifier := delivery.Actor{ID: "verification-runner", Kind: delivery.ActorSystem}
			advanceUnitAtRevision(t, &run, verifier, "delivery_unit.verify", "verification", repairedRevision)
			if !hasProjectedAction(delivery.ProjectionFor(run), "product_revision.record", "") {
				t.Fatal("verified deployment repair did not offer executable revision recording")
			}
			mustApply(t, &run, agent("rd-agent"), "product_revision.record", map[string]any{
				"content":       run.ExecutableRevision.Content,
				"evidence_ref":  "workspace:" + repairedRevision + "#evidence:evidence/product-revision.json",
				"code_revision": repairedRevision, "model_sha256": run.ExecutableRevision.ModelSHA256,
			})
			if run.ExecutableRevision.CodeRevision != repairedRevision || len(run.Releases) != 1 || run.Releases[0].ID != releaseID || run.Releases[0].CodeRevision != revision {
				t.Fatal("repair failed to bind the new revision while preserving the failed release history")
			}
			if run.Stage != delivery.StageTesting || len(run.ExecutableRevision.RequiredTestCaseIDs) == 0 {
				t.Fatalf("deployment repair did not enter targeted testing: stage=%s required=%#v", run.Stage, run.ExecutableRevision.RequiredTestCaseIDs)
			}
			passIndependentQuality(t, &run)
			review := run.AcceptanceReview
			if run.Stage != delivery.StageAcceptance || review.Status != delivery.AcceptanceReviewOpen ||
				review.CandidateGitRevision != repairedRevision || review.EnvironmentRevision != "" ||
				review.EnvironmentRef != "" || review.RuntimeURL != "" || review.AcceptedAt != nil || review.AcceptedBy != "" {
				t.Fatalf("source repair inherited approval of %s: stage=%s candidate=%s", revision, run.Stage, review.CandidateGitRevision)
			}
			projection = delivery.ProjectionFor(run)
			if !hasProjectedAction(projection, "acceptance.environment.ready", review.ID) ||
				hasProjectedAction(projection, "release.reissue", releaseID) || hasProjectedAction(projection, "release_checks.replace", "") {
				t.Fatalf("expected a new preview before reissue: %+v", projection.Workflow.AvailableActions)
			}
			assertCode(t, apply(&run, verifier, "release.reissue", map[string]any{"release_id": releaseID}), "release_reissue_not_ready")
			assertCode(t, apply(&run, verifier, "acceptance.environment.ready", map[string]any{
				"git_revision": revision, "environment_ref": "old", "runtime_url": "http://127.0.0.1:4173",
			}), "acceptance_environment_invalid")
			readyAcceptanceEnvironment(t, &run)
			assertCode(t, apply(&run, human("m-business"), "acceptance.confirm", map[string]any{
				"git_revision": revision, "note": "Old sign-off",
			}), "acceptance_not_confirmable")
			mustApply(t, &run, human("m-business"), "acceptance.confirm", map[string]any{
				"git_revision": repairedRevision, "note": "Reviewed the repaired source.",
			})
			if run.Stage != delivery.StageRelease || review.Status != delivery.AcceptanceReviewAccepted || len(review.Bugs) != 0 {
				t.Fatalf("renewed business acceptance did not release the repair: stage=%s", run.Stage)
			}
			mustApply(t, &run, agent("op-agent"), "release_checks.replace", map[string]any{
				"environment_ref": "production",
				"checks":          []map[string]any{{"id": "RC-02", "title": "Repaired production source verified", "required": true}},
			})
			mustApply(t, &run, agent("op-agent"), "release_check.record", map[string]any{
				"check_id": "RC-02", "status": "passed", "note": "Repaired source is ready for the approved target",
				"evidence_refs": []string{"workspace:" + repairedRevision + "#evidence:evidence/release/RC-02.md"},
			})
			projection = delivery.ProjectionFor(run)
			if !hasProjectedAction(projection, "release.reissue", releaseID) || hasProjectedAction(projection, "release.prepare", "") {
				t.Fatalf("verified deployment repair did not request an automatic replacement Release: %#v", projection.Workflow.AvailableActions)
			}
			mustApply(t, &run, delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}, "release.reissue", map[string]any{"release_id": releaseID})
			if len(run.Releases) != 2 || run.Releases[1].Status != delivery.ReleaseApproved || run.Releases[1].CodeRevision != repairedRevision || run.Releases[1].EnvironmentRef != run.Releases[0].EnvironmentRef || run.Releases[1].Version != run.Releases[0].Version {
				t.Fatalf("replacement Release did not retain the approved target on the repaired revision: %#v", run.Releases)
			}
			replacementID := run.Releases[1].ID
			// A platform failure on the replacement must not reissue the
			// earlier source repair again. Retry this same approved target.
			mustApply(t, &run, verifier, "release.deploy_result", map[string]any{
				"release_id": replacementID, "outcome": "failure", "environment_ref": "production",
				"receipt_ref": "verdent://deployments/deploy-1/versions/platform-retry", "failure_kind": "platform",
			})
			projection = delivery.ProjectionFor(run)
			if !hasProjectedAction(projection, "release.deploy_result", replacementID) || hasProjectedAction(projection, "release.reissue", releaseID) {
				t.Fatalf("platform retry targeted a superseded release: %#v", projection.Workflow.AvailableActions)
			}
			assertCode(t, apply(&run, verifier, "release.reissue", map[string]any{"release_id": releaseID}), "release_reissue_source_invalid")
			mustApply(t, &run, delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}, "release.deploy_result", map[string]any{
				"release_id": replacementID, "outcome": "failure", "environment_ref": "production",
				"launch_url": "", "receipt_ref": "verdent://deployments/deploy-1/versions/version-2",
				"failure_kind": "source", "failure_owner": "engineer", "delivery_unit_id": run.DeliveryUnits[0].ID,
				"diagnostics": []map[string]any{{
					"code": "cloud_deployment_build_failed", "severity": "error", "path": "backend",
					"message": "the repaired source still fails the cloud build", "owner": "backend", "category": "cloud_build",
					"remediation": "Continue the targeted backend repair without rerunning unrelated phases.",
				}},
			})
			if run.Stage != delivery.StageAcceptance || run.ActiveDeliveryUnitID != run.DeliveryUnits[0].ID || run.DeliveryUnits[0].Phase != delivery.DeliveryUnitImplementation || run.Releases[1].Status != delivery.ReleaseFailed {
				t.Fatalf("replacement Release failure was not routed back to the owning repair phase: stage=%s active=%q unit=%#v release=%#v", run.Stage, run.ActiveDeliveryUnitID, run.DeliveryUnits[0], run.Releases[1])
			}
		})
	}
}

func TestStaleApprovedReleaseIsReissuedForTheCurrentVerifiedRevision(t *testing.T) {
	run := completedRun(t)
	currentRevision := run.DeliveryUnits[0].IntegratedGitRevision
	passIndependentQuality(t, &run)
	passBusinessAcceptance(t, &run)
	mustApply(t, &run, agent("op-agent"), "release_checks.replace", map[string]any{
		"environment_ref": "production",
		"checks":          []map[string]any{{"id": "RC-01", "title": "Production configuration verified", "required": true}},
	})
	mustApply(t, &run, agent("op-agent"), "release_check.record", map[string]any{
		"check_id": "RC-01", "status": "passed", "note": "Configuration verified",
		"evidence_refs": []string{"workspace:" + currentRevision + "#evidence:evidence/release/RC-01.md"},
	})
	mustApply(t, &run, human("m-product"), "release.prepare", map[string]any{
		"version": "1.0.0", "environment_ref": "production",
	})
	staleReleaseID := run.Releases[0].ID
	mustApply(t, &run, human("m-release"), "release.approve", map[string]any{"release_id": staleReleaseID})
	run.Releases[0].CodeRevision = strings.Repeat("f", 40)
	run.Releases[0].ProductRevision = 0
	run.Releases[0].ProductRevisionRef = "workspace:stale#evidence:product-revision.json"
	run.Releases[0].ModelSHA256 = strings.Repeat("e", 64)

	projection := delivery.ProjectionFor(run)
	if len(projection.Workflow.AvailableActions) != 1 || !hasProjectedAction(projection, "release.reissue", staleReleaseID) || hasProjectedAction(projection, "release.deploy_result", staleReleaseID) {
		t.Fatalf("stale approved Release was not replaced before deployment: %#v", projection.Workflow.AvailableActions)
	}
	mustApply(t, &run, delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}, "release.reissue", map[string]any{"release_id": staleReleaseID})
	if len(run.Releases) != 2 || run.Releases[0].Status != delivery.ReleaseCancelled {
		t.Fatalf("stale approved Release was not superseded: %#v", run.Releases)
	}
	replacement := run.Releases[1]
	if replacement.Status != delivery.ReleaseApproved || replacement.CodeRevision != currentRevision || replacement.ProductRevision != run.ExecutableRevision.TargetRevision || replacement.ProductRevisionRef != run.ExecutableRevision.EvidenceRef || replacement.ModelSHA256 != run.ExecutableRevision.ModelSHA256 || replacement.EnvironmentRef != run.Releases[0].EnvironmentRef || replacement.Version != run.Releases[0].Version || replacement.ApprovedBy != run.Releases[0].ApprovedBy {
		t.Fatalf("replacement Release did not bind the current verified source and approved target: %#v", replacement)
	}
}

func TestDeploymentRepairThatFindsProductDefectReopensAcceptance(t *testing.T) {
	run := completedRun(t)
	acceptedRevision := run.DeliveryUnits[0].IntegratedGitRevision
	passIndependentQuality(t, &run)
	passBusinessAcceptance(t, &run)
	acceptedAt := run.AcceptanceReview.AcceptedAt
	mustApply(t, &run, agent("op-agent"), "release_checks.replace", map[string]any{
		"environment_ref": "production",
		"checks":          []map[string]any{{"id": "RC-01", "title": "Production configuration verified", "required": true}},
	})
	mustApply(t, &run, agent("op-agent"), "release_check.record", map[string]any{
		"check_id": "RC-01", "status": "passed", "note": "Configuration verified",
		"evidence_refs": []string{"workspace:" + acceptedRevision + "#evidence:evidence/release/RC-01.md"},
	})
	mustApply(t, &run, human("m-product"), "release.prepare", map[string]any{
		"version": "1.0.0", "environment_ref": "production",
	})
	releaseID := run.Releases[0].ID
	mustApply(t, &run, human("m-release"), "release.approve", map[string]any{"release_id": releaseID})
	mustApply(t, &run, delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}, "release.deploy_result", map[string]any{
		"release_id": releaseID, "outcome": "failure", "environment_ref": "production",
		"receipt_ref":  "verdent://deployments/deploy-1/versions/version-1",
		"failure_kind": "source", "failure_owner": "engineer", "delivery_unit_id": run.DeliveryUnits[0].ID,
		"diagnostics": []map[string]any{{
			"code": "cloud_deployment_build_failed", "severity": "error", "path": "backend",
			"message": "go build failed in the cloud image build", "owner": "backend", "category": "cloud_build",
			"remediation": "Repair the backend build without rerunning unrelated phases.",
		}},
	})

	deploymentRevision := strings.Repeat("b", 40)
	advanceUnitAtRevision(t, &run, agent("rd-agent"), "delivery_unit.implementation.complete", "implementation", deploymentRevision)
	verifier := delivery.Actor{ID: "verification-runner", Kind: delivery.ActorSystem}
	advanceUnitAtRevision(t, &run, verifier, "delivery_unit.verify", "verification", deploymentRevision)
	mustApply(t, &run, agent("rd-agent"), "product_revision.record", map[string]any{
		"content": run.ExecutableRevision.Content, "evidence_ref": "workspace:" + deploymentRevision + "#evidence:evidence/product-revision.json",
		"code_revision": deploymentRevision, "model_sha256": run.ExecutableRevision.ModelSHA256,
	})
	qualityAction := delivery.ProjectionFor(run).Workflow.AvailableActions[0]
	mustApply(t, &run, agent("qa-agent"), "quality.record", map[string]any{
		"test_case_id": qualityAction.TargetID, "git_revision": deploymentRevision, "result": "fail",
		"note": "The deployment retest exposed a frontend product defect.", "failure_owner": "engineer",
		"evidence_refs": []string{"workspace:" + deploymentRevision + "#evidence:evidence/quality/failure.md"},
	})

	productRevision := strings.Repeat("c", 40)
	productAttempt := strings.Repeat("d", 40)
	advanceUnitAtRevision(t, &run, agent("rd-agent"), "delivery_unit.implementation.complete", "implementation", productAttempt)
	reportGap(t, &run, "engineer", "verification", productAttempt)
	previous := run.DeliveryUnits[0].DevelopmentRepairItems[0]
	if previous.SourceKind != "cloud_deployment" || previous.Status != delivery.DevelopmentTodoCompleted ||
		len(previous.Evidence) != 1 || previous.Evidence[0].GitRevision != deploymentRevision {
		t.Fatal("a later QA repair reopened the historical deployment")
	}
	advanceUnitAtRevision(t, &run, agent("rd-agent"), "delivery_unit.implementation.complete", "implementation", productRevision)
	advanceUnitAtRevision(t, &run, verifier, "delivery_unit.verify", "verification", productRevision)
	mustApply(t, &run, agent("rd-agent"), "product_revision.record", map[string]any{
		"content": run.ExecutableRevision.Content, "evidence_ref": "workspace:" + productRevision + "#evidence:evidence/product-revision.json",
		"code_revision": productRevision, "model_sha256": run.ExecutableRevision.ModelSHA256,
	})
	passIndependentQuality(t, &run)

	review := run.AcceptanceReview
	if run.Stage != delivery.StageAcceptance || review == nil || review.Status != delivery.AcceptanceReviewOpen || review.CandidateGitRevision != productRevision || review.EnvironmentRevision != "" || review.EnvironmentRef != "" || review.RuntimeURL != "" || review.AcceptedBy != "" || review.AcceptedAt != nil {
		t.Fatalf("product defect discovered during deployment repair did not reopen acceptance for the verified revision: stage=%s review=%#v", run.Stage, review)
	}
	if !hasProjectedAction(delivery.ProjectionFor(run), "acceptance.environment.ready", review.ID) {
		t.Fatalf("reopened acceptance did not request the current environment: %#v", delivery.ProjectionFor(run).Workflow.AvailableActions)
	}

	// A run already persisted in the stale accepted state before this fix must
	// recover through the same trusted environment-ready action after rollout.
	review.Status = delivery.AcceptanceReviewAccepted
	review.CandidateGitRevision = acceptedRevision
	review.EnvironmentRevision = acceptedRevision
	review.EnvironmentRef = "acceptance://stale"
	review.RuntimeURL = "http://127.0.0.1:4173"
	review.AcceptedBy = "m-business"
	review.AcceptedAt = acceptedAt
	if !hasProjectedAction(delivery.ProjectionFor(run), "acceptance.environment.ready", review.ID) {
		t.Fatalf("persisted stale acceptance did not expose its recovery action: %#v", delivery.ProjectionFor(run).Workflow.AvailableActions)
	}
	mustApply(t, &run, delivery.Actor{ID: "acceptance-runtime", Kind: delivery.ActorSystem}, "acceptance.environment.ready", map[string]any{
		"git_revision": productRevision, "environment_ref": "acceptance://current", "runtime_url": "http://127.0.0.1:4174",
	})
	if review.Status != delivery.AcceptanceReviewOpen || review.CandidateGitRevision != productRevision || review.EnvironmentRevision != productRevision || review.EnvironmentRef != "acceptance://current" || review.AcceptedBy != "" || review.AcceptedAt != nil {
		t.Fatalf("persisted stale acceptance did not recover onto the current environment: %#v", review)
	}
}

func TestPlatformDeploymentFailureDoesNotInventSourceRepair(t *testing.T) {
	run := completedRun(t)
	revision := run.DeliveryUnits[0].IntegratedGitRevision
	passIndependentQuality(t, &run)
	passBusinessAcceptance(t, &run)
	mustApply(t, &run, agent("op-agent"), "release_checks.replace", map[string]any{
		"environment_ref": "production",
		"checks":          []map[string]any{{"id": "RC-01", "title": "Production configuration verified", "required": true}},
	})
	mustApply(t, &run, agent("op-agent"), "release_check.record", map[string]any{
		"check_id": "RC-01", "status": "passed", "note": "Configuration verified",
		"evidence_refs": []string{"workspace:" + revision + "#evidence:evidence/release/RC-01.md"},
	})
	mustApply(t, &run, human("m-product"), "release.prepare", map[string]any{
		"version": "1.0.0", "environment_ref": "production",
	})
	releaseID := run.Releases[0].ID
	mustApply(t, &run, human("m-release"), "release.approve", map[string]any{"release_id": releaseID})
	mustApply(t, &run, delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}, "release.deploy_result", map[string]any{
		"release_id": releaseID, "outcome": "failure", "environment_ref": "production",
		"launch_url": "", "receipt_ref": "verdent://deployments/deploy-1/versions/version-1",
		"failure_kind": "platform", "failure_owner": "", "delivery_unit_id": "", "diagnostics": []map[string]any{},
	})

	if run.ActiveDeliveryUnitID != "" || run.AcceptanceReview == nil || run.AcceptanceReview.Status != delivery.AcceptanceReviewAccepted {
		t.Fatalf("platform failure was incorrectly routed into product source repair: %#v", run)
	}
}
