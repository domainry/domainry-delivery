package database

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	deliverysdk "github.com/domainry/domainry-delivery-sdk"
	contract "github.com/domainry/domainry-delivery-sdk/contract"
	"github.com/domainry/domainry-delivery-sdk/remote"
	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
	"github.com/domainry/domainry-delivery/internal/utcjson"
)

// Commands are sent with separate test identities. The human client uses the
// released SDK. Never turn a passing QA record into an acceptance decision.
func exerciseBusinessReview(t *testing.T, dir, base string, store *Store, fixture deliveryFixture, submit func(string, string, string, bool), verified, rev string) {
	t.Helper()
	run := fixture.run
	deck := strings.HasPrefix(rev, "workspace-")
	initial := len(run.QualityRuns)
	client, err := remote.Open(t.Context(), remote.Config{BaseURL: base, RuntimeID: "qa-test"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close(context.WithoutCancel(t.Context()))
	business := deliverysdk.WithAccessToken(t.Context(), "test-only-business")
	qa := deliverysdk.WithAccessToken(t.Context(), "test-only-qa")
	runtime := domain.Actor{ID: "acceptance-runtime", Kind: domain.ActorSystem}
	ready := func(rev string) {
		fixture.dispatch("ready-"+rev, runtime, "acceptance.environment.ready", map[string]any{
			"git_revision": rev, "environment_ref": "acceptance://" + run.ID + "/" + rev, "runtime_url": base,
		})
	}
	dispatch := func(ctx context.Context, key string, payload contract.CommandPayload, wantSuccess bool) {
		t.Helper()
		p, err := client.GetDeliveryRun(ctx, run.TenantID, run.ID)
		if err != nil || p.Revision != run.Revision {
			t.Fatalf("projection: %v", err)
		}
		cmd, err := contract.NewCommand(key, p.Revision, payload)
		if err != nil {
			t.Fatal(err)
		}
		result, err := client.DispatchDeliveryRun(ctx, run.TenantID, run.ID, cmd)
		if (err == nil) != wantSuccess {
			t.Fatalf("command %s: success=%t, err=%v", cmd.Type, wantSuccess, err)
		}
		saved, err := loadRunState(t.Context(), store.db, store.renderer, run.TenantID, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if wantSuccess && (result.Revision != saved.Revision || saved.Revision <= p.Revision) || !wantSuccess && saved.Revision != p.Revision {
			t.Fatalf("unexpected persisted revision for %s", key)
		}
		*run = saved
	}
	confirm := func(candidate string, expectedQA int) {
		t.Helper()
		confirmation := contract.AcceptanceConfirmPayload{GitRevision: candidate, Note: "Synthetic decision from the isolated test business account"}
		dispatch(qa, "agent-confirm", confirmation, false)
		dispatch(business, "business-confirm", confirmation, true)
		if run.Stage != deliveryrun.StageRelease || run.AcceptanceReview.AcceptedBy != "m-business" || len(run.QualityRuns) != expectedQA {
			t.Fatal("incomplete persisted business acceptance")
		}
		out, err := utcjson.Marshal([]deliveryrun.Projection{deliveryrun.ProjectionFor(*run)})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "test-accepted.json"), out, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ready(verified)
	if rev == "" {
		// QA found and repaired the problem before the first business review.
		// The original candidate and the QA actor must still be rejected.
		if initial != 7 || run.QualityRuns[0].Result != deliveryrun.ResultFail {
			t.Fatal("missing original failure")
		}
		dispatch(business, "wrong-build", contract.AcceptanceConfirmPayload{
			GitRevision: run.QualityRuns[0].GitRevision, Note: "Stale decision",
		}, false)
		confirm(verified, initial)
		t.Log("test business account confirmed the repaired candidate after rejecting the old build and QA actor")
		return
	}
	// Small PNG fixture for transport and attachment scoping, not a real
	// customer screenshot. Report and remediation are intentionally injected.
	var screenshot bytes.Buffer
	if err := png.Encode(&screenshot, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	upload, err := client.UploadAcceptanceAttachment(business, run.TenantID, run.ID, contract.AcceptanceAttachmentUpload{
		ClientID: "test-business-shot", DeviceID: "test-business", Filename: "approval.png", Data: screenshot.Bytes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	description, actual := "申请人切换为采购经理，尝试审批自己的单据", "测试注入的审批异常"
	if deck {
		description, actual = "申请人兼任采购经理后审批自己提交的 9000.01 元订单", "已通过，审批记录增加到两条"
	}
	dispatch(business, "report-self", contract.AcceptanceBugReportPayload{
		GitRevision: verified, Title: "本人审批复验", Description: description,
		Expected: "拒绝审批并保留原状态", Actual: actual, Severity: "major", EvidenceRefs: []string{"attachment://" + upload.ID},
	}, true)
	bug := run.AcceptanceReview.Bugs[0].ID
	dispatch(business, "premature", contract.AcceptanceConfirmPayload{GitRevision: verified, Note: "Should be rejected"}, false)
	dispatch(qa, "reproduce", contract.AcceptanceBugTriagePayload{
		BugID: bug, Outcome: "reproduced", Owner: "engineer", DeliveryUnitID: run.Feature.ID, Note: "Test reproduction",
		EvidenceRefs: []string{"workspace:" + verified + "#evidence:reproduction.json"},
	}, true)
	fixture.implement(rev)
	if deck {
		selectPlaneQATarget(t, dir, base, run.TenantID, run.ID, "too-early", false,
			"-retest-case", run.AcceptanceReview.Bugs[0].RetestCaseID, "-scenario", "T2-N1", "-test", "TestProcurementRetestLargeOrder")
		collectSelectedProject(t, dir, base, run.TenantID, run.ID, "repair", "product")
	}
	submit("repair", rev, "pending_retest", false)
	if run.Stage != deliveryrun.StageTesting || len(run.TestCases) != 7 || len(run.QualityRuns) != initial+6 || run.AcceptanceReview.Bugs[0].Status != deliveryrun.AcceptanceBugFixing {
		t.Fatal("the six frozen QA results cannot approve a new bug")
	}
	verifyPlaneRelease(t, dir, base, *run, rev, "pending_retest", false)
	extra := run.AcceptanceReview.Bugs[0].RetestCaseID
	if extra == "" || extra != run.TestCases[6].ID {
		t.Fatal("unbound dynamic retest")
	}
	if deck {
		selection := []string{"-retest-case", extra, "-scenario", "T2-N1", "-test", "TestProcurementRetestLargeOrder"}
		collectSelectedProject(t, dir, base, run.TenantID, run.ID, "retest", "product", selection...)
		submit("retest", rev, "qa_recorded", true)
		saved := run.Revision
		submit("retest", rev, "qa_recorded", true)
		if run.Revision != saved {
			t.Fatal("a retry duplicated the retest")
		}
		selectPlaneQATarget(t, dir, base, run.TenantID, run.ID, "already-complete", false, selection...)
	} else {
		// A separate invocation of the Runtime approval entry point exercises the
		// reported behavior. Its evidence is distinct from the six-case capture.
		raw, err := os.ReadFile(filepath.Join(dir, "retest", "T2-N1.json"))
		if err != nil {
			t.Fatal(err)
		}
		var observed struct {
			Direct    string `json:"direct_error"`
			Self      string `json:"self_error"`
			Status    string `json:"status"`
			Revision  int    `json:"revision"`
			Decisions int    `json:"decision_count"`
		}
		if json.Unmarshal(raw, &observed) != nil || observed.Direct != "backend.action.permission_denied" || observed.Self != "purchase.self_approval" || observed.Status != "pending_manager" || observed.Revision != 2 || observed.Decisions != 1 {
			t.Fatal("the separate approval retest did not match the report")
		}
		dispatch(qa, "retest", contract.QualityRecordPayload{
			TestCaseID: extra, GitRevision: rev, Result: contract.ResultPass, Note: "Both attempts denied with one original decision",
			EvidenceRefs: []string{"workspace:" + rev + "#evidence:retest/T2-N1.json", "workspace:" + rev + "#evidence:retest/trace.jsonl"},
		}, true)
	}
	if len(run.QualityRuns) != initial+7 || run.QualityRuns[initial+6].TestCaseID != extra ||
		run.QualityRuns[initial+6].Result != deliveryrun.ResultPass || run.AcceptanceReview.AcceptedBy != "" {
		t.Fatal("independent QA must record only the extra case and stop before human confirmation")
	}
	proof := run.QualityRuns[initial+6].EvidenceRefs
	fixture.dispatch("fix-ready", runtime, "acceptance.bug.fix.ready", map[string]any{
		"bug_id": bug, "git_revision": rev, "evidence_refs": proof,
	})
	resolution := contract.AcceptanceBugResolutionPayload{BugID: bug, Note: "申请人换成经理角色后，审批仍被拒绝。单据状态未变，流水仍为一条。"}
	dispatch(business, "old-environment", resolution, false)
	ready(rev)
	reopen := contract.AcceptanceBugReopenPayload{BugID: bug, Note: "经理兼任申请人时仍需复核审批流水"}
	dispatch(qa, "agent-reopen", reopen, false)
	dispatch(business, "failed-retest", reopen, true)
	dispatch(business, "before-recheck", resolution, false)
	dispatch(qa, "recheck", contract.AcceptanceBugTriagePayload{
		BugID: bug, Outcome: "not_reproduced", Note: "复核后仍只有原审批流水一条",
		EvidenceRefs: proof,
	}, true)
	dispatch(qa, "agent-resolve", resolution, false)
	dispatch(business, "resolve", resolution, true)
	confirm(rev, initial+7)
	if run.AcceptanceReview.Bugs[0].Status != deliveryrun.AcceptanceBugResolved {
		t.Fatal("incomplete persisted business retest")
	}
	t.Log("1 simulated business return, 6 fresh checks, 1 independent approval retest, business reopen, QA recheck and test business decision persisted")
}
