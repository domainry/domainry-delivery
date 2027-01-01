package database

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"os"
	"strings"
	"testing"

	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
	"github.com/domainry/domainry-delivery/internal/domain/product"
	"github.com/domainry/domainry-delivery/internal/infrastructure/attachmentstorage"
	"github.com/domainry/domainry-delivery/internal/utcjson"
)

// Keep both installed versions in one run. Plane reads only the public
// projections round-tripped through SQLite, never a hand-built approval.
func TestInstalledSourceRepairRequiresCurrentBusinessAcceptance(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	files, err := attachmentstorage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service := application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store, AttachmentRecords: store, Attachments: files})
	f := prepareDelivery(t, store, service, "procurement", []product.FeatureAcceptanceScenario{{
		ID: "T2-N1", Title: "Self approval", Given: []string{"An open purchase request"},
		When: "The buyer approves their own request", Then: []string{"The approval is refused"},
	}})
	run, send := f.run, f.dispatch
	adapter := domain.Actor{ID: "deployment-adapter", Kind: domain.ActorSystem}
	acceptor := domain.Actor{ID: "m-business", Kind: domain.ActorHuman}
	qa := domain.Actor{ID: "qa-agent", Kind: domain.ActorAgent}
	reader := application.WithTrustedPrincipal(t.Context(), run.TenantID, acceptor, application.PermissionProductRead)
	readProduct := func() product.Product {
		t.Helper()
		p, err := service.GetProduct(reader, run.TenantID, run.Product.ID)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	var snapshots []deliveryrun.Projection
	snapshot := func() {
		t.Helper()
		saved, err := loadRunState(t.Context(), store.db, store.renderer, run.TenantID, run.ID)
		if err != nil || saved.Revision != run.Revision {
			t.Fatalf("load run revision %d: %v", run.Revision, err)
		}
		snapshots = append(snapshots, deliveryrun.ProjectionFor(saved))
	}
	var issue, reviewID string
	var screenshot bytes.Buffer
	if err := png.Encode(&screenshot, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	var attachmentID string
	var original product.Product
	for i, revision := range []string{"workspace-" + strings.Repeat("a", 64), "workspace-" + strings.Repeat("b", 64)} {
		f.models[revision] = strings.Repeat("d", 64)
		f.implement(revision)
		snapshot()
		send("qa-"+revision, qa, "quality.record", map[string]any{
			"test_case_id": run.TestCases[0].ID, "git_revision": revision, "result": "pass", "note": "Denied",
			"evidence_refs": []string{"workspace:" + revision + "#evidence:qa.json"},
		})
		snapshot()
		review := run.AcceptanceReview
		if run.Stage != deliveryrun.StageAcceptance || review.Status != deliveryrun.AcceptanceReviewOpen ||
			review.CandidateGitRevision != revision || review.EnvironmentRef != "" || review.AcceptedAt != nil {
			t.Fatalf("candidate %d reused a previous decision", i)
		}
		if i == 1 {
			if review.ID != reviewID || len(review.Bugs) != 1 || review.Bugs[0].ID != issue ||
				review.Bugs[0].Status != deliveryrun.AcceptanceBugReadyForRetest || review.Bugs[0].ReadyForRetestRevision != revision {
				t.Fatal("previously closed issue not returned to this candidate")
			}
			if p := readProduct(); p.Revision != original.Revision || p.CurrentDefinitionRevision != original.CurrentDefinitionRevision {
				t.Fatal("a source repair changed the installed Product before redeployment")
			}
		}
		send("ready-"+revision, adapter, "acceptance.environment.ready", map[string]any{
			"git_revision": revision, "environment_ref": "acceptance://" + run.ID + "/" + revision,
			"runtime_url": "http://127.0.0.1:4173",
		})
		if i == 0 {
			reviewID = review.ID
			ctx := application.WithTrustedPrincipal(t.Context(), run.TenantID, acceptor, application.PermissionDeliveryRunWrite)
			upload, err := service.UploadAcceptanceAttachment(ctx, run.TenantID, run.ID, application.UploadFeatureAttachment{
				ClientID: "sample-screenshot", DeviceID: "desktop", Filename: "approval.png", Data: screenshot.Bytes(),
			})
			if err != nil {
				t.Fatal(err)
			}
			attachmentID = upload.ID
			send("report", acceptor, "acceptance.bug.report", map[string]any{
				"git_revision": revision, "title": "Check approver", "description": "Submit as buyer",
				"expected": "Denied", "actual": "Unclear", "severity": "minor", "evidence_refs": []string{"attachment://" + attachmentID},
			})
			issue = run.AcceptanceReview.Bugs[0].ID
			send("triage", qa, "acceptance.bug.triage", map[string]any{
				"bug_id": issue, "outcome": "not_reproduced", "note": "Please check again",
				"evidence_refs": []string{"workspace:" + revision + "#evidence:check.json"},
			})
		}
		send("resolve-"+revision, acceptor, "acceptance.bug.resolve", map[string]any{"bug_id": issue, "note": "Checked refusal"})
		send("confirm-"+revision, acceptor, "acceptance.confirm", map[string]any{
			"git_revision": revision, "note": "Reviewed the current preview", "effort": map[string]int{"business_minutes": i + 1},
		})
		f.approveProcurement(revision)
		snapshot()
		f.installProcurement(revision)
		snapshot()
		if i == 0 {
			original = readProduct()
			// One independent fault appears twice in the build output. Keep
			// all three diagnostics but create just two repair tasks.
			asset := map[string]any{
				"code": "cloud_deployment_build_failed", "severity": "error", "path": "frontend/entry.ts",
				"message": "Asset failed", "owner": "frontend", "category": "cloud_build",
			}
			f.failProcurementBuild(asset, asset)
			if len(run.DeliveryUnits[0].DevelopmentRepairItems) != 2 {
				t.Fatal("deployment diagnostics did not yield one repair per distinct fault")
			}
			// The first implementation fails verification. Neither that
			// snapshot nor a different task can attest to the accepted build.
			intermediate := "workspace-" + strings.Repeat("c", 64)
			refs := []string{"workspace:" + intermediate + "#evidence:implementation.json"}
			send("first-fix", domain.Actor{ID: "engineer", Kind: domain.ActorAgent}, "delivery_unit.implementation.complete", map[string]any{
				"delivery_unit_id": run.Feature.ID, "phase": "implementation", "git_revision": intermediate,
				"summary": "First fix", "evidence_refs": refs,
			})
			send("not-ready", adapter, "delivery_unit.gap.report", map[string]any{
				"delivery_unit_id": run.Feature.ID, "phase": "verification", "git_revision": intermediate,
				"summary": "Verification failed", "evidence_refs": refs, "failure_owner": "engineer",
				"diagnostics": []map[string]any{asset},
			})
			for _, task := range run.DeliveryUnits[0].DevelopmentRepairItems {
				if task.SourceKind == "cloud_deployment" && (task.Status == deliveryrun.DevelopmentTodoCompleted || len(task.Evidence) != 1) {
					t.Fatal("verification failure left a deployment task closed on the rejected snapshot")
				}
			}
		}
	}
	current := readProduct()
	ctx := application.WithTrustedPrincipal(t.Context(), run.TenantID, acceptor, application.PermissionDeliveryRunRead)
	download, err := service.DownloadAcceptanceAttachment(ctx, run.TenantID, run.ID, attachmentID)
	if err != nil || download.Data != base64.StdEncoding.EncodeToString(screenshot.Bytes()) {
		t.Fatalf("initial screenshot changed after deployment repair: %v", err)
	}
	if current.CurrentDefinitionRevision != original.CurrentDefinitionRevision+1 || len(current.Revisions) != len(original.Revisions)+1 ||
		current.CurrentDeployment == nil || current.CurrentDeployment.ReleaseID != run.Releases[1].ID {
		t.Fatal("installation failed to advance exactly once")
	}
	var minutes []uint32
	for _, event := range snapshots[len(snapshots)-1].AcceptanceReview.Events {
		if event.Kind == "acceptance_confirmed" && event.Effort != nil && event.Effort.BusinessMinutes != nil {
			minutes = append(minutes, *event.Effort.BusinessMinutes)
		}
	}
	if len(minutes) != 2 || minutes[0] != 1 || minutes[1] != 2 {
		t.Fatalf("business confirmation history changed: %v", minutes)
	}
	if file := os.Getenv("DOMAINRY_TEST_INSTALL_REPAIR_PROJECTIONS"); file != "" {
		raw, err := utcjson.Marshal(snapshots)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

const testProcurementEnv = "env://production/procurement"

func (f deliveryFixture) approveProcurement(revision string) {
	op := domain.Actor{ID: "op-agent", Kind: domain.ActorAgent}
	adapter := domain.Actor{ID: "deployment-adapter", Kind: domain.ActorSystem}
	f.dispatch("checks-"+revision, op, "release_checks.replace", map[string]any{
		"environment_ref": testProcurementEnv, "checks": []map[string]any{{"id": "RC-01", "title": "Configuration", "required": true}},
	})
	f.dispatch("check-"+revision, op, "release_check.record", map[string]any{
		"check_id": "RC-01", "status": "passed", "note": "Verified",
		"evidence_refs": []string{"workspace:" + revision + "#evidence:check.json"},
	})
	if len(f.run.Releases) == 0 {
		f.dispatch("prepare", domain.Actor{ID: "m-product", Kind: domain.ActorHuman}, "release.prepare", map[string]any{
			"version": "1.0.0", "environment_ref": testProcurementEnv,
		})
		f.dispatch("approve", domain.Actor{ID: "m-release", Kind: domain.ActorHuman}, "release.approve", map[string]any{"release_id": f.run.Releases[0].ID})
	} else {
		f.dispatch("reissue", adapter, "release.reissue", map[string]any{"release_id": f.run.Releases[0].ID})
	}
}

func (f deliveryFixture) installProcurement(revision string) {
	adapter := domain.Actor{ID: "deployment-adapter", Kind: domain.ActorSystem}
	f.dispatch("deploy-"+revision, adapter, "release.deploy_result", map[string]any{
		"release_id": f.run.Releases[len(f.run.Releases)-1].ID, "outcome": "success", "environment_ref": testProcurementEnv,
		"launch_url": "https://product.example", "receipt_ref": "deployment://" + revision,
	})
}

func (f deliveryFixture) failProcurementBuild(extra ...map[string]any) {
	adapter := domain.Actor{ID: "deployment-adapter", Kind: domain.ActorSystem}
	diagnostics := []map[string]any{{
		"code": "cloud_deployment_build_failed", "severity": "error", "path": "cmd/runtime/deployment_check.go",
		"message": "Build failed", "owner": "backend", "category": "cloud_build",
	}}
	f.dispatch("build-failed", adapter, "release.deploy_result", map[string]any{
		"release_id": f.run.Releases[0].ID, "outcome": "failure", "environment_ref": testProcurementEnv,
		"receipt_ref": "deployment://build-failed", "failure_kind": "source", "failure_owner": "engineer",
		"delivery_unit_id": f.run.Feature.ID, "diagnostics": append(diagnostics, extra...),
	})
}
