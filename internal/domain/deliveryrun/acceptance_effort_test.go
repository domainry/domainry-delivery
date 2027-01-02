package deliveryrun_test

import (
	"reflect"
	"testing"

	delivery "github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
)

func TestReleaseRequiresPreviewAndDecisionForThisBuild(t *testing.T) {
	run := startAcceptance(t)
	build := run.ExecutableRevision
	mustApply(t, &run, human("m-business"), "acceptance.confirm", map[string]any{
		"git_revision": build.CodeRevision, "note": "Checked both routes.",
	})
	events := run.AcceptanceReview.Events
	if delivery.DeriveStage(&run) != delivery.StageRelease || len(events) < 2 {
		t.Fatal("expected an accepted preview")
	}
	for i, kind := range []string{"acceptance_environment_ready", "acceptance_confirmed"} {
		event := &events[len(events)-2+i]
		matches := 0
		for _, activity := range run.Activity {
			if activity.ID == event.ID && activity.Kind == kind && activity.Detail == event.Note {
				matches++
			}
		}
		if event.BuildID != build.BuildID || event.ID == "" || matches != 1 {
			t.Fatalf("%s is not linked to the reviewed build and activity", kind)
		}
		for _, wrong := range []string{"", "another-build-of-the-same-source"} {
			event.BuildID = wrong
			if delivery.DeriveStage(&run) != delivery.StageAcceptance {
				t.Fatalf("%s from %q released this build", kind, wrong)
			}
		}
		event.BuildID = build.BuildID
	}
}

func TestAcceptanceEffortBelongsToOneConfirmation(t *testing.T) {
	run := startAcceptance(t)
	review := run.AcceptanceReview
	before := len(review.Events)
	payload := map[string]any{"git_revision": review.CandidateGitRevision, "note": "Checked both routes."}
	for _, invalid := range []map[string]any{
		{}, {"business_minutes": nil}, {"business_minutes": -1}, {"engineer_interventions": 0.5},
		{"engineer_minutes": 1 << 32}, {"ai_repair_minutes": "2"}, {"extra": 5},
	} {
		payload["effort"] = invalid
		if err := apply(&run, human("m-business"), "acceptance.confirm", payload); err == nil {
			t.Fatalf("accepted invalid effort %v", invalid)
		}
	}
	payload["effort"] = map[string]any{"business_minutes": 12, "ai_repair_minutes": 0, "engineer_interventions": 1}
	payload["git_revision"] = "other"
	assertCode(t, apply(&run, human("m-business"), "acceptance.confirm", payload), "acceptance_not_confirmable")
	payload["git_revision"] = review.CandidateGitRevision
	if err := apply(&run, agent("qa-agent"), "acceptance.confirm", payload); err == nil {
		t.Fatal("QA supplied a business decision")
	}
	if len(run.AcceptanceReview.Events) != before || run.AcceptanceReview.Status != delivery.AcceptanceReviewOpen {
		t.Fatal("rejected reports changed the review")
	}
	mustApply(t, &run, human("m-business"), "acceptance.confirm", payload)
	review = run.AcceptanceReview
	got := review.Events[before]
	want := &delivery.AcceptanceEffort{
		BusinessMinutes: new(uint32(12)), AIRepairMinutes: new(uint32(0)), EngineerInterventions: new(uint32(1)),
	}
	if got.Kind != "acceptance_confirmed" || got.GitRevision != review.CandidateGitRevision || got.ActorID != review.AcceptedBy ||
		!got.OccurredAt.Equal(*review.AcceptedAt) || !reflect.DeepEqual(got.Effort, want) {
		t.Fatalf("wrong confirmation: %+v", got)
	}
	for _, event := range review.Events[:before] {
		if event.Effort != nil {
			t.Fatal("previous event acquired this confirmation's effort")
		}
	}
}
