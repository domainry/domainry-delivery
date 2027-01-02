package deliveryrun_test

import (
	"encoding/json"
	"strings"
	"testing"

	delivery "github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
)

func qualityPayload(id, revision, result string) map[string]any {
	p := map[string]any{
		"test_case_id": id, "git_revision": revision, "result": result, "note": "Checked the scenario.",
		"evidence_refs": []string{"workspace:" + revision + "#evidence:quality.json"},
	}
	if result == "fail" {
		p["failure_owner"] = "engineer"
	}
	return p
}

func rejectUnavailableQuality(t *testing.T, run *delivery.DeliveryRun, id, revision, result, code string) {
	t.Helper()
	if hasProjectedAction(delivery.ProjectionFor(*run), "quality.record", id) {
		t.Fatal("unavailable case was advertised")
	}
	before, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	err = apply(run, agent("qa-agent"), "quality.record", qualityPayload(id, revision, result))
	after, marshalErr := json.Marshal(run)
	if marshalErr != nil || string(before) != string(after) {
		t.Errorf("unavailable command mutated delivery: stage=%s, observations=%d, active unit=%q", run.Stage, len(run.QualityRuns), run.ActiveDeliveryUnitID)
	}
	assertCode(t, err, code)
}

func TestQualityCannotReplacePassDuringBusinessReview(t *testing.T) {
	for _, result := range []string{"pass", "fail", "blocked"} {
		t.Run(result, func(t *testing.T) {
			run := startAcceptance(t)
			rejectUnavailableQuality(t, &run, run.TestCases[0].ID, run.ExecutableRevision.CodeRevision, result, "quality_case_not_pending")
		})
	}
}

func TestQualityRechecksEveryRequiredCaseOnReturningSource(t *testing.T) {
	run := startAcceptance(t)
	original := run.ExecutableRevision.CodeRevision
	other := strings.Repeat("b", 40)
	id := reportBug(t, &run, "Check approval limit")
	reproduce(t, &run, id)
	repairCandidate(t, &run, other)
	readyRepair(t, &run, id, other)
	mustApply(t, &run, human("m-business"), "acceptance.bug.reopen", map[string]any{
		"bug_id": id, "note": "The original path still needs review.",
	})
	reproduce(t, &run, id)
	repairCandidate(t, &run, original)
	before := len(run.QualityRuns)
	for _, test := range run.TestCases {
		if !hasProjectedAction(delivery.ProjectionFor(run), "quality.record", test.ID) {
			t.Errorf("returning source reused a previous QA pass for %s", test.ID)
		}
	}
	readyRepair(t, &run, id, original)
	if len(run.QualityRuns)-before != len(run.TestCases) {
		t.Fatalf("got %d fresh tests for %d required cases", len(run.QualityRuns)-before, len(run.TestCases))
	}
}

func TestReturningSourceCannotReuseOpenReviewAfterFailedIntermediateBuild(t *testing.T) {
	run := startAcceptance(t)
	original := run.ExecutableRevision.CodeRevision
	first := run.AcceptanceReview.CandidateBuildID
	id := reportBug(t, &run, "Check approval limit")
	reproduce(t, &run, id)
	other := strings.Repeat("b", 40)
	repairCandidate(t, &run, other)
	mustApply(t, &run, agent("qa-agent"), "quality.record", qualityPayload(run.TestCases[0].ID, other, "fail"))
	repairCandidate(t, &run, original)
	passIndependentQuality(t, &run)

	review := run.AcceptanceReview
	if review.CandidateBuildID != first || run.ExecutableRevision.BuildID == first || review.CandidateGitRevision != original {
		t.Fatal("the original review must stay separate until the repaired build is handed off")
	}
	for _, action := range delivery.ProjectionFor(run).Workflow.AvailableActions {
		if strings.HasPrefix(action.Command, "acceptance.") && action.Command != "acceptance.bug.fix.ready" {
			t.Errorf("stale preview advertised %s", action.Command)
		}
	}
	actor := delivery.Actor{ID: "acceptance-runtime", Kind: delivery.ActorSystem}
	assertCode(t, apply(&run, actor, "acceptance.environment.ready", map[string]any{
		"git_revision": original, "environment_ref": review.EnvironmentRef, "runtime_url": review.RuntimeURL,
	}), "acceptance_environment_revision_stale")

	readyRepair(t, &run, id, original)
	mustApply(t, &run, human("m-business"), "acceptance.bug.resolve", map[string]any{"bug_id": id, "note": "Retested the new build"})
	mustApply(t, &run, human("m-business"), "acceptance.confirm", map[string]any{"git_revision": original, "note": "Checked the repaired workflow"})
	if run.AcceptanceReview.CandidateBuildID != run.ExecutableRevision.BuildID || run.AcceptanceReview.Status != delivery.AcceptanceReviewAccepted {
		t.Fatal("retest and confirmation did not bind to the new registration")
	}
}

func TestQualityRequiresTheNewExecutableAfterRepair(t *testing.T) {
	run := startAcceptance(t)
	reproduce(t, &run, reportBug(t, &run, "Approval"))
	rev := strings.Repeat("b", 40)
	advanceUnitAtRevision(t, &run, agent("engineer"), "delivery_unit.implementation.complete", "implementation", rev)
	advanceUnitAtRevision(t, &run, delivery.Actor{ID: "verifier", Kind: delivery.ActorSystem}, "delivery_unit.verify", "verification", rev)
	if !hasProjectedAction(delivery.ProjectionFor(run), "product_revision.record", "") {
		t.Fatal("expected to record the new executable before running QA")
	}
	rejectUnavailableQuality(t, &run, run.TestCases[0].ID, rev, "pass", "quality_revision_conflict")
}

func TestBlockedQualityCanResumeAndHistoricalFailureIsFinal(t *testing.T) {
	run := completedRun(t)
	id, rev := run.TestCases[0].ID, run.ExecutableRevision.CodeRevision
	mustApply(t, &run, agent("qa-agent"), "quality.record", qualityPayload(id, rev, "blocked"))
	if !hasProjectedAction(delivery.ProjectionFor(run), "quality.record", id) {
		t.Fatal("blocked work must remain available")
	}
	passIndependentQuality(t, &run)
	if len(run.QualityRuns) != len(run.TestCases)+1 || run.QualityRuns[0].Result != delivery.ResultBlocked || run.Stage != delivery.StageAcceptance {
		t.Fatal("lost the blocked attempt or did not progress after retry")
	}

	run = completedRun(t)
	run.Mode = delivery.DeliveryModeExistingSourceVerification
	run.SourceRef = "workspace:" + rev + "#evidence:source.json"
	mustApply(t, &run, agent("qa-agent"), "quality.record", qualityPayload(id, rev, "fail"))
	rejectUnavailableQuality(t, &run, id, rev, "pass", "quality_case_not_pending")
}

func startQualityRepair(t *testing.T, kind string) delivery.DeliveryRun {
	t.Helper()
	if kind == "acceptance_bug" {
		run := startAcceptance(t)
		reproduce(t, &run, reportBug(t, &run, "Incorrect approval"))
		return run
	}
	run := completedRun(t)
	mustApply(t, &run, agent("qa-agent"), "quality.record", qualityPayload(run.TestCases[0].ID, run.ExecutableRevision.CodeRevision, "fail"))
	return run
}

func TestQualityRepairNeedsChangedSourceAndMatchingEvidence(t *testing.T) {
	for _, kind := range []string{"quality_case", "acceptance_bug"} {
		for _, fault := range []string{"unchanged", "old-proof"} {
			t.Run(kind+"/"+fault, func(t *testing.T) {
				run := startQualityRepair(t, kind)
				original := run.ExecutableRevision.CodeRevision
				rev := strings.Repeat("d", 40)
				if fault == "unchanged" {
					rev = original
				}
				err := apply(&run, agent("engineer"), "delivery_unit.implementation.complete", map[string]any{
					"delivery_unit_id": run.ActiveDeliveryUnitID, "phase": "implementation", "git_revision": rev,
					"summary": "Repaired", "evidence_refs": []string{"workspace:" + original + "#evidence:repair.json"},
				})
				assertCode(t, err, "quality_repair_revision_invalid")
				unit := run.DeliveryUnits[0]
				if unit.Phase != delivery.DeliveryUnitImplementation || len(unit.DevelopmentRepairItems[0].Evidence) != 0 {
					t.Fatal("invalid repair changed the task")
				}
			})
		}
	}
}

func TestRejectedQualityRepairKeepsOriginUntilVerified(t *testing.T) {
	for _, kind := range []string{"quality_case", "acceptance_bug"} {
		t.Run(kind, func(t *testing.T) {
			run := startQualityRepair(t, kind)
			id := run.DeliveryUnits[0].DevelopmentRepairItems[0].ID
			revisions := []string{strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)}
			for i, revision := range revisions[:2] {
				advanceUnitAtRevision(t, &run, agent("engineer"), "delivery_unit.implementation.complete", "implementation", revision)
				reportGap(t, &run, "engineer", "verification", revision)
				items := run.DeliveryUnits[0].DevelopmentRepairItems
				if len(items) != 2 || items[0].Status == delivery.DevelopmentTodoCompleted || len(items[0].Evidence) != i+1 {
					t.Fatal("the original repair was dropped or duplicated after verification failed")
				}
			}
			repairCandidate(t, &run, revisions[2])
			item := run.DeliveryUnits[0].DevelopmentRepairItems[0]
			if item.ID != id || item.SourceKind != kind || item.Status != delivery.DevelopmentTodoCompleted || len(item.Evidence) != len(revisions) {
				t.Fatal("the original repair did not reach the verified revision")
			}
			for i, rev := range revisions {
				if item.Evidence[i].GitRevision != rev {
					t.Fatal("evidence history lost the source revision")
				}
			}
			if kind == "acceptance_bug" {
				readyRepair(t, &run, run.AcceptanceReview.Bugs[0].ID, revisions[2])
			} else {
				passIndependentQuality(t, &run)
			}
		})
	}
}
