package database

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"slices"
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
	var originalReport domain.Command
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
		ctx := application.WithTrustedPrincipal(t.Context(), run.TenantID, acceptor, application.PermissionDeliveryRunWrite)
		if i == 0 {
			reviewID = review.ID
			upload, err := service.UploadAcceptanceAttachment(ctx, run.TenantID, run.ID, application.UploadFeatureAttachment{
				ClientID: "sample-screenshot", DeviceID: "desktop", Filename: "approval.png", Data: screenshot.Bytes(),
			})
			if err != nil {
				t.Fatal(err)
			}
			attachmentID = upload.ID
			payload, err := json.Marshal(map[string]any{
				"git_revision": revision, "title": "Check approver", "description": "Submit as buyer",
				"expected": "Denied", "actual": "Unclear", "severity": "minor", "evidence_refs": []string{"attachment://" + attachmentID},
			})
			if err != nil {
				t.Fatal(err)
			}
			originalReport = domain.Command{ClientID: "initial-report", ExpectedRevision: run.Revision, Actor: acceptor, Type: "acceptance.bug.report", Payload: payload}
			reported, err := service.Dispatch(ctx, run.TenantID, run.ID, originalReport)
			if err != nil {
				t.Fatal(err)
			}
			*run = reported
			issue = run.AcceptanceReview.Bugs[0].ID
			send("triage", qa, "acceptance.bug.triage", map[string]any{
				"bug_id": issue, "outcome": "not_reproduced", "note": "Please check again",
				"evidence_refs": []string{"workspace:" + revision + "#evidence:check.json"},
			})
		} else {
			// A retry still owns the old receipt. A fresh report on this build
			// cannot use its predecessor's attachment, even in the same review.
			replayed, err := service.Dispatch(ctx, run.TenantID, run.ID, originalReport)
			if err != nil || replayed.Revision != originalReport.ExpectedRevision+1 || replayed.AcceptanceReview.Bugs[0].ID != issue {
				t.Fatalf("lost original report receipt after repair: %v", err)
			}
			stale := originalReport
			stale.ClientID, stale.ExpectedRevision = "stale-screenshot", run.Revision
			stale.Payload = bytes.ReplaceAll(stale.Payload, []byte(replayed.ExecutableRevision.CodeRevision), []byte(revision))
			_, err = service.Dispatch(ctx, run.TenantID, run.ID, stale)
			var rejection *domain.Error
			if !errors.As(err, &rejection) || rejection.Code != "acceptance_bug_attachment_invalid" {
				t.Fatalf("expected refusal of a different build's screenshot: %v", err)
			}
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
			// Two diagnostics share one frontend repair identity.
			asset := map[string]any{
				"code": "cloud_deployment_build_failed", "severity": "error", "path": "frontend/entry.ts",
				"message": "Asset failed", "owner": "frontend", "category": "cloud_build",
			}
			f.failProcurementBuild(asset, map[string]any{
				"code": asset["code"], "severity": "error", "path": asset["path"],
				"message": "Line 28: unresolved import", "owner": "frontend", "category": asset["category"],
				"remediation": "Fix the component reference",
			})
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
			// One verification task can carry more findings than fit inline in Deck.
			var findings []deliveryrun.GateDiagnostic
			for line := 1; line <= 12; line++ {
				findings = append(findings, deliveryrun.GateDiagnostic{
					Code: "cloud_deployment_build_failed", Severity: "error", Path: "frontend/entry.ts",
					Owner: "frontend", Category: "cloud_build",
					Message:     fmt.Sprintf("Line %d: %sfailed", line, strings.Repeat("unresolved import ", 100)),
					Remediation: fmt.Sprintf("Check component %d.", line),
				})
			}
			send("not-ready", adapter, "delivery_unit.gap.report", map[string]any{
				"delivery_unit_id": run.Feature.ID, "phase": "verification", "git_revision": intermediate,
				"summary": "Verification failed", "evidence_refs": refs, "failure_owner": "engineer",
				"diagnostics": findings,
			})
			ctx := application.WithTrustedPrincipal(t.Context(), run.TenantID, acceptor, application.PermissionDeliveryRunRead)
			input, err := service.AgentContext(ctx, run.TenantID, run.ID)
			if err != nil || input.DeliveryRun.Revision != run.Revision {
				t.Fatalf("read the pending repair assignment: %v", err)
			}
			tasks := input.DeliveryRun.DeliveryUnits[0].DevelopmentRepairItems
			if len(tasks) != 3 || tasks[2].SourceKind != "verification_gap" {
				t.Fatal("verification and deployment findings must remain separate")
			}
			for _, finding := range findings {
				if !strings.Contains(tasks[2].Detail, finding.Message) || !strings.Contains(tasks[2].Detail, finding.Remediation) {
					t.Fatalf("missing verification detail for %s", finding.Remediation)
				}
			}
			for _, task := range tasks {
				if task.SourceKind == "cloud_deployment" && strings.Contains(task.Detail, "frontend/entry.ts") &&
					(!strings.Contains(task.Detail, "Asset failed") || !strings.Contains(task.Detail, "Line 28: unresolved import") ||
						!strings.Contains(task.Detail, "Fix the component reference")) {
					t.Fatal("reopening a failed build dropped the second error or its remediation")
				}
				if task.SourceKind == "cloud_deployment" && (task.Status == deliveryrun.DevelopmentTodoCompleted || len(task.Evidence) != 1) {
					t.Fatal("verification failure left a deployment task closed on the rejected snapshot")
				}
			}
			if file := os.Getenv("DOMAINRY_TEST_DEPLOYMENT_REPAIR_CONTEXT"); file != "" {
				raw, err := utcjson.Marshal(input)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, raw, 0600); err != nil {
					t.Fatal(err)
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

func TestReturningSourceRequiresFreshPreviewAndDecision(t *testing.T) {
	var histories [][]deliveryrun.Projection
	for _, name := range []string{"rejected", "installed"} {
		t.Run(name, func(t *testing.T) {
			histories = append(histories, returningSourceHistory(t, name == "installed"))
		})
	}
	if file := os.Getenv("DOMAINRY_TEST_RETURNING_RELEASES"); file != "" && !t.Failed() {
		raw, err := utcjson.Marshal(histories)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// A is installed, B either fails QA or becomes the next installation, then
// A returns. A failed candidate must not advance the installed baseline.
func returningSourceHistory(t *testing.T, installB bool) []deliveryrun.Projection {
	store := openTestStore(t)
	defer store.Close()
	service := application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store})
	f := prepareDelivery(t, store, service, "procurement", []product.FeatureAcceptanceScenario{{
		ID: "T2-N1", Title: "Self approval", Given: []string{"Open request"}, When: "Buyer approves", Then: []string{"Denied"},
	}})
	a, b := "workspace-"+strings.Repeat("a", 64), "workspace-"+strings.Repeat("b", 64)
	f.models[a], f.models[b] = strings.Repeat("d", 64), strings.Repeat("e", 64)
	qa := domain.Actor{ID: "qa-agent", Kind: domain.ActorAgent}
	adapter := domain.Actor{ID: "deployment-adapter", Kind: domain.ActorSystem}
	acceptor := domain.Actor{ID: "m-business", Kind: domain.ActorHuman}
	var builds, sources []string
	var snapshots []deliveryrun.Projection
	snapshot := func() deliveryrun.DeliveryRun {
		t.Helper()
		saved, err := loadRunState(t.Context(), store.db, store.renderer, f.run.TenantID, f.run.ID)
		if err != nil || saved.Revision != f.run.Revision {
			t.Fatalf("reload revision %d: %v", f.run.Revision, err)
		}
		snapshots = append(snapshots, deliveryrun.ProjectionFor(saved))
		return saved
	}
	reader := application.WithTrustedPrincipal(t.Context(), f.run.TenantID, acceptor, application.PermissionProductRead)
	installed := func() product.Product {
		t.Helper()
		p, err := service.GetProduct(reader, f.run.TenantID, f.run.Product.ID)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	var first, previous product.Product
	for i, revision := range []string{a, b, a} {
		f.implement(revision)
		if i == 2 {
			snapshot()
		}
		build := f.run.ExecutableRevision.BuildID
		result := map[string]any{
			"test_case_id": f.run.TestCases[0].ID, "git_revision": revision, "result": "pass", "note": "Denied",
			"evidence_refs": []string{"workspace:" + revision + "#evidence:qa.json"},
		}
		if revision == b && !installB {
			result["result"], result["failure_owner"], result["note"] = "fail", "engineer", "Unexpected approval"
		}
		f.dispatch("qa-"+build, qa, "quality.record", result)
		if revision == b && !installB {
			continue
		}
		review := f.run.AcceptanceReview
		if f.run.Stage != deliveryrun.StageAcceptance || review == nil || review.Status != deliveryrun.AcceptanceReviewOpen ||
			review.CandidateBuildID != build || review.EnvironmentRef != "" || review.AcceptedAt != nil {
			t.Fatal("a returning source inherited a previous preview or acceptance")
		}
		if i == 2 {
			snapshot()
		}
		// Same provider reference, URL, actor, revision and note on both A builds.
		f.dispatch("ready-"+build, adapter, "acceptance.environment.ready", map[string]any{
			"git_revision": revision, "environment_ref": "acceptance://" + f.run.ID, "runtime_url": "http://127.0.0.1:4173",
		})
		f.dispatch("confirm-"+build, acceptor, "acceptance.confirm", map[string]any{
			"git_revision": revision, "note": "Checked refusal",
		})
		builds = append(builds, build)
		sources = append(sources, revision)
		if i < 2 {
			f.approveProcurement(revision)
			f.installProcurement(revision)
			previous = installed()
			if i == 0 {
				first = previous
			}
			f.failProcurementBuild()
		}
	}
	saved := snapshot()
	if saved.Stage != deliveryrun.StageRelease || len(builds) < 2 || builds[0] == builds[len(builds)-1] {
		t.Fatal("expected a fresh decision on the returning build")
	}
	events := saved.AcceptanceReview.Events
	kinds := []string{"acceptance_opened", "environment_ready", "acceptance_confirmed"}
	if len(events) != 3*len(builds) {
		t.Fatalf("expected %d reviews, got %d events", len(builds), len(events))
	}
	for i, event := range events {
		if i == 3 {
			kinds[0] = "acceptance_reopened"
		}
		if event.Kind != kinds[i%3] || event.BuildID != builds[i/3] || event.GitRevision != sources[i/3] {
			t.Fatalf("wrong event at %d: %+v", i, event)
		}
	}
	// Replay the original evidence in memory while leaving SQLite untouched.
	for _, old := range []int{1, 2} {
		current := len(events) - 3 + old
		replaced := events[current]
		events[current] = events[old]
		events[current].OccurredAt = replaced.OccurredAt
		if deliveryrun.DeriveStage(&saved) != deliveryrun.StageAcceptance {
			t.Fatalf("original %s released the returning source", replaced.Kind)
		}
		events[current] = replaced
	}
	f.approveProcurement(a)
	snapshot()
	if installed().Revision != previous.Revision {
		t.Fatal("approval changed the installed product before deployment")
	}
	f.installProcurement(a)
	live := snapshot()
	p := installed()
	target := first.CurrentDefinitionRevision
	if installB {
		target += 2
	}
	last := live.Releases[len(live.Releases)-1]
	if live.Stage != deliveryrun.StageLive || last.ProductRevision != target || len(live.Releases) != len(builds) ||
		p.CurrentDefinitionRevision != target || p.CurrentReleaseRevision != target || len(p.Revisions) != len(first.Revisions)+int(target-first.CurrentDefinitionRevision) ||
		p.CurrentDeployment == nil || p.CurrentDeployment.ReleaseID != last.ID || p.CurrentDeployment.ReceiptRef == first.CurrentDeployment.ReceiptRef ||
		p.Revisions[len(p.Revisions)-1].CodeRevision != a {
		t.Fatalf("incorrect installation on return: expected R%d, got R%d", target, p.CurrentDefinitionRevision)
	}
	t.Logf("return to A: product R%d -> R%d -> R%d, %d approvals, current release %s", first.CurrentDefinitionRevision, previous.CurrentDefinitionRevision, target, len(builds), last.ID)
	return snapshots
}

const testProcurementEnv = "env://production/procurement"

func (f deliveryFixture) approveProcurement(revision string) {
	op := domain.Actor{ID: "op-agent", Kind: domain.ActorAgent}
	adapter := domain.Actor{ID: "deployment-adapter", Kind: domain.ActorSystem}
	build := f.run.ExecutableRevision.BuildID
	f.dispatch("checks-"+build, op, "release_checks.replace", map[string]any{
		"environment_ref": testProcurementEnv, "checks": []map[string]any{{"id": "RC-01", "title": "Configuration", "required": true}},
	})
	f.dispatch("check-"+build, op, "release_check.record", map[string]any{
		"check_id": "RC-01", "status": "passed", "note": "Verified",
		"evidence_refs": []string{"workspace:" + revision + "#evidence:check.json"},
	})
	if len(f.run.Releases) == 0 {
		// The desktop starts with one coordinator. SDK fixtures assign
		// these roles to separate members. Use the actual run's roster.
		operator := func(role string) domain.Actor {
			for _, member := range f.run.Members {
				if slices.Contains(member.Roles, role) {
					return domain.Actor{ID: member.ID, Kind: domain.ActorHuman}
				}
			}
			return domain.Actor{}
		}
		f.dispatch("prepare", operator(deliveryrun.RoleProductOwner), "release.prepare", map[string]any{
			"version": "1.0.0", "environment_ref": testProcurementEnv,
		})
		f.dispatch("approve", operator(deliveryrun.RoleReleaseApprover), "release.approve", map[string]any{"release_id": f.run.Releases[0].ID})
	} else {
		f.dispatch("reissue-"+build, adapter, "release.reissue", map[string]any{"release_id": f.run.Releases[len(f.run.Releases)-1].ID})
	}
}

func (f deliveryFixture) installProcurement(revision string) {
	adapter := domain.Actor{ID: "deployment-adapter", Kind: domain.ActorSystem}
	id := f.run.Releases[len(f.run.Releases)-1].ID
	f.dispatch("deploy-"+id, adapter, "release.deploy_result", map[string]any{
		"release_id": id, "outcome": "success", "environment_ref": testProcurementEnv,
		"launch_url": "https://product.example", "receipt_ref": "deployment://" + revision + "/" + id,
	})
}

func (f deliveryFixture) failProcurementBuild(extra ...map[string]any) {
	adapter := domain.Actor{ID: "deployment-adapter", Kind: domain.ActorSystem}
	diagnostics := []map[string]any{{
		"code": "cloud_deployment_build_failed", "severity": "error", "path": "cmd/runtime/deployment_check.go",
		"message": "Build failed", "owner": "backend", "category": "cloud_build",
	}}
	id := f.run.Releases[len(f.run.Releases)-1].ID
	f.dispatch("build-failed-"+id, adapter, "release.deploy_result", map[string]any{
		"release_id": id, "outcome": "failure", "environment_ref": testProcurementEnv,
		"receipt_ref": "deployment://build-failed/" + id, "failure_kind": "source", "failure_owner": "engineer",
		"delivery_unit_id": f.run.Feature.ID, "diagnostics": append(diagnostics, extra...),
	})
}
