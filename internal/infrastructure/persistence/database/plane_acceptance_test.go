package database

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
	"github.com/domainry/domainry-delivery/internal/domain/product"
	"github.com/domainry/domainry-delivery/internal/testfixture"
	httpapi "github.com/domainry/domainry-delivery/internal/transport/http"
	"github.com/domainry/domainry-delivery/internal/utcjson"
)

// Exercise real command handling and SQLite persistence with synthetic QA
// observations. Plane can consume the same projections without importing
// Delivery internals or connecting to an operator's development database.
func TestBusinessAcceptanceProjections(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	service := application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store})
	var projections []deliveryrun.Projection
	for _, scenario := range []struct {
		feature string
		ids     []string
	}{
		{"procurement", []string{"T3-P1", "T3-N1", "T4-P1", "T4-N1", "T5-P1", "T5-N1"}},
		{"work_order", []string{"T7-P1", "T7-N1"}},
	} {
		proj := recordAcceptanceProjection(t, store, service, scenario.feature, scenario.ids)
		projections = append(projections, proj)
	}
	if path := os.Getenv("DOMAINRY_TEST_DELIVERY_PROJECTIONS"); path != "" {
		data, err := utcjson.Marshal(projections)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(data); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

type deliveryFixture struct {
	run       *deliveryrun.DeliveryRun
	models    map[string]string
	implement func(string)
	dispatch  func(string, domain.Actor, string, any)
}

func prepareDelivery(t *testing.T, store *Store, service *application.Service, feature string, scenarios []product.FeatureAcceptanceScenario) deliveryFixture {
	t.Helper()
	now := time.Now().UTC()
	base := testfixture.DemoProduct(now)
	base.ID = "product-" + feature
	base.Code = strings.ToUpper(feature)
	base.Features = base.Features[:1]
	base.Features[0].ID = feature
	spec := &base.Features[0].Revisions[0].Specification
	spec.Acceptance = scenarios
	seedProduct(t, store, base)
	original := base.Revisions[0]
	return startConfirmedDelivery(t, service, base, feature, product.ProductRevisionContent{
		Story: original.Story, Definition: original.Definition, Decisions: original.Decisions,
	})
}

func startConfirmedDelivery(t *testing.T, service *application.Service, base product.Product, feature string, content product.ProductRevisionContent) deliveryFixture {
	t.Helper()
	ctx := t.Context()
	rd := domain.Actor{ID: "rd-agent", Kind: domain.ActorAgent}
	payload, err := json.Marshal(map[string]any{
		"feature_id": feature, "feature_revision": 1, "name": "Run " + feature, "code": "RUN-" + base.Code,
		"goal": "Exercise QA and business confirmation", "members": testfixture.DemoDeliveryRun(time.Now().UTC()).Members,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, run, err := service.StartDelivery(application.WithTrustedPrincipal(ctx, base.TenantID, rd, application.PermissionProductWrite), base.TenantID, base.ID, "run-"+feature, domain.Command{
		ClientID: "start-" + feature, ExpectedRevision: base.Revision, Actor: rd, Type: "feature.delivery.start", Payload: payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	return exerciseStartedDelivery(t, service, run, content)
}

func exerciseStartedDelivery(t *testing.T, service *application.Service, run deliveryrun.DeliveryRun, content product.ProductRevisionContent) deliveryFixture {
	t.Helper()
	ctx, feature := t.Context(), run.Feature.ID
	dispatch := func(suffix string, actor domain.Actor, command string, payload any) {
		t.Helper()
		run = dispatchRunCommand(t, ctx, service, run, feature+"-"+suffix, actor, command, payload)
	}
	models := make(map[string]string)
	implement := func(rev string) {
		t.Helper()
		// A fresh implementation may restore source used in an earlier round.
		attempt := strconv.FormatUint(run.Revision, 10) + "-" + rev
		model := strings.Repeat("d", 64)
		if strings.HasPrefix(rev, "workspace-") {
			model = models[rev]
			if len(model) != 64 {
				t.Fatal("missing checked Deck model for the selected revision")
			}
		}
		for _, phase := range []struct {
			name, command string
			actor         domain.Actor
		}{
			{"implementation", "delivery_unit.implementation.complete", domain.Actor{ID: "engineer", Kind: domain.ActorAgent}},
			{"verification", "delivery_unit.verify", domain.Actor{ID: "runner", Kind: domain.ActorSystem}},
		} {
			input := map[string]any{
				"delivery_unit_id": feature, "phase": phase.name, "git_revision": rev, "summary": "Test delivery completed",
				"evidence_refs": []string{"workspace:" + rev + "#evidence:" + phase.name + ".json"},
			}
			if guide := storeBackendGuideEvidence(run, phase.actor, phase.command, rev); guide != nil {
				guide["model_sha256"] = model
				input["backend_guide"] = guide
			}
			dispatch(phase.name+attempt, phase.actor, phase.command, input)
		}
		dispatch("record-"+attempt, domain.Actor{ID: "rd-agent", Kind: domain.ActorAgent}, "product_revision.record", map[string]any{
			"content":      content,
			"evidence_ref": "workspace:" + rev + "#evidence:product.json", "code_revision": rev, "model_sha256": model,
		})
	}
	return deliveryFixture{run: &run, models: models, implement: implement, dispatch: dispatch}
}

func TestReturningBuildRechecksSQLiteHistory(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	service := application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store})
	f := prepareDelivery(t, store, service, "procurement", []product.FeatureAcceptanceScenario{
		{ID: "T1", Title: "Create order", Given: []string{"Buyer"}, When: "Submit", Then: []string{"Created once"}},
		{ID: "T2", Title: "Approval", Given: []string{"Buyer"}, When: "Self approve", Then: []string{"Denied"}},
	})
	qa := domain.Actor{ID: "qa-agent", Kind: domain.ActorAgent}
	check := func(index int, result string) {
		t.Helper()
		build := f.run.ExecutableRevision
		id := f.run.TestCases[index].ID
		payload := map[string]any{
			"test_case_id": id, "git_revision": build.CodeRevision, "result": result,
			"note": "Check " + id, "evidence_refs": []string{"workspace:" + build.CodeRevision + "#evidence:" + id + ".json"},
		}
		if result == "fail" {
			payload["failure_owner"] = "engineer"
		}
		f.dispatch(build.BuildID+"-"+id, qa, "quality.record", payload)
	}
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	f.implement(a)
	check(0, "pass")
	check(1, "fail")
	f.implement(b)
	check(1, "fail")
	f.implement(a)
	if f.run.Stage != deliveryrun.StageTesting || f.run.ExecutableRevision.BuildID == f.run.QualityRuns[0].BuildID {
		t.Fatal("the new executable inherited its original build")
	}
	check(1, "pass")
	if f.run.Stage != deliveryrun.StageTesting || f.run.AcceptanceReview != nil {
		t.Fatal("a pass on the first build opened acceptance for the third")
	}
	check(0, "pass")
	saved, err := loadRunState(t.Context(), store.db, store.renderer, f.run.TenantID, f.run.ID)
	if err != nil || saved.Stage != deliveryrun.StageAcceptance || saved.AcceptanceReview == nil ||
		saved.AcceptanceReview.CandidateBuildID != saved.ExecutableRevision.BuildID || len(saved.QualityRuns) != 5 {
		t.Fatalf("wrong review or missing QA history after reopening SQLite: %v", err)
	}
	build := saved.ExecutableRevision.BuildID
	for i, q := range saved.QualityRuns {
		if q.BuildID == "" || (q.BuildID == build) != (i >= 3) {
			t.Fatalf("misattributed persisted QA row %d", i)
		}
	}
	if dst := os.Getenv("DOMAINRY_TEST_RETURNING_BUILD"); dst != "" {
		raw, err := utcjson.Marshal(deliveryrun.ProjectionFor(saved))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func recordAcceptanceProjection(t *testing.T, store *Store, service *application.Service, feature string, ids []string) deliveryrun.Projection {
	t.Helper()
	ctx := t.Context()
	var scenarios []product.FeatureAcceptanceScenario
	for _, id := range ids {
		scenarios = append(scenarios, product.FeatureAcceptanceScenario{
			ID: id, Title: "Exercise " + id, Given: []string{"A test tenant"}, When: "Execute " + id, Then: []string{"Observe persisted state for " + id},
		})
	}
	fixture := prepareDelivery(t, store, service, feature, scenarios)
	run, implement, dispatch := fixture.run, fixture.implement, fixture.dispatch
	qa := domain.Actor{ID: "qa-agent", Kind: domain.ActorAgent}
	expectedRuns := len(ids)
	var failedID string
	for index, id := range ids {
		if id != "T4-N1" {
			continue
		}
		old := strings.Repeat("b", 40)
		implement(old)
		dispatch("failure", qa, "quality.record", map[string]any{
			"test_case_id": run.TestCases[index].ID, "git_revision": old, "result": "fail", "failure_owner": "engineer",
			"note": "Test download still allowed after revocation", "evidence_refs": []string{"workspace:" + old + "#evidence:" + id + ".json"},
		})
		expectedRuns++
		if run.Stage != deliveryrun.StageDevelopment || len(run.DeliveryUnits[0].DevelopmentRepairItems) != 1 {
			t.Fatal("QA failure did not create a repair task")
		}
		failedID = run.QualityRuns[0].ID
	}
	implement(verifiedGitRevision)
	for index, c := range run.TestCases {
		dispatch("pass-"+c.ID, qa, "quality.record", map[string]any{
			"test_case_id": c.ID, "git_revision": verifiedGitRevision, "result": "pass", "note": "Scenario observation checked",
			"evidence_refs": []string{"workspace:" + verifiedGitRevision + "#evidence:" + ids[index] + ".json"},
		})
	}
	dispatch("ready", domain.Actor{ID: "acceptance-runtime", Kind: domain.ActorSystem}, "acceptance.environment.ready", map[string]any{
		"git_revision": verifiedGitRevision, "environment_ref": "acceptance://" + run.ID + "/" + verifiedGitRevision,
		"runtime_url": "http://127.0.0.1:4173",
	})
	confirmation := map[string]any{
		"git_revision": verifiedGitRevision, "note": "Synthetic acceptance confirmed.",
	}
	if feature == "procurement" {
		// Keep one unmeasured run and one explicit zero in the exported pair.
		confirmation["effort"] = map[string]any{
			"business_minutes": 8, "ai_repair_minutes": 3, "engineer_interventions": 0,
		}
	}
	response := confirmThroughHTTP(t, service, run, confirmation)
	saved, err := loadRunState(ctx, store.db, store.renderer, run.TenantID, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.QualityRuns) != expectedRuns || saved.Stage != deliveryrun.StageRelease || saved.AcceptanceReview == nil || saved.AcceptanceReview.AcceptedBy != "m-business" {
		t.Fatal("persisted acceptance is incomplete")
	}
	if !reflect.DeepEqual(response, saved.AcceptanceReview.Events) {
		t.Fatal("confirmation events changed between the HTTP response and SQLite reload")
	}
	if failedID != "" && (saved.QualityRuns[0].ID != failedID || saved.QualityRuns[0].Result != deliveryrun.ResultFail || saved.DeliveryUnits[0].DevelopmentRepairItems[0].Status != deliveryrun.DevelopmentTodoCompleted) {
		t.Fatal("persisted failure or repair was lost")
	}
	return deliveryrun.ProjectionFor(saved)
}

func confirmThroughHTTP(t *testing.T, service *application.Service, run *deliveryrun.DeliveryRun, payload map[string]any) []deliveryrun.AcceptanceEvent {
	t.Helper()
	ctx := application.WithTrustedPrincipal(t.Context(), run.TenantID,
		domain.Actor{ID: "m-business", Kind: domain.ActorHuman}, application.PermissionDeliveryRunWrite)
	body, err := json.Marshal(map[string]any{
		"client_id": run.ID + "-accept", "expected_revision": run.Revision,
		"type": "acceptance.confirm", "payload": payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/tenants/" + run.TenantID + "/delivery-runs/" + run.ID + "/commands"
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body))
	response := httptest.NewRecorder()
	httpapi.New(service, "acceptance-test").ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("confirmation HTTP %d: %s", response.Code, response.Body)
	}
	var result deliveryrun.Projection
	if err := utcjson.Unmarshal(response.Body.Bytes(), &result); err != nil || result.AcceptanceReview == nil {
		t.Fatalf("missing acceptance review in confirmation response: %v", err)
	}
	return result.AcceptanceReview.Events
}
