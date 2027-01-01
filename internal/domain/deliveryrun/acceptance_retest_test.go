package deliveryrun_test

import (
	"slices"
	"strings"
	"testing"

	delivery "github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
)

func startAcceptance(t *testing.T) delivery.DeliveryRun {
	t.Helper()
	run := completedRun(t)
	passIndependentQuality(t, &run)
	readyAcceptanceEnvironment(t, &run)
	return run
}

func reportBug(t *testing.T, run *delivery.DeliveryRun, title string) string {
	t.Helper()
	mustApply(t, run, human("m-business"), "acceptance.bug.report", map[string]any{
		"git_revision": run.AcceptanceReview.CandidateGitRevision, "title": title,
		"description": "Try the reported steps", "expected": "denied", "actual": "allowed", "severity": "major",
		"evidence_refs": []string{"attachment://test-png"},
	})
	bugs := run.AcceptanceReview.Bugs
	return bugs[len(bugs)-1].ID
}

func reproduce(t *testing.T, run *delivery.DeliveryRun, bug string) {
	t.Helper()
	mustApply(t, run, agent("qa-agent"), "acceptance.bug.triage", map[string]any{
		"bug_id": bug, "outcome": "reproduced", "owner": "engineer", "delivery_unit_id": run.DeliveryUnits[0].ID,
		"note": "Reproduced on the candidate", "evidence_refs": []string{"workspace:" + run.AcceptanceReview.CandidateGitRevision + "#evidence:reproduction.json"},
	})
}

func repairCandidate(t *testing.T, run *delivery.DeliveryRun, rev string) {
	t.Helper()
	advanceUnitAtRevision(t, run, agent("engineer"), "delivery_unit.implementation.complete", "implementation", rev)
	advanceUnitAtRevision(t, run, delivery.Actor{ID: "verifier", Kind: delivery.ActorSystem}, "delivery_unit.verify", "verification", rev)
	mustApply(t, run, agent("rd-agent"), "product_revision.record", map[string]any{
		"content": run.ExecutableRevision.Content, "code_revision": rev, "model_sha256": run.ExecutableRevision.ModelSHA256,
		"evidence_ref": "workspace:" + rev + "#evidence:revision.json",
	})
}

func readyRepair(t *testing.T, run *delivery.DeliveryRun, bug, rev string) {
	t.Helper()
	passIndependentQuality(t, run)
	actor := delivery.Actor{ID: "acceptance-runtime", Kind: delivery.ActorSystem}
	if !hasProjectedAction(delivery.ProjectionFor(*run), "acceptance.bug.fix.ready", bug) {
		t.Fatal("repair unavailable after QA")
	}
	mustApply(t, run, actor, "acceptance.bug.fix.ready", map[string]any{
		"bug_id": bug, "git_revision": rev, "evidence_refs": []string{"workspace:" + rev + "#evidence:fix.json"},
	})
	if run.AcceptanceReview.RuntimeURL != "" || run.AcceptanceReview.EnvironmentRevision != "" {
		t.Fatal("repair reused previous environment")
	}
	readyAcceptanceEnvironment(t, run)
}

func TestFailedRetestReusesOneCaseAndOneRepairThroughTwoRounds(t *testing.T) {
	run := startAcceptance(t)
	n := len(run.TestCases)
	id := reportBug(t, &run, "Self approval")
	var retestID string
	for i, rev := range []string{strings.Repeat("b", 40), strings.Repeat("c", 40)} {
		reproduce(t, &run, id)
		if i == 0 {
			retestID = run.AcceptanceReview.Bugs[0].RetestCaseID
		}
		if len(run.TestCases) != n+1 || retestID == "" || run.TestCases[n].ID != retestID || len(run.DeliveryUnits[0].DevelopmentRepairItems) != 1 {
			t.Fatalf("round %d duplicated a retest or repair", i+1)
		}
		repairCandidate(t, &run, rev)
		for _, c := range run.TestCases {
			if !slices.Contains(run.ExecutableRevision.RequiredTestCaseIDs, c.ID) || !hasProjectedAction(delivery.ProjectionFor(run), "quality.record", c.ID) {
				t.Errorf("round %d omitted regression for affected case %s", i+1, c.ID)
			}
		}
		readyRepair(t, &run, id, rev)
		p := delivery.ProjectionFor(run)
		if !hasProjectedAction(p, "acceptance.bug.resolve", id) || !hasProjectedAction(p, "acceptance.bug.reopen", id) || hasProjectedAction(p, "acceptance.confirm", run.AcceptanceReview.ID) {
			t.Errorf("retest must offer both human outcomes and block confirmation: %+v", p.Workflow.AvailableActions)
		}
		if i == 0 {
			mustApply(t, &run, human("m-business"), "acceptance.bug.reopen", map[string]any{"bug_id": id, "note": "Still allowed"})
		}
	}
	mustApply(t, &run, human("m-business"), "acceptance.bug.resolve", map[string]any{"bug_id": id, "note": "Blocked on the new build"})
	if !hasProjectedAction(delivery.ProjectionFor(run), "acceptance.confirm", run.AcceptanceReview.ID) {
		t.Fatal("confirmation unavailable after retest")
	}
}

func TestEveryOutstandingRetestTracksNewCandidate(t *testing.T) {
	run := startAcceptance(t)
	first := reportBug(t, &run, "Unexpected list")
	mustApply(t, &run, agent("qa-agent"), "acceptance.bug.triage", map[string]any{
		"bug_id": first, "outcome": "not_reproduced", "note": "User to check again",
		"evidence_refs": []string{"workspace:" + run.AcceptanceReview.CandidateGitRevision + "#evidence:check.json"},
	})
	second := reportBug(t, &run, "Wrong approver")
	reproduce(t, &run, second)
	rev := strings.Repeat("f", 40)
	repairCandidate(t, &run, rev)
	readyRepair(t, &run, second, rev)
	for _, bug := range run.AcceptanceReview.Bugs {
		if bug.ReadyForRetestRevision != rev {
			t.Errorf("%s still points at old version", bug.ID)
		}
		mustApply(t, &run, human("m-business"), "acceptance.bug.resolve", map[string]any{"bug_id": bug.ID, "note": "Verified on current build"})
	}
}

func TestPreviousEnvironmentIsReadOnlyWhileCandidateChanges(t *testing.T) {
	run := startAcceptance(t)
	old := run.AcceptanceReview.CandidateGitRevision
	first := reportBug(t, &run, "Awaiting user")
	mustApply(t, &run, agent("qa-agent"), "acceptance.bug.triage", map[string]any{
		"bug_id": first, "outcome": "not_reproduced", "note": "Check again",
		"evidence_refs": []string{"workspace:" + old + "#evidence:check.json"},
	})
	second := reportBug(t, &run, "Awaiting triage")
	third := reportBug(t, &run, "Changing the release candidate")
	reproduce(t, &run, third)
	repairCandidate(t, &run, strings.Repeat("c", 40))
	passIndependentQuality(t, &run)
	if !hasProjectedAction(delivery.ProjectionFor(run), "acceptance.bug.fix.ready", third) {
		t.Fatal("expected the handoff before environment replacement")
	}
	for _, tc := range []struct {
		actor   delivery.Actor
		command string
		payload map[string]any
	}{
		{human("m-business"), "acceptance.bug.resolve", map[string]any{"bug_id": first, "note": "Old environment"}},
		{human("m-business"), "acceptance.bug.reopen", map[string]any{"bug_id": first, "note": "Old environment"}},
		{human("m-business"), "acceptance.bug.report", map[string]any{"git_revision": old, "title": "Old", "description": "Old", "expected": "Old", "actual": "Old", "severity": "minor", "evidence_refs": []string{"attachment://old"}}},
		{agent("qa-agent"), "acceptance.bug.triage", map[string]any{"bug_id": second, "outcome": "not_reproduced", "note": "Old", "evidence_refs": []string{"workspace:" + old + "#evidence:old.json"}}},
	} {
		if err := apply(&run, tc.actor, tc.command, tc.payload); err == nil {
			t.Errorf("%s modified a stale environment", tc.command)
		}
	}
}

func TestBusinessRepairPreservesUnrelatedPassingScenarios(t *testing.T) {
	run := completedRun(t)
	// Represent a previously verified case owned by another feature.
	const other = "outside-scope"
	run.TestCases = append(run.TestCases, delivery.TestCase{ID: other, Title: "Other workflow", FeatureID: "another-feature", Expected: "Unchanged", Revision: 1})
	run.ExecutableRevision.RequiredTestCaseIDs = append(run.ExecutableRevision.RequiredTestCaseIDs, other)
	passIndependentQuality(t, &run)
	readyAcceptanceEnvironment(t, &run)
	bug := reportBug(t, &run, "Wrong total")
	reproduce(t, &run, bug)
	repairCandidate(t, &run, strings.Repeat("e", 40))
	if slices.Contains(run.ExecutableRevision.RequiredTestCaseIDs, other) || hasProjectedAction(delivery.ProjectionFor(run), "quality.record", other) {
		t.Fatal("repair expanded beyond the affected feature")
	}
}
