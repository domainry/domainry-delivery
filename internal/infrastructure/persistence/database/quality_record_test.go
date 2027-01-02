package database

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
	"github.com/domainry/domainry-delivery/internal/domain/product"
	httpapi "github.com/domainry/domainry-delivery/internal/transport/http"
	"github.com/domainry/domainry-delivery/internal/utcjson"
)

// Exercise the real command and persistence path with an intermediate
// implementation that never becomes an executable or receives a QA result.
func (f deliveryFixture) rejectRepairAtVerification(origin, revision string) {
	f.dispatch("attempt-"+origin, domain.Actor{ID: "engineer", Kind: domain.ActorAgent}, "delivery_unit.implementation.complete", map[string]any{
		"delivery_unit_id": f.run.ActiveDeliveryUnitID, "phase": "implementation", "git_revision": revision,
		"summary": "Initial repair", "evidence_refs": []string{"workspace:" + revision + "#evidence:implementation.json"},
	})
	f.dispatch("reject-"+origin, domain.Actor{ID: "runner", Kind: domain.ActorSystem}, "delivery_unit.gap.report", map[string]any{
		"delivery_unit_id": f.run.ActiveDeliveryUnitID, "phase": "verification", "git_revision": revision,
		"summary": "Verification failed", "evidence_refs": []string{"workspace:" + revision + "#evidence:verification.json"},
		"failure_owner": "engineer", "diagnostics": []map[string]string{{
			"code": "verification_failed", "severity": "error", "path": "backend/model.json",
			"message": "Test model mismatch", "owner": "engineer", "category": "model",
		}},
	})
}

func TestQualityReceiptReplayCannotChangeClosedCases(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	service := application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store})
	fixture := prepareDelivery(t, store, service, "procurement", []product.FeatureAcceptanceScenario{
		{ID: "T1-P1", Title: "Draft", Given: []string{"Buyer"}, When: "Save", Then: []string{"One draft"}},
		{ID: "T2-N1", Title: "Approval", Given: []string{"Applicant"}, When: "Approve own request", Then: []string{"Denied"}},
	})
	fixture.implement(verifiedGitRevision)
	run := fixture.run
	handler := httpapi.New(service, "quality-test")
	path := "/api/v1/tenants/" + run.TenantID + "/delivery-runs/" + run.ID + "/commands"
	ctx := application.WithTrustedPrincipal(t.Context(), run.TenantID,
		domain.Actor{Kind: domain.ActorAgent, ID: "qa-agent"}, application.PermissionDeliveryRunWrite)
	post := func(client string, revision uint64, index int, result string, status int) []byte {
		t.Helper()
		payload := map[string]any{
			"git_revision": verifiedGitRevision, "test_case_id": run.TestCases[index].ID, "result": result, "note": "Checked.",
			"evidence_refs": []string{"workspace:" + verifiedGitRevision + "#evidence:qa.json"},
		}
		if result == "fail" {
			payload["failure_owner"] = "engineer"
		}
		raw, err := json.Marshal(map[string]any{
			"client_id": client, "expected_revision": revision, "type": "quality.record", "payload": payload,
		})
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(raw)))
		if response.Code != status {
			t.Fatalf("%s: HTTP %d, want %d", client, response.Code, status)
		}
		if status == http.StatusBadRequest && !bytes.Contains(response.Body.Bytes(), []byte(`"code":"delivery.quality_case_not_pending"`)) {
			t.Fatalf("expected a closed case diagnostic: %s", response.Body)
		}
		return response.Body.Bytes()
	}
	read := func() deliveryrun.DeliveryRun {
		t.Helper()
		saved, err := loadRunState(t.Context(), store.db, store.renderer, run.TenantID, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	first := post("draft", run.Revision, 0, "pass", http.StatusOK)
	var original deliveryrun.Projection
	if err := utcjson.Unmarshal(first, &original); err != nil || len(original.QualityRuns) != 1 || original.Stage != deliveryrun.StageTesting {
		t.Fatalf("expected the second case to remain open: %v", err)
	}
	post("duplicate-draft", original.Revision, 0, "pass", http.StatusBadRequest)
	post("approval", original.Revision, 1, "pass", http.StatusOK)
	reviewing := read()
	if len(reviewing.QualityRuns) != 2 || reviewing.Stage != deliveryrun.StageAcceptance || reviewing.Revision != run.Revision+2 {
		t.Fatal("expected two saved cases and an open business review")
	}
	// The old request still has a valid immutable receipt. A new command at
	// the latest revision cannot append another result or start a repair.
	if !bytes.Equal(first, post("draft", run.Revision, 0, "pass", http.StatusOK)) {
		t.Fatal("a replay did not return the original response")
	}
	post("late-failure", reviewing.Revision, 1, "fail", http.StatusBadRequest)
	post("late-block", reviewing.Revision, 1, "blocked", http.StatusBadRequest)
	if !reflect.DeepEqual(reviewing, read()) {
		t.Fatal("rejected commands or receipt replay changed the saved run")
	}
}
