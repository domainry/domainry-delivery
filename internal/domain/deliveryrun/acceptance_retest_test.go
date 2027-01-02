package deliveryrun_test

import (
	"encoding/json"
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

func TestLocalPreviewBelongsToTheReviewedBuild(t *testing.T) {
	run := completedRun(t)
	passIndependentQuality(t, &run)
	actor := delivery.Actor{ID: "acceptance-runtime", Kind: delivery.ActorSystem}
	build := run.ExecutableRevision
	ref := "local-acceptance://" + run.ID + "/" + build.BuildID
	payload := map[string]any{"git_revision": build.CodeRevision, "runtime_url": "http://127.0.0.1:4173"}
	for _, invalid := range []string{
		"local-acceptance://" + run.ID + "/previous",
		"local-acceptance://other/" + build.BuildID,
		"LOCAL-ACCEPTANCE://" + run.ID + "/previous",
		ref + "/other",
	} {
		payload["environment_ref"] = invalid
		assertCode(t, apply(&run, actor, "acceptance.environment.ready", payload), "acceptance_environment_invalid")
		if run.AcceptanceReview.EnvironmentRef != "" {
			t.Fatal("a rejected preview changed the review")
		}
	}
	payload["environment_ref"] = ref
	mustApply(t, &run, actor, "acceptance.environment.ready", payload)
	decision := map[string]any{"git_revision": build.CodeRevision, "note": "Checked in the new preview."}
	run.AcceptanceReview.EnvironmentRef = "local-acceptance://" + run.ID + "/previous"
	if hasProjectedAction(delivery.ProjectionFor(run), "acceptance.confirm", run.AcceptanceReview.ID) {
		t.Fatal("stale local preview offered for acceptance")
	}
	assertCode(t, apply(&run, human("m-business"), "acceptance.confirm", decision), "acceptance_environment_not_ready")
	mustApply(t, &run, actor, "acceptance.environment.ready", payload)
	mustApply(t, &run, human("m-business"), "acceptance.confirm", decision)
	if run.Stage != delivery.StageRelease {
		t.Fatal("current local preview did not reach release")
	}
	// Re-check the persisted preview even when the decision itself is valid.
	review := run.AcceptanceReview
	review.EnvironmentRef = "local-acceptance://" + run.ID + "/previous"
	run.Stage = delivery.DeriveStage(&run)
	if run.Stage != delivery.StageAcceptance || !hasProjectedAction(delivery.ProjectionFor(run), "acceptance.environment.ready", review.ID) {
		t.Fatal("stale preview did not require a new acceptance")
	}
	events := len(review.Events)
	payload["environment_ref"] = review.EnvironmentRef
	assertCode(t, apply(&run, actor, "acceptance.environment.ready", payload), "acceptance_environment_invalid")
	if len(review.Events) != events || review.Status != delivery.AcceptanceReviewAccepted || review.AcceptedBy != "m-business" {
		t.Fatal("an invalid recovery request retired an existing decision")
	}
	payload["environment_ref"] = ref
	mustApply(t, &run, actor, "acceptance.environment.ready", payload)
	if review.Status != delivery.AcceptanceReviewOpen || review.AcceptedBy != "" || review.EnvironmentRef != ref {
		t.Fatal("verified replacement did not reopen the decision")
	}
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
	builds := map[string]string{run.ExecutableRevision.CodeRevision: run.ExecutableRevision.BuildID}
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
		builds[rev] = run.ExecutableRevision.BuildID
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
	for _, event := range run.AcceptanceReview.Events {
		if event.BuildID == "" || event.BuildID != builds[event.GitRevision] {
			t.Fatalf("%s lost the build under review", event.Kind)
		}
	}
}

func TestTriageRequiresEvidenceFromThePreviewUnderReview(t *testing.T) {
	for _, outcome := range []string{"not_reproduced", "reproduced"} {
		t.Run(outcome, func(t *testing.T) {
			run := startAcceptance(t)
			id := reportBug(t, &run, "Approval limit")
			old := "workspace:" + run.AcceptanceReview.CandidateGitRevision + "#evidence:first.json"
			reproduce(t, &run, id)
			next := strings.Repeat("f", 40)
			repairCandidate(t, &run, next)
			readyRepair(t, &run, id, next)
			mustApply(t, &run, human("m-business"), "acceptance.bug.reopen", map[string]any{
				"bug_id": id, "note": "Please verify the approval again.",
			})
			cmd := map[string]any{"bug_id": id, "outcome": outcome, "note": "Checked the current approval."}
			if outcome == "reproduced" {
				cmd["owner"], cmd["delivery_unit_id"] = "engineer", run.DeliveryUnits[0].ID
			}
			current := "workspace:" + next + "#evidence:second.json"
			before, err := json.Marshal(run)
			if err != nil {
				t.Fatal(err)
			}
			for name, refs := range map[string][]string{
				"previous": {old}, "mixed": {old, current}, "screenshot": {"attachment://test-png"},
				"duplicate": {current, current}, "blank_path": {"workspace:" + next + "#evidence: "},
			} {
				t.Run(name, func(t *testing.T) {
					var attempt delivery.DeliveryRun
					if err := json.Unmarshal(before, &attempt); err != nil {
						t.Fatal(err)
					}
					cmd["evidence_refs"] = refs
					err := apply(&attempt, agent("qa-agent"), "acceptance.bug.triage", cmd)
					after, marshalErr := json.Marshal(attempt)
					if marshalErr != nil || string(after) != string(before) {
						t.Fatalf("invalid triage changed the review, status=%s", attempt.AcceptanceReview.Bugs[0].Status)
					}
					assertCode(t, err, "acceptance_bug_triage_invalid")
				})
			}
			cmd["evidence_refs"] = []string{current}
			mustApply(t, &run, agent("qa-agent"), "acceptance.bug.triage", cmd)
			review := run.AcceptanceReview
			last := review.Events[len(review.Events)-1]
			if last.Kind != "bug_triaged" || last.BuildID != review.CandidateBuildID || last.GitRevision != next ||
				!slices.Equal(last.EvidenceRefs, []string{current}) || review.Bugs[0].EvidenceRefs[0] != "attachment://test-png" {
				t.Fatal("the original attachment and latest QA evidence must remain distinct")
			}
		})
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
	rejectUnavailableQuality(t, &run, other, run.ExecutableRevision.CodeRevision, "pass", "quality_case_not_pending")
}
