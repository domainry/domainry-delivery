package database

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	deliverysdk "github.com/domainry/domainry-delivery-sdk"
	"github.com/domainry/domainry-delivery-sdk/contract"
	"github.com/domainry/domainry-delivery-sdk/remote"
	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/domain/product"
	"github.com/domainry/domainry-delivery/internal/testfixture"
)

// Seed only the empty, initialized project. The two discussion turns, draft
// revisions and human confirmation must pass the public command boundary.
func prepareProcurementDelivery(t *testing.T, dir, baseURL string, store *Store, service *application.Service) deliveryFixture {
	t.Helper()
	const tenant, id, featureID = testfixture.DemoTenantID, "product-procurement", "procurement"
	raw, err := os.ReadFile(filepath.Join(dir, "specification.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec contract.FeatureSpecification
	if err := json.Unmarshal(raw, &spec); err != nil || len(spec.Acceptance) != 6 || len(spec.Authorization.Grants) != 10 || len(spec.Authorization.Roles) != 5 {
		t.Fatalf("invalid procurement specification: %v", err)
	}
	now := time.Now().UTC()
	story := product.ProductStory{Title: "采购申请", Summary: spec.Intent.DesiredOutcome, Narrative: spec.Intent.Problem}
	seedProduct(t, store, product.Product{
		ID: id, TenantID: tenant, Name: story.Title, Code: "PROCUREMENT", Goal: story.Summary, Industry: "采购",
		Engineering: testfixture.DemoProduct(now).Engineering, Status: product.ProductShaping,
		Revision: 1, CurrentDefinitionRevision: 1, CurrentReleaseRevision: 1,
		Revisions: []product.ProductRevision{{
			Number: 1, CreatedBy: "product-owner", CreatedAt: now, Story: story, Definition: product.ProductDefinition{SchemaVersion: 2},
		}},
		CreatedAt: now, UpdatedAt: now,
	})
	client, err := remote.Open(t.Context(), remote.Config{BaseURL: baseURL, RuntimeID: "qa-test"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close(context.WithoutCancel(t.Context()))
	planner := deliverysdk.WithAccessToken(t.Context(), "test-only-planner")
	owner := deliverysdk.WithAccessToken(t.Context(), "test-only-owner")
	message := func(turn, text string) contract.FeatureMessage {
		t.Helper()
		msg, err := client.AppendFeatureMessage(owner, tenant, id, featureID, contract.FeatureMessageAppend{
			ClientID: "message-" + turn, DeviceID: "test-owner", TurnID: turn, Role: "user", Text: text,
		})
		if err != nil || msg.CreatedBy != "product-owner" || msg.SourceID == "" || msg.TurnID != turn {
			t.Fatalf("archive %s: %v", turn, err)
		}
		return msg
	}
	dispatch := func(ctx context.Context, key string, payload contract.CommandPayload, wantError string) contract.Product {
		t.Helper()
		current, err := client.GetProduct(ctx, tenant, id)
		if err != nil {
			t.Fatal(err)
		}
		cmd, err := contract.NewCommand(key, current.Product.Revision, payload)
		if err != nil {
			t.Fatal(err)
		}
		result, err := client.DispatchProduct(ctx, tenant, id, cmd)
		wantSuccess := wantError == ""
		var rejection *deliverysdk.Error
		if (wantSuccess && err != nil) || (!wantSuccess && (!errors.As(err, &rejection) || rejection.Code != wantError)) {
			t.Fatalf("%s: expected error code %q, got %v", key, wantError, err)
		}
		saved, err := client.GetProduct(owner, tenant, id)
		if err != nil || (wantSuccess && (saved.Product.Revision <= current.Product.Revision || saved.Product.Revision != result.Product.Revision)) ||
			(!wantSuccess && saved.Product.Revision != current.Product.Revision) {
			t.Fatalf("unexpected stored revision after %s: %v", key, err)
		}
		return saved.Product
	}

	first := message("initial", "采购单要按金额分级审批，申请人不允许自批。第二版规则只影响新单。")
	initial := discoveryFromMessage(spec, first)
	initial.Specification.Acceptance = slices.Clone(spec.Acceptance)
	initial.Specification.Acceptance[2].Then = []string{"按 5000 元门槛分流，查阅人可以读取采购金额。"}
	unverified := initial
	unverified.Source.RunID = "other-turn"
	dispatch(planner, "mismatched-source", unverified, "feature_source_reference_unverified")
	v1 := dispatch(planner, "initial-draft", initial, "")
	if len(v1.Features) != 1 || v1.Features[0].Draft == nil || v1.Features[0].Draft.Version != 1 {
		t.Fatal("missing first procurement draft")
	}
	followup := message("visibility", "请明确核对查阅人可以看到两行明细，列表和详情均不能显示审批门槛及规则版本。")
	revised := discoveryFromMessage(spec, followup)
	v2 := dispatch(planner, "revised-draft", revised, "")
	draft := v2.Features[0].Draft
	if draft == nil || draft.Version != 2 || draft.Readiness.Status != "ready" || len(draft.Sources) != 2 {
		t.Fatal("revised draft lacks confirmed discussion sources or readiness")
	}
	// Use the latest Product revision even for the stale draft. This must
	// exercise the draft version check independently of optimistic locking.
	confirm := contract.FeatureConfirmPayload{FeatureID: featureID, DraftVersion: 1}
	dispatch(owner, "stale-confirmation", confirm, "feature_draft_stale")
	confirm.DraftVersion = draft.Version
	dispatch(planner, "agent-confirmation", confirm, "human_confirmation_required")
	dispatch(owner, "owner-confirmation", confirm, "")
	dispatch(planner, "overwrite-confirmation", revised, "feature_locked")

	saved, err := store.GetProduct(t.Context(), tenant, id)
	if err != nil || len(saved.Features) != 1 || len(saved.Features[0].Revisions) != 1 || saved.Features[0].Draft != nil {
		t.Fatalf("missing frozen requirement: %v", err)
	}
	rev := saved.Features[0].Revisions[0]
	if rev.CreatedBy != "product-owner" || rev.Number != 1 || len(rev.Sources) != 2 ||
		!slices.Contains(rev.Sources[0].SourceIDs, first.SourceID) || !slices.Contains(rev.Sources[1].SourceIDs, followup.SourceID) ||
		!slices.Equal(rev.Specification.Acceptance[2].Then, spec.Acceptance[2].Then) {
		t.Fatal("confirmed revision lost the human decision, sources or revised scenario")
	}
	t.Log("2 archived user turns, 2 drafts, 1 human-confirmed procurement revision. Unverified sources, stale confirmation, PM confirmation and overwrite rejected")
	fixture := startConfirmedDelivery(t, service, saved, featureID, procurementRevision(story, rev.Specification))
	source := fixture.run.Feature.Source
	if source.FeatureRevision != rev.Number || !slices.Contains(source.SourceIDs, first.SourceID) ||
		!slices.Contains(source.SourceIDs, followup.SourceID) || len(source.AgentRuns) != 2 {
		t.Fatal("delivery lost confirmed requirement lineage")
	}
	return fixture
}

func discoveryFromMessage(spec contract.FeatureSpecification, msg contract.FeatureMessage) contract.FeatureDiscoveryReplacePayload {
	source := []string{msg.SourceID}
	discovery := contract.FeatureDiscovery{
		Focus:    contract.FeatureDiscoveryFocus{Topic: "采购验收", DialogueMove: "summarize_and_confirm", Rationale: "核对审批和可见性边界"},
		Evidence: []contract.FeatureEvidence{{ID: msg.ID, Kind: "fact", Statement: msg.Text, Status: "confirmed", SourceIDs: source}},
	}
	for _, s := range spec.Scenarios {
		discovery.Scenarios = append(discovery.Scenarios, contract.FeatureDiscoveryScenario{
			ID: s.ID, Title: s.Title, ActorIDs: s.ActorIDs, Trigger: s.Trigger, CurrentFlow: s.MainFlow, TargetOutcome: s.Outcome,
			PainPoints: []string{spec.Intent.Problem}, FailureModes: s.AlternateFlows, Status: "confirmed",
		})
	}
	return contract.FeatureDiscoveryReplacePayload{
		FeatureID: "procurement", Code: "PURCHASE", Title: "采购申请与审批", Summary: spec.Intent.DesiredOutcome,
		BaselineProductRevision: 1, Priority: "high", Discovery: discovery, Specification: spec,
		Source: contract.FeatureSource{ConversationID: msg.ConversationID, RunID: msg.TurnID, SourceIDs: source},
	}
}

func procurementRevision(story product.ProductStory, spec product.FeatureSpecification) product.ProductRevisionContent {
	auth := spec.Authorization
	def := product.ProductDefinition{SchemaVersion: 2, Access: product.ProductAccessModel{
		Authentication: auth.Authentication, PermissionModel: auth.PermissionModel, Roles: auth.Roles,
	}}
	for _, r := range auth.Roles {
		def.Actors = append(def.Actors, product.ProductActor{ID: r.ID, Name: r.Name, Responsibility: strings.Join(r.Responsibilities, "、")})
	}
	for _, s := range spec.Scenarios {
		scenario := product.ProductScenario{ID: s.ID, Title: s.Title, Trigger: s.Trigger, Outcome: s.Outcome}
		for _, g := range auth.Grants {
			if slices.Contains(g.ScenarioIDs, s.ID) {
				scenario.Steps = append(scenario.Steps, product.ScenarioStep{
					ID: g.ID, ActorID: g.RoleIDs[0], Title: g.Capability, Detail: strings.Join(g.Conditions, "。"),
				})
			}
		}
		def.Scenarios = append(def.Scenarios, scenario)
	}
	return product.ProductRevisionContent{Story: story, Definition: def, Decisions: []product.ProductDecision{}}
}
