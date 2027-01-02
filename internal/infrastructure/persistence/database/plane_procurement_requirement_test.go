package database

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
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
func prepareProcurementDelivery(t *testing.T, dir, baseURL, featureID string, store *Store, service *application.Service) deliveryFixture {
	t.Helper()
	const tenant, id = testfixture.DemoTenantID, "product-procurement"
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
	discussion := testDiscussion{t: t, client: client, tenant: tenant, product: id, owner: owner}
	dispatch := discussion.dispatch

	const requirement = "采购单要按金额分级审批，申请人不允许自批。第二版规则只影响新单。"
	desktop := os.Getenv("DOMAINRY_TEST_DECK_DESKTOP")
	native := desktop != "" && strings.HasPrefix(featureID, "feature-")
	if native {
		runDeckDiscussion(t, desktop, baseURL, tenant, id,
			"agent_application::tests::open_and_resume_procurement_discussion", "DOMAINRY_TEST_DECK_REQUIREMENT="+requirement)
	} else {
		dispatch(owner, "open-discussion", contract.FeatureDiscoveryOpenPayload{FeatureID: featureID}, "")
	}
	opened, err := client.GetProduct(owner, tenant, id)
	if err != nil || len(opened.Product.Features) != 1 {
		t.Fatalf("expected exactly one opened discussion: %v", err)
	}
	feature := &opened.Product.Features[0]
	if feature.Code != "F-001" || feature.Draft == nil || feature.Draft.Version != 1 || len(feature.Draft.Sources) != 0 {
		t.Fatal("missing Delivery-assigned code or empty opening draft")
	}
	var first contract.FeatureMessage
	if native {
		featureID = feature.ID
		page, err := client.ListFeatureMessages(owner, tenant, id, featureID, "", 10)
		if err != nil || len(page.Data) != 1 || page.Data[0].Text != requirement ||
			page.Data[0].Role != "user" || page.Data[0].CreatedBy != "product-owner" || page.Data[0].SourceID == "" {
			t.Fatalf("did not recover the desktop discussion via the SDK: %v", err)
		}
		first = page.Data[0]
	} else {
		if feature.ID != featureID {
			t.Fatal("Delivery changed the requested Feature ID")
		}
		first = discussion.message(featureID, "initial", requirement)
	}
	initial := discoveryFromMessage(feature, spec, first)
	initial.Specification.Acceptance = slices.Clone(spec.Acceptance)
	initial.Specification.Acceptance[2].Then = []string{"按 5000 元门槛分流，查阅人可以读取采购金额。"}
	unverified := initial
	unverified.Source.RunID = "other-turn"
	dispatch(planner, "mismatched-source", unverified, "feature_source_reference_unverified")
	wrongCode := initial
	wrongCode.Code = "F-002"
	dispatch(planner, "invented-code", wrongCode, "feature_code_immutable")
	v1 := dispatch(planner, "initial-draft", initial, "")
	if len(v1.Features) != 1 || v1.Features[0].Draft == nil || v1.Features[0].Draft.Version != 2 {
		t.Fatal("missing first procurement draft")
	}
	const restrictedFields = "请明确核对查阅人可以看到两行明细，列表和详情均不能显示审批门槛及规则版本。"
	var followup contract.FeatureMessage
	if native {
		runDeckDiscussion(t, desktop, baseURL, tenant, id,
			"conversation_archive::tests::recover_procurement_followup_after_account_switch",
			"DOMAINRY_TEST_DECK_FEATURE="+featureID, "DOMAINRY_TEST_DECK_REQUIREMENT="+restrictedFields)
		page, err := client.ListFeatureMessages(owner, tenant, id, featureID, "", 10)
		if err != nil || len(page.Data) != 2 || page.NextCursor != "" ||
			page.Data[0].ID != first.ID || page.Data[0].SourceID != first.SourceID {
			t.Fatalf("discussion replay changed the original turn or duplicated a message: %v", err)
		}
		followup = page.Data[1]
		if followup.Text != restrictedFields || followup.Role != "user" || followup.TurnID != "visibility" ||
			followup.CreatedBy != "product-owner" || followup.DeviceID != "test-owner" ||
			followup.ConversationID != first.ConversationID || followup.SourceID == "" || followup.SourceID == first.SourceID {
			t.Fatal("follow-up lost the original content, owner or discussion")
		}
	} else {
		followup = discussion.message(featureID, "visibility", restrictedFields)
	}
	revised := discoveryFromMessage(feature, spec, followup)
	v2 := dispatch(planner, "revised-draft", revised, "")
	if len(v2.Features) != 1 || v2.Features[0].ID != feature.ID || v2.Features[0].Code != feature.Code {
		t.Fatal("the revised requirement did not preserve the opened discussion")
	}
	draft := v2.Features[0].Draft
	if draft == nil || draft.Version != 3 || draft.Readiness.Status != "ready" || len(draft.Sources) != 2 {
		t.Fatal("revised draft lacks confirmed discussion sources or readiness")
	}
	// Use the latest Product revision even for the stale draft. This must
	// exercise the draft version check independently of optimistic locking.
	confirm := contract.FeatureConfirmPayload{FeatureID: featureID, DraftVersion: v1.Features[0].Draft.Version}
	dispatch(owner, "stale-confirmation", confirm, "feature_draft_stale")
	confirm.DraftVersion = draft.Version
	dispatch(planner, "agent-confirmation", confirm, "human_confirmation_required")
	if native {
		runDeckDiscussion(t, desktop, baseURL, tenant, id,
			"delivery_application::tests::confirm_only_the_reviewed_procurement_discussion", "DOMAINRY_TEST_DECK_FEATURE="+featureID)
	} else {
		dispatch(owner, "owner-confirmation", confirm, "")
	}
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
	t.Logf("native=%t: Delivery %s, opening draft 1, two archived turns, draft 3 confirmed by test owner. Wrong code, unverified source, stale draft, PM confirmation and overwrite rejected", native, feature.Code)
	content := revisionFromSpecification(story, rev.Specification)
	var fixture deliveryFixture
	if native {
		runDeckDiscussion(t, desktop, baseURL, tenant, id,
			"delivery_application::delivery_start::tests::start_confirmed_procurement_delivery",
			"DOMAINRY_TEST_DECK_FEATURE="+featureID)
		started, err := store.GetProduct(t.Context(), tenant, id)
		if err != nil || started.Revision != saved.Revision+1 || len(started.Features) != 1 ||
			started.Features[0].ID != featureID || started.Features[0].Status != product.FeatureDelivering {
			t.Fatalf("native start did not advance the selected product exactly once: %v", err)
		}
		runs, err := store.ListDeliveryRuns(t.Context(), tenant, id)
		if err != nil || len(runs) != 1 || runs[0].ID != started.Features[0].DeliveryRunID ||
			runs[0].Product.ID != id || runs[0].Code != feature.Code+"-RUN" ||
			len(runs[0].Members) != 1 || runs[0].Members[0].ID != "m-business" {
			t.Fatalf("expected one persisted delivery for the signed-in coordinator: %v", err)
		}
		fixture = exerciseStartedDelivery(t, service, runs[0], content)
	} else {
		fixture = startConfirmedDelivery(t, service, saved, featureID, content)
	}
	source := fixture.run.Feature.Source
	if saved.Features[0].Code != feature.Code || fixture.run.Feature.ID != feature.ID || source.FeatureID != feature.ID ||
		source.FeatureRevision != rev.Number || !slices.Contains(source.SourceIDs, first.SourceID) ||
		!slices.Contains(source.SourceIDs, followup.SourceID) || len(source.AgentRuns) != 2 {
		t.Fatal("delivery lost confirmed requirement lineage")
	}
	return fixture
}

func runDeckDiscussion(t *testing.T, desktop, base, tenant, productID, name string, input ...string) {
	t.Helper()
	if !filepath.IsAbs(desktop) {
		t.Fatal("expected the native Deck test executable")
	}
	cmd := exec.CommandContext(t.Context(), desktop, "--ignored", "--exact", name, "--nocapture")
	cmd.Dir = t.TempDir()
	cmd.Env = append(cmd.Environ(), "DOMAINRY_TEST_DECK_REVIEW_URL="+base, "DOMAINRY_TEST_DECK_TENANT="+tenant,
		"DOMAINRY_TEST_DECK_PRODUCT="+productID)
	cmd.Env = append(cmd.Env, input...)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "test "+name+" ... ok") {
		t.Fatalf("native Deck procurement discussion: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}

type testDiscussion struct {
	t       *testing.T
	client  *remote.Binding
	tenant  string
	product string
	owner   context.Context
}

func (d testDiscussion) message(featureID, turn, text string) contract.FeatureMessage {
	d.t.Helper()
	msg, err := d.client.AppendFeatureMessage(d.owner, d.tenant, d.product, featureID, contract.FeatureMessageAppend{
		ClientID: "message-" + turn, DeviceID: "test-owner", TurnID: turn, Role: "user", Text: text,
	})
	if err != nil || msg.CreatedBy != "product-owner" || msg.SourceID == "" || msg.TurnID != turn || msg.Text != text {
		d.t.Fatalf("archive %s: %v", turn, err)
	}
	return msg
}

func (d testDiscussion) dispatch(ctx context.Context, key string, payload contract.CommandPayload, wantError string) contract.Product {
	d.t.Helper()
	current, err := d.client.GetProduct(ctx, d.tenant, d.product)
	if err != nil {
		d.t.Fatal(err)
	}
	cmd, err := contract.NewCommand(key, current.Product.Revision, payload)
	if err != nil {
		d.t.Fatal(err)
	}
	result, err := d.client.DispatchProduct(ctx, d.tenant, d.product, cmd)
	wantSuccess := wantError == ""
	var rejection *deliverysdk.Error
	if (wantSuccess && err != nil) || (!wantSuccess && (!errors.As(err, &rejection) || rejection.Code != wantError)) {
		d.t.Fatalf("%s: expected error code %q, got %v", key, wantError, err)
	}
	saved, err := d.client.GetProduct(d.owner, d.tenant, d.product)
	if err != nil || (wantSuccess && (saved.Product.Revision <= current.Product.Revision || saved.Product.Revision != result.Product.Revision)) ||
		(!wantSuccess && saved.Product.Revision != current.Product.Revision) {
		d.t.Fatalf("unexpected stored revision after %s: %v", key, err)
	}
	return saved.Product
}

func discoveryFromMessage(feature *contract.Feature, spec contract.FeatureSpecification, msg contract.FeatureMessage) contract.FeatureDiscoveryReplacePayload {
	return proposalFromMessage(feature, spec, msg, "采购申请与审批", "采购验收", "核对审批和可见性边界")
}

func proposalFromMessage(feature *contract.Feature, spec contract.FeatureSpecification, msg contract.FeatureMessage, title, topic, reason string) contract.FeatureDiscoveryReplacePayload {
	source := []string{msg.SourceID}
	discovery := contract.FeatureDiscovery{
		Focus:    contract.FeatureDiscoveryFocus{Topic: topic, DialogueMove: "summarize_and_confirm", Rationale: reason},
		Evidence: []contract.FeatureEvidence{{ID: msg.ID, Kind: "fact", Statement: msg.Text, Status: "confirmed", SourceIDs: source}},
	}
	for _, s := range spec.Scenarios {
		discovery.Scenarios = append(discovery.Scenarios, contract.FeatureDiscoveryScenario{
			ID: s.ID, Title: s.Title, ActorIDs: s.ActorIDs, Trigger: s.Trigger, CurrentFlow: s.MainFlow, TargetOutcome: s.Outcome,
			PainPoints: []string{spec.Intent.Problem}, FailureModes: s.AlternateFlows, Status: "confirmed",
		})
	}
	return contract.FeatureDiscoveryReplacePayload{
		FeatureID: feature.ID, Code: feature.Code, Title: title, Summary: spec.Intent.DesiredOutcome,
		BaselineProductRevision: 1, Priority: "high", Discovery: discovery, Specification: spec,
		Source: contract.FeatureSource{ConversationID: msg.ConversationID, RunID: msg.TurnID, SourceIDs: source},
	}
}

func revisionFromSpecification(story product.ProductStory, spec product.FeatureSpecification) product.ProductRevisionContent {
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
