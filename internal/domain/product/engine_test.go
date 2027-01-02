package product_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
	"github.com/domainry/domainry-delivery/internal/domain/lifecycle"
	delivery "github.com/domainry/domainry-delivery/internal/domain/product"
)

func TestProductRevisionKeepsStoryAndDefinitionTogether(t *testing.T) {
	product := newProduct(t)
	if product.CurrentDefinitionRevision != 1 || product.CurrentReleaseRevision != 1 || len(product.Revisions) != 1 {
		t.Fatalf("unexpected initial product revisions: %#v", product)
	}
	if product.Revisions[0].Story.Title != "Booking product" || product.Revisions[0].Definition.SchemaVersion != 2 {
		t.Fatalf("story and definition were not saved together: %#v", product.Revisions[0])
	}
	definition := product.Revisions[0].Definition
	if definition.Access.Roles == nil || definition.Access.PermissionAdmins == nil || definition.Access.AssignmentRules == nil || definition.Integrations == nil || definition.Automations == nil || definition.Configuration == nil || definition.QualityConstraints == nil {
		t.Fatalf("product definition collections must have a stable array representation: %#v", definition)
	}
}

func TestNewProductQueuesEngineeringInitializationBeforeFeatureDelivery(t *testing.T) {
	product := newQueuedProduct(t)
	if product.Industry != "Fitness and wellness" || product.Engineering.Status != delivery.EngineeringPreparationQueued {
		t.Fatalf("new Product did not retain its industry and queued engineering initialization: %#v", product)
	}
	projection := delivery.ProductProjectionFor(product)
	if hasAction(projection.AvailableActions, "product.engineering.prepare.start", product.ID, delivery.ActorAgent) {
		t.Fatalf("Product without a confirmed initial requirement exposed engineering: %#v", projection.AvailableActions)
	}
	confirmInitialFeature(t, &product)
	projection = delivery.ProductProjectionFor(product)
	if !hasAction(projection.AvailableActions, "product.engineering.prepare.start", product.ID, delivery.ActorAgent) {
		t.Fatalf("confirmed initial scope did not expose engineering preparation: %#v", projection.AvailableActions)
	}

	mustApplyProduct(t, &product, agent("rd-agent"), "product.engineering.prepare.start", map[string]any{})
	if product.Engineering.Status != delivery.EngineeringPreparing || product.Engineering.PreparationStartedAt == nil || len(product.Engineering.InitialFeatureRevisions) != 1 {
		t.Fatalf("RD did not claim Product engineering initialization: %#v", product.Engineering)
	}
	projection = delivery.ProductProjectionFor(product)
	if projection.AvailableActions[2].Command != "product.engineering.prepare.complete" {
		t.Fatalf("initializing Product did not expose engineering completion: %#v", projection.AvailableActions)
	}

	mustApplyProduct(t, &product, agent("rd-agent"), "product.engineering.prepare.complete", frontendEvidence())
	projection = delivery.ProductProjectionFor(product)
	if product.Engineering.Status != delivery.EngineeringFoundationPending || product.Engineering.PreparationCompletedAt == nil || product.Engineering.FoundationDesign == nil {
		t.Fatalf("engineering preparation did not bind Foundation design: %#v %#v", product.Engineering, projection.AvailableActions)
	}
	if !hasAction(projection.AvailableActions, "product.engineering.foundation.started", product.ID, delivery.ActorSystem) {
		t.Fatalf("Foundation design did not open installation: %#v %#v", product.Engineering, projection.AvailableActions)
	}

	systemActor := delivery.Actor{ID: "foundation-installer", Kind: delivery.ActorSystem}
	err := applyProduct(&product, agent("rd-agent"), "product.engineering.foundation.started", foundationStartEvidence(product))
	assertCode(t, err, "system_execution_required")
	mustApplyProduct(t, &product, systemActor, "product.engineering.foundation.started", foundationStartEvidence(product))
	projection = delivery.ProductProjectionFor(product)
	if product.Engineering.Status != delivery.EngineeringFoundationInstalling || len(projection.AvailableActions) != 5 || projection.AvailableActions[2].Command != "product.engineering.foundation.completed" || projection.AvailableActions[3].Command != "product.engineering.foundation.failed" {
		t.Fatalf("foundation installation did not expose its system outcomes: %#v %#v", product.Engineering, projection.AvailableActions)
	}

	mustApplyProduct(t, &product, systemActor, "product.engineering.foundation.completed", foundationCompleteEvidence(product))
	projection = delivery.ProductProjectionFor(product)
	if product.Engineering.Status != delivery.EngineeringReady || product.Engineering.FoundationCompletedAt == nil ||
		!hasAction(projection.AvailableActions, "product.delete", product.ID, delivery.ActorHuman) {
		t.Fatalf("verified foundation did not complete Product engineering: %#v %#v", product.Engineering, projection.AvailableActions)
	}
}

func TestProductFoundationFailureAllowsRetryAgainstCurrentDelivery(t *testing.T) {
	product := newQueuedProduct(t)
	confirmInitialFeature(t, &product)
	mustApplyProduct(t, &product, agent("rd-agent"), "product.engineering.prepare.start", map[string]any{})
	mustApplyProduct(t, &product, agent("rd-agent"), "product.engineering.prepare.complete", frontendEvidence())
	systemActor := delivery.Actor{ID: "foundation-installer", Kind: delivery.ActorSystem}
	mustApplyProduct(t, &product, systemActor, "product.engineering.foundation.started", foundationStartEvidence(product))
	mustApplyProduct(t, &product, systemActor, "product.engineering.foundation.failed", map[string]any{"code": "verification_failed", "message": "runtime check rejected the installed source", "disposition": "retry_same_design"})

	if product.Engineering.Status != delivery.EngineeringFoundationPending || product.Engineering.ApplicationDeliverySHA256 != "" || product.Engineering.FoundationIdempotencyKey != "" {
		t.Fatalf("foundation failure retained an obsolete retry identity: %#v", product.Engineering)
	}
	retry := foundationStartEvidence(product)
	retry["application_delivery_sha256"] = strings.Repeat("e", 64)
	retry["idempotency_key"] = strings.Repeat("f", 64)
	mustApplyProduct(t, &product, systemActor, "product.engineering.foundation.started", retry)
	completed := foundationCompleteEvidence(product)
	completed["application_delivery_sha256"] = strings.Repeat("e", 64)
	completed["idempotency_key"] = strings.Repeat("f", 64)
	mustApplyProduct(t, &product, systemActor, "product.engineering.foundation.completed", completed)
	if product.Engineering.Status != delivery.EngineeringReady {
		t.Fatalf("fresh foundation retry did not complete: %#v", product.Engineering)
	}
}

func TestProductFoundationFailureCanReturnToAdaptiveDesignWithoutANewState(t *testing.T) {
	product := newQueuedProduct(t)
	confirmInitialFeature(t, &product)
	mustApplyProduct(t, &product, agent("engineer"), "product.engineering.prepare.start", map[string]any{})
	mustApplyProduct(t, &product, agent("engineer"), "product.engineering.prepare.complete", frontendEvidence())
	systemActor := delivery.Actor{ID: "foundation-installer", Kind: delivery.ActorSystem}
	mustApplyProduct(t, &product, systemActor, "product.engineering.foundation.started", foundationStartEvidence(product))
	mustApplyProduct(t, &product, systemActor, "product.engineering.foundation.failed", map[string]any{
		"code": "model_invalid", "message": "Runtime rejected the initial model", "disposition": "revise_design",
	})

	projection := delivery.ProductProjectionFor(product)
	if product.Engineering.Status != delivery.EngineeringPreparing || product.Engineering.FoundationDesign != nil ||
		!hasAction(projection.AvailableActions, "product.engineering.prepare.complete", product.ID, delivery.ActorAgent) {
		t.Fatalf("repairable Foundation failure did not return to design evidence: %#v %#v", product.Engineering, projection.AvailableActions)
	}
}

func TestExistingSourceProductSkipsEngineeringInitialization(t *testing.T) {
	sourceRevision := "workspace-" + strings.Repeat("a", 64)
	sourceRef := "source://workspace-snapshot/" + sourceRevision
	payload := map[string]any{
		"name": "Existing product", "code": "EXISTING", "goal": "Adopt implemented behavior", "industry": "Software",
		"engineering": map[string]any{"mode": "adopt_existing_source", "source_revision": sourceRevision, "source_ref": sourceRef},
		"story":       map[string]any{"title": "Existing product", "summary": "Implemented product", "narrative": "The existing source is adopted as the engineering baseline."},
		"definition":  map[string]any{"schema_version": 2, "actors": []any{}, "scenarios": []any{}, "objects": []any{}, "rules": []any{}, "exceptions": []any{}, "actions": []any{}, "pages": []any{}, "access": map[string]any{}, "integrations": []any{}, "automations": []any{}, "configuration": []any{}, "quality_constraints": []any{}},
		"decisions":   []any{},
	}
	raw, _ := json.Marshal(payload)
	product, err := delivery.NewProduct("tenant-1", "product-existing", delivery.Command{
		Actor: human("product-owner"), Type: "product.create", Payload: raw,
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	want := delivery.ProductEngineering{
		Mode:           delivery.EngineeringAdoptExistingSource,
		Status:         delivery.EngineeringReady,
		SourceRevision: sourceRevision,
		SourceRef:      sourceRef,
	}
	if !reflect.DeepEqual(product.Engineering, want) {
		t.Fatalf("existing source did not become the ready engineering baseline: got %#v, want %#v", product.Engineering, want)
	}
	for _, action := range delivery.ProductProjectionFor(product).AvailableActions {
		if strings.HasPrefix(action.Command, "product.engineering.") {
			t.Fatalf("existing source exposed a blank-product initialization action: %#v", action)
		}
	}
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", featureDraftPayload("feature-baseline", "F-001"))
	mustApplyProduct(t, &product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": "feature-baseline", "draft_version": 1})
	if !hasAction(delivery.ProductProjectionFor(product).AvailableActions, "feature.delivery.start", "feature-baseline", delivery.ActorAgent) {
		t.Fatalf("confirmed historical Feature did not enter delivery after source adoption: %#v", delivery.ProductProjectionFor(product).AvailableActions)
	}
}

func TestFeatureDeliveryWaitsForFoundationCompletion(t *testing.T) {
	product := newQueuedProduct(t)
	confirmInitialFeature(t, &product)
	mustApplyProduct(t, &product, agent("rd-agent"), "product.engineering.prepare.start", map[string]any{})
	mustApplyProduct(t, &product, agent("rd-agent"), "product.engineering.prepare.complete", frontendEvidence())
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", featureDraftPayload("feature-cancel", "F-001"))
	mustApplyProduct(t, &product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": "feature-cancel", "draft_version": 1})
	for _, action := range delivery.ProductProjectionFor(product).AvailableActions {
		if action.Command == "feature.delivery.start" {
			t.Fatalf("Feature delivery became available before foundation completion: %#v", action)
		}
	}
}

func TestFeatureConversationBecomesConfirmedRequirement(t *testing.T) {
	product := newProduct(t)
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", featureDraftPayload("feature-cancel", "F-001"))

	feature := product.Features[0]
	if feature.Status != delivery.FeatureDraft || feature.Draft == nil || feature.Draft.Sources[0].ConversationID != "conversation-cancel" || feature.Draft.Sources[0].RunID != "run-cancel-1" || len(feature.Revisions) != 0 {
		t.Fatalf("feature discovery was not retained separately from revisions: %#v", feature)
	}
	err := applyProduct(&product, agent("pm-agent"), "feature.confirm", map[string]any{"feature_id": feature.ID, "draft_version": 1})
	assertCode(t, err, "human_confirmation_required")

	mustApplyProduct(t, &product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": feature.ID, "draft_version": 1})
	if product.CurrentDefinitionRevision != 1 || len(product.Revisions) != 1 {
		t.Fatalf("PM confirmation must not create a ProductRevision: %#v", product.Revisions)
	}
	confirmed := product.Features[0]
	if confirmed.Status != delivery.FeatureConfirmed || confirmed.ConfirmedRevision != 1 || confirmed.Draft != nil || len(confirmed.Revisions) != 1 || len(confirmed.Revisions[0].Sources) != 1 {
		t.Fatalf("feature confirmation link is incomplete: %#v", confirmed)
	}
	if confirmed.DeliverySequence != 1 || confirmed.QueuedAt == nil {
		t.Fatalf("confirmed Feature was not placed in the development queue: %#v", confirmed)
	}
}

func TestConfirmedFeaturesAreOfferedForDeliveryInQueueOrder(t *testing.T) {
	product := newProduct(t)
	product.Revisions[0].Definition.Access = delivery.ProductAccessModel{
		Authentication: "required", PermissionModel: "fixed",
		Roles: []delivery.ProductRole{{ID: "member", Name: "Member", ActorIDs: []string{"member"}, Responsibilities: []string{"Manage personal bookings"}, Capabilities: []string{"Cancel eligible bookings"}, DataScopes: []string{"Own bookings"}, SourceIDs: []string{"source-interview"}}},
	}
	for _, item := range []struct {
		id   string
		code string
	}{
		{id: "feature-first", code: "F-001"},
		{id: "feature-second", code: "F-002"},
	} {
		payload := featureDraftPayload(item.id, item.code)
		authorization := payload["specification"].(map[string]any)["authorization"].(map[string]any)
		authorization["mode"] = "feature_delta"
		authorization["authentication"] = ""
		authorization["permission_model"] = ""
		authorization["roles"] = []any{}
		mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", payload)
		mustApplyProduct(t, &product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": item.id, "draft_version": 1})
	}

	projection := delivery.ProductProjectionFor(product)
	var queued []string
	for _, action := range projection.AvailableActions {
		if action.Command == "feature.delivery.start" {
			queued = append(queued, action.TargetID)
		}
	}
	if len(queued) != 1 || queued[0] != "feature-first" {
		t.Fatalf("Delivery exposed requirements outside queue order: %#v", projection.AvailableActions)
	}

	payload, _ := json.Marshal(map[string]any{
		"feature_id": "feature-second", "feature_revision": 1, "name": "Second delivery", "code": "RUN-002",
		"goal": "Ship second", "target_date": "",
		"members": []map[string]any{{"id": "owner", "name": "Owner", "roles": []string{deliveryrun.RoleProductOwner, deliveryrun.RoleBusinessAcceptor, deliveryrun.RoleReleaseApprover}}},
	})
	_, err := lifecycle.StartDelivery(&product, "run-second", delivery.Command{Actor: agent("rd-agent"), Type: "feature.delivery.start", Payload: payload}, time.Now().UTC())
	assertCode(t, err, "feature_delivery_order_invalid")
}

func TestOpenFeatureRequiresAnArchivableConversationID(t *testing.T) {
	owner := human("product-owner")
	for _, id := range []string{"feature-a/b", "feature-a:b", " feature-a", "feature-a ", strings.Repeat("x", 192)} {
		product := newProduct(t)
		before := product.Revision
		err := applyProduct(&product, owner, "feature.discovery.open", map[string]string{"feature_id": id})
		assertCode(t, err, "feature_id_invalid")
		if product.Revision != before || len(product.Features) != 0 {
			t.Fatalf("invalid ID %q created an unreachable draft", id)
		}
	}
	product := newProduct(t)
	for i, id := range []string{"feature-019cd14121747f468de2be22e13c96d8", "feature-019cd14121747f468de2be22e13c96d9", strings.Repeat("x", 191)} {
		mustApplyProduct(t, &product, owner, "feature.discovery.open", map[string]string{"feature_id": id})
		if product.Features[i].ID != id || product.Features[i].Code != []string{"F-001", "F-002", "F-003"}[i] {
			t.Fatalf("lost identity of draft %d", i)
		}
	}
}

func TestHumanCanOpenFeatureDiscoveryBeforeProvidingTheFirstMessage(t *testing.T) {
	product := newProduct(t)
	err := applyProduct(&product, agent("pm-agent"), "feature.discovery.open", map[string]any{"feature_id": "feature-inquiry"})
	assertCode(t, err, "human_confirmation_required")

	mustApplyProduct(t, &product, human("product-owner"), "feature.discovery.open", map[string]any{"feature_id": "feature-inquiry"})
	feature := product.Features[0]
	if feature.ID != "feature-inquiry" || feature.Code != "F-001" || feature.Status != delivery.FeatureDraft || feature.Draft == nil {
		t.Fatalf("Feature discovery workspace was not opened: %#v", feature)
	}
	if feature.Draft.Version != 1 || feature.Draft.BaselineProductRevision != product.CurrentDefinitionRevision || feature.Draft.Readiness.Status != "discovering" {
		t.Fatalf("Feature discovery workspace has an invalid initial state: %#v", feature.Draft)
	}
	if feature.Draft.Discovery.Evidence == nil || feature.Draft.Specification.Scenarios == nil || feature.Revisions == nil {
		t.Fatalf("Feature discovery collections must have a stable array representation: %#v", feature)
	}

	payload := featureDraftPayload("feature-inquiry", "F-001")
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", payload)
	if product.Features[0].Draft == nil || product.Features[0].Draft.Version != 2 {
		t.Fatalf("PM discovery did not continue in the opened workspace: %#v", product.Features[0])
	}
}

func TestFeatureDiscoveryKeepsTurnsMutableAndRanksTheNextQuestion(t *testing.T) {
	product := newProduct(t)
	first := featureDraftPayload("feature-cancel", "F-001")
	discovery := first["discovery"].(map[string]any)
	discovery["open_questions"] = []map[string]any{
		{"id": "question-label", "question": "What should the button say?", "kind": "clarify_experience", "blocks": []string{}, "impact": "low", "uncertainty": "medium", "dependency": "low", "answer_cost": "low", "priority_score": 18, "priority_reason": "Low business leverage", "status": "open"},
		{"id": "question-owner", "question": "Who may cancel another member's booking?", "kind": "clarify_access", "blocks": []string{"authorization", "exception-flow"}, "impact": "high", "uncertainty": "high", "dependency": "high", "answer_cost": "low", "priority_score": 94, "priority_reason": "Changes authorization and the exception flow", "status": "open"},
	}
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", first)

	second := featureDraftPayload("feature-cancel", "F-001")
	source := second["source"].(map[string]any)
	source["run_id"] = "run-cancel-2"
	source["source_ids"] = []string{"source-follow-up"}
	source["decision_ids"] = []string{}
	secondDiscovery := second["discovery"].(map[string]any)
	secondDiscovery["open_questions"] = discovery["open_questions"]
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", second)

	feature := product.Features[0]
	if feature.Draft == nil || feature.Draft.Version != 2 || len(feature.Draft.Sources) != 2 || len(feature.Revisions) != 0 {
		t.Fatalf("conversation turns were incorrectly frozen as revisions: %#v", feature)
	}
	if feature.Draft.NextQuestion != "Who may cancel another member's booking?" {
		t.Fatalf("Delivery did not select the structurally important question: %q", feature.Draft.NextQuestion)
	}
}

func TestFeatureDiscoveryRetainsActorsAndRulesAsFirstClassEvidence(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	discovery := payload["discovery"].(map[string]any)
	discovery["evidence"] = append(discovery["evidence"].([]map[string]any),
		map[string]any{"id": "evidence-actor", "kind": "actor", "statement": "A receptionist cancels on behalf of a member", "status": "confirmed", "source_ids": []string{"source-actor"}, "related_ids": []string{"cancel-booking"}},
		map[string]any{"id": "evidence-rule", "kind": "rule", "statement": "A late cancellation consumes one class credit", "status": "confirmed", "source_ids": []string{"source-rule"}, "related_ids": []string{"cancel-booking"}},
	)
	payload["source"].(map[string]any)["source_ids"] = []string{"source-interview", "source-actor", "source-rule"}

	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", payload)

	evidence := product.Features[0].Draft.Discovery.Evidence
	if evidence[len(evidence)-2].Kind != "actor" || evidence[len(evidence)-1].Kind != "rule" {
		t.Fatalf("actor and rule evidence were not retained: %#v", evidence)
	}
}

func TestIncompleteFeatureConversationIsSavedButCannotBeConfirmed(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	specification := payload["specification"].(map[string]any)
	specification["acceptance"] = []any{}
	setOpenQuestion(payload, "What observable result proves cancellation works?")
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", payload)

	feature := product.Features[0]
	draft := feature.Draft
	if feature.Status != delivery.FeatureDraft || draft == nil || draft.Readiness.Status != "shaping" || draft.NextQuestion == "" || !contains(draft.Readiness.BlockingSections, "acceptance") {
		t.Fatalf("incomplete PM progress was not retained: %#v", feature)
	}
	for _, action := range delivery.ProductProjectionFor(product).AvailableActions {
		if action.Command == "feature.confirm" && action.TargetID == feature.ID {
			t.Fatalf("incomplete Feature exposed confirmation: %#v", action)
		}
	}
	err := applyProduct(&product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": feature.ID, "draft_version": 1})
	assertCode(t, err, "feature_specification_incomplete")
}

func TestFeatureRequiresAConcreteBusinessScenario(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	specification := payload["specification"].(map[string]any)
	specification["scenarios"] = []any{}
	setOpenQuestion(payload, "What happens from the member's cancellation request to the released place?")
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", payload)

	draft := product.Features[0].Draft
	if draft == nil || draft.Readiness.Status != "shaping" || !contains(draft.Readiness.BlockingSections, "scenarios") {
		t.Fatalf("missing business scenario did not block confirmation: %#v", draft)
	}
}

func TestOpenBusinessConflictBlocksConfirmation(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	discovery := payload["discovery"].(map[string]any)
	discovery["evidence"] = []map[string]any{
		{"id": "evidence-owner", "kind": "fact", "statement": "Members can cancel only their own booking", "status": "stated", "source_ids": []string{"source-member"}, "related_ids": []string{"cancel-booking"}},
		{"id": "evidence-manager", "kind": "correction", "statement": "Location managers can cancel any booking", "status": "stated", "source_ids": []string{"source-manager"}, "related_ids": []string{"cancel-booking"}},
	}
	discovery["conflicts"] = []map[string]any{{"id": "conflict-owner", "summary": "Cancellation authority differs by actor", "evidence_ids": []string{"evidence-owner", "evidence-manager"}, "impact": "medium", "status": "open", "resolution": ""}}
	payload["source"].(map[string]any)["source_ids"] = []string{"source-interview", "source-member", "source-manager"}
	setOpenQuestion(payload, "Which actor may cancel which booking, and under what exception?")
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", payload)

	draft := product.Features[0].Draft
	if draft == nil || !contains(draft.Readiness.BlockingIssues, "open_conflict") {
		t.Fatalf("an unresolved business contradiction did not block confirmation: %#v", draft)
	}
}

func TestFeatureConflictMustReferenceRetainedEvidence(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	discovery := payload["discovery"].(map[string]any)
	discovery["conflicts"] = []map[string]any{{"id": "conflict-owner", "summary": "Cancellation authority differs by actor", "evidence_ids": []string{"evidence-cancel", "evidence-missing"}, "impact": "high", "status": "open", "resolution": ""}}
	setOpenQuestion(payload, "Who may cancel another member's booking?")

	err := applyProduct(&product, agent("pm-agent"), "feature.discovery.replace", payload)
	assertCode(t, err, "feature_conflict_evidence_invalid")
}

func TestConfirmedFeatureCannotReturnToDraft(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", payload)
	mustApplyProduct(t, &product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": "feature-cancel", "draft_version": 1})

	err := applyProduct(&product, agent("pm-agent"), "feature.discovery.replace", payload)
	assertCode(t, err, "feature_locked")
	feature := product.Features[0]
	if feature.Status != delivery.FeatureConfirmed || feature.CurrentRevision != 1 || feature.ConfirmedRevision != 1 || len(feature.Revisions) != 1 {
		t.Fatalf("rejected replacement changed the confirmed Feature: %#v", feature)
	}
}

func TestStaleConfirmedFeatureRequiresHumanRebaseBeforeDelivery(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", payload)
	mustApplyProduct(t, &product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": "feature-cancel", "draft_version": 1})
	original := product.Features[0].Revisions[0]
	latestProductRevision := product.Revisions[0]
	latestProductRevision.Number = 2
	product.Revisions = append(product.Revisions, latestProductRevision)
	product.CurrentDefinitionRevision = 2
	product.CurrentReleaseRevision = 2

	projection := delivery.ProductProjectionFor(product)
	if !hasAction(projection.AvailableActions, "feature.rebase", "feature-cancel", delivery.ActorHuman) {
		t.Fatalf("stale confirmed Feature did not expose human rebase: %#v", projection.AvailableActions)
	}
	if hasAction(projection.AvailableActions, "feature.delivery.start", "feature-cancel", delivery.ActorAgent) {
		t.Fatalf("stale confirmed Feature still exposed delivery start: %#v", projection.AvailableActions)
	}

	err := applyProduct(&product, agent("pm-agent"), "feature.rebase", map[string]any{"feature_id": "feature-cancel", "feature_revision": 1})
	assertCode(t, err, "human_confirmation_required")
	mustApplyProduct(t, &product, human("product-owner"), "feature.rebase", map[string]any{"feature_id": "feature-cancel", "feature_revision": 1})
	feature := product.Features[0]
	if feature.Status != delivery.FeatureDraft || feature.Draft == nil || feature.ConfirmedRevision != 0 || feature.DeliverySequence != 0 || feature.QueuedAt != nil {
		t.Fatalf("rebased Feature did not leave the stale delivery queue: %#v", feature)
	}
	if !reflect.DeepEqual(feature.Revisions, []delivery.FeatureRevision{original}) {
		t.Fatalf("rebase changed immutable Feature revisions: %#v", feature.Revisions)
	}
	expectedDraft := delivery.FeatureDraftState{
		Version:                 1,
		Title:                   original.Title,
		Summary:                 original.Summary,
		Priority:                original.Priority,
		BaselineProductRevision: 2,
		Discovery:               original.Discovery,
		Specification:           original.Specification,
		Decisions:               original.Decisions,
		Readiness: delivery.FeatureReadiness{
			Status:           "shaping",
			BlockingSections: []string{},
			BlockingIssues:   []string{"product_baseline_changed"},
		},
		NextQuestion: "",
		Sources:      original.Sources,
		UpdatedBy:    "product-owner",
		UpdatedAt:    feature.UpdatedAt,
	}
	if !reflect.DeepEqual(*feature.Draft, expectedDraft) {
		t.Fatalf("rebase did not create the expected review draft:\n got: %#v\nwant: %#v", *feature.Draft, expectedDraft)
	}

	review := featureDraftPayload("feature-cancel", "F-001")
	review["baseline_product_revision"] = uint64(2)
	reviewSource := review["source"].(map[string]any)
	reviewSource["run_id"] = "run-cancel-rebase"
	reviewSource["source_ids"] = []string{"source-rebase-review"}
	reviewSource["decision_ids"] = []string{}
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", review)
	mustApplyProduct(t, &product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": "feature-cancel", "draft_version": 2})
	feature = product.Features[0]
	if feature.Status != delivery.FeatureConfirmed || feature.CurrentRevision != 2 || feature.ConfirmedRevision != 2 || len(feature.Revisions) != 2 {
		t.Fatalf("reviewed Feature did not produce a new confirmed revision: %#v", feature)
	}
	if !hasAction(delivery.ProductProjectionFor(product).AvailableActions, "feature.delivery.start", "feature-cancel", delivery.ActorAgent) {
		t.Fatalf("reviewed Feature did not return to the delivery queue: %#v", delivery.ProductProjectionFor(product).AvailableActions)
	}
}

func TestFeatureRebaseRejectsCurrentOrUnreleasedBaseline(t *testing.T) {
	product := newProduct(t)
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", featureDraftPayload("feature-cancel", "F-001"))
	mustApplyProduct(t, &product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": "feature-cancel", "draft_version": 1})

	err := applyProduct(&product, human("product-owner"), "feature.rebase", map[string]any{"feature_id": "feature-cancel", "feature_revision": 1})
	assertCode(t, err, "feature_baseline_current")
	product.CurrentDefinitionRevision = 2
	err = applyProduct(&product, human("product-owner"), "feature.rebase", map[string]any{"feature_id": "feature-cancel", "feature_revision": 1})
	assertCode(t, err, "product_baseline_unreleased")
}

func TestFeatureDraftRejectsIncompleteDecision(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	payload["decisions"] = []map[string]any{{"id": "decision-window", "title": "Cancellation deadline", "question": "When does cancellation close?", "impact": "high", "options": []any{}, "resolution": "", "rationale": "The deadline changes eligibility", "tradeoffs": []any{}, "status": "open", "source_ids": []string{"source-interview"}}}
	err := applyProduct(&product, agent("pm-agent"), "feature.discovery.replace", payload)
	assertCode(t, err, "feature_decision_options_missing")
	if len(product.Features) != 0 {
		t.Fatal("rejected decision changed the product")
	}
}

func TestFeatureInstallRequiresExactRunReleaseAndSystemActor(t *testing.T) {
	product := newProduct(t)
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", featureDraftPayload("feature-cancel", "F-001"))
	mustApplyProduct(t, &product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": "feature-cancel", "draft_version": 1})
	payload, _ := json.Marshal(map[string]any{
		"feature_id": "feature-cancel", "feature_revision": 1, "name": "Cancel booking delivery", "code": "RUN-001",
		"goal": "Ship verified booking cancellation", "target_date": "2026-10-01",
		"members": []map[string]any{{"id": "owner", "name": "Owner", "roles": []string{deliveryrun.RoleProductOwner}}, {"id": "acceptor", "name": "Acceptor", "roles": []string{deliveryrun.RoleBusinessAcceptor}}, {"id": "release", "name": "Release", "roles": []string{deliveryrun.RoleReleaseApprover}}},
	})
	run, err := lifecycle.StartDelivery(&product, "run-feature-cancel-1", delivery.Command{Actor: agent("rd-agent"), Type: "feature.delivery.start", Payload: payload}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	deployedAt := time.Now().UTC()
	gitRevision := "0123456789abcdef0123456789abcdef01234567"
	unit := &run.DeliveryUnits[0]
	unit.Phase = deliveryrun.DeliveryUnitComplete
	unit.ActiveRole = ""
	unit.IntegratedGitRevision = gitRevision
	unit.ImplementationStatus = deliveryrun.DeliveryGatePassed
	unit.VerificationStatus = deliveryrun.DeliveryGatePassed
	unit.VerificationEvidence = backendGuideEvidence("delivery_unit.verify")
	unit.VerificationEvidence.TenantID = run.TenantID
	unit.VerificationEvidence.ProductID = run.Product.ID
	unit.VerificationEvidence.FeatureRevision = run.Feature.Source.FeatureRevision
	unit.VerificationEvidence.RepositoryIdentity = "github.com/domainry/product-fixture"
	unit.VerificationEvidence.GitRevision = gitRevision
	unit.VerificationEvidence.CheckSuite = "domainry-integrated-verification"
	unit.VerificationEvidence.CheckVersion = "1"
	unit.VerificationEvidence.ExecutedBy = "integrated-verifier"
	unit.VerificationEvidence.OccurredAt = deployedAt
	unit.VerificationEvidence.EvidenceRefs = []string{"workspace:" + gitRevision + "#evidence:integrated-verification.json"}
	run.ActiveDeliveryUnitID = ""
	base := product.Revisions[len(product.Revisions)-1]
	run.ExecutableRevision = &deliveryrun.ExecutableProductRevision{
		BaseRevision: 1, TargetRevision: 2,
		Content:     delivery.ProductRevisionContent{Story: base.Story, Definition: base.Definition, Decisions: base.Decisions},
		EvidenceRef: "workspace:" + gitRevision + "#evidence:evidence/product-revision.json", CodeRevision: gitRevision,
		ModelSHA256: strings.Repeat("d", 64), RecordedBy: "rd-agent", RecordedAt: deployedAt,
	}
	for _, testCase := range run.TestCases {
		run.QualityRuns = append(run.QualityRuns, deliveryrun.QualityRun{
			ID: "quality-" + testCase.ID, GitRevision: gitRevision, TestCaseID: testCase.ID,
			Result: deliveryrun.ResultPass, Note: "Verified", EvidenceRefs: []string{"workspace:" + gitRevision + "#evidence:evidence/quality.md"},
		})
	}
	run.AcceptanceReview = &deliveryrun.AcceptanceReview{
		ID: "acceptance-1", Status: deliveryrun.AcceptanceReviewAccepted,
		CandidateGitRevision: gitRevision, EnvironmentRevision: gitRevision,
		EnvironmentRef: "acceptance://run-1", RuntimeURL: "http://127.0.0.1:3000",
		Bugs: []deliveryrun.AcceptanceBug{}, Events: []deliveryrun.AcceptanceEvent{}, OpenedAt: deployedAt,
		AcceptedBy: "m-business", AcceptedAt: &deployedAt,
	}
	run.ReleaseChecks = []deliveryrun.ReleaseCheck{{ID: "RC-01", Required: true, Status: deliveryrun.ReleaseCheckPassed}}
	run.Stage = deliveryrun.StageLive
	run.Releases = []deliveryrun.Release{{
		ID: "release-1", Version: "1.1.0", Status: deliveryrun.ReleaseLive, CodeRevision: gitRevision,
		ProductRevision: 2, ProductRevisionRef: run.ExecutableRevision.EvidenceRef, ModelSHA256: run.ExecutableRevision.ModelSHA256,
		DeploymentAttempts: []deliveryrun.DeploymentAttempt{{ID: "deploy-1", Outcome: deliveryrun.DeploymentSuccess, EnvironmentRef: "env://production", LaunchURL: "https://greenfit.example.test", ReceiptRef: "receipt://release-1", ResolvedAt: &deployedAt}},
	}}
	err = lifecycle.InstallDeliveryRun(&product, &run, agent("op-agent"), time.Now().UTC())
	assertCode(t, err, "installation_actor_invalid")
	if err := lifecycle.InstallDeliveryRun(&product, &run, domain.Actor{ID: "release-adapter", Kind: domain.ActorSystem}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if product.Features[0].Status != delivery.FeatureInstalled || product.CurrentDefinitionRevision != 2 || product.CurrentReleaseRevision != 2 || product.Status != delivery.ProductActive {
		t.Fatalf("feature was not installed into the product: %#v", product)
	}
	if len(product.Revisions) != 2 || product.Revisions[1].DeliveryRunID != run.ID || product.Revisions[1].ModelSHA256 != strings.Repeat("d", 64) {
		t.Fatalf("installation did not atomically commit the executable ProductRevision: %#v", product.Revisions)
	}
	expectedDeployment := delivery.ProductDeployment{ReleaseID: "release-1", Version: "1.1.0", EnvironmentRef: "env://production", LaunchURL: "https://greenfit.example.test", ReceiptRef: "receipt://release-1", DeployedAt: deployedAt}
	if product.CurrentDeployment == nil || *product.CurrentDeployment != expectedDeployment {
		t.Fatalf("installed product lost its deployment destination: %#v", product.CurrentDeployment)
	}
	// A new live Release can publish the same installed revision and version.
	run.Releases[0].Status = deliveryrun.ReleaseApproved
	republished := run.Releases[0]
	republished.ID = "release-2"
	republished.Status = deliveryrun.ReleaseLive
	republished.DeploymentAttempts[0].ReceiptRef = "receipt://release-2"
	run.Releases = append(run.Releases, republished)
	if err := lifecycle.InstallDeliveryRun(&product, &run, domain.Actor{ID: "release-adapter", Kind: domain.ActorSystem}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if len(product.Revisions) != 2 || product.CurrentDeployment.ReleaseID != "release-2" || product.CurrentDeployment.ReceiptRef != "receipt://release-2" {
		t.Fatalf("republishing duplicated the revision or lost the new deployment: %#v", product)
	}
	// A verified repair from the same installed Feature may advance its revision.
	run.ExecutableRevision.BaseRevision = 2
	run.ExecutableRevision.TargetRevision = 3
	run.ExecutableRevision.CodeRevision = strings.Repeat("e", 40)
	run.ExecutableRevision.EvidenceRef = "workspace:repair#evidence:product-revision"
	run.Releases[1].ProductRevision = 3
	run.Releases[1].CodeRevision = run.ExecutableRevision.CodeRevision
	run.Releases[1].ProductRevisionRef = run.ExecutableRevision.EvidenceRef
	if err := lifecycle.InstallDeliveryRun(&product, &run, domain.Actor{ID: "release-adapter", Kind: domain.ActorSystem}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if len(product.Revisions) != 3 || product.CurrentReleaseRevision != 3 {
		t.Fatalf("verified installed Feature repair did not advance the revision: %#v", product)
	}
}

func TestVerifiedExistingSourceInstallsBaselineWithoutDeployment(t *testing.T) {
	product := newProduct(t)
	sourceRevision := "workspace-" + strings.Repeat("a", 64)
	product.Engineering = delivery.ProductEngineering{
		Mode: delivery.EngineeringAdoptExistingSource, Status: delivery.EngineeringReady,
		SourceRevision: sourceRevision, SourceRef: "source://workspace-snapshot/" + sourceRevision,
	}
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", featureDraftPayload("historical-baseline", "F-001"))
	mustApplyProduct(t, &product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": "historical-baseline", "draft_version": 1})
	payload, _ := json.Marshal(map[string]any{
		"feature_id": "historical-baseline", "feature_revision": 1, "name": "Historical baseline verification", "code": "VERIFY-001",
		"goal": "Adopt the verified existing product baseline", "target_date": "2026-10-15",
		"members": []map[string]any{
			{"id": "owner", "name": "Owner", "roles": []string{deliveryrun.RoleProductOwner}},
			{"id": "development", "name": "Development", "roles": []string{deliveryrun.RoleDevelopmentLead}},
			{"id": "quality", "name": "Quality", "roles": []string{deliveryrun.RoleQualityLead}},
			{"id": "acceptor", "name": "Acceptor", "roles": []string{deliveryrun.RoleBusinessAcceptor}},
			{"id": "release", "name": "Release", "roles": []string{deliveryrun.RoleReleaseApprover}},
		},
	})
	run, err := lifecycle.StartDelivery(&product, "run-historical-baseline", delivery.Command{Actor: agent("rd-agent"), Type: "feature.delivery.start", Payload: payload}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	base := product.Revisions[len(product.Revisions)-1]
	run.Stage = deliveryrun.StageVerified
	run.ExecutableRevision = &deliveryrun.ExecutableProductRevision{
		BaseRevision: 1, TargetRevision: 2,
		Content:     delivery.ProductRevisionContent{Story: base.Story, Definition: base.Definition, Decisions: base.Decisions},
		EvidenceRef: product.Engineering.SourceRef, CodeRevision: sourceRevision,
		ModelSHA256: strings.Repeat("d", 64), RecordedBy: "rd-agent", RecordedAt: now,
	}
	run.AcceptanceReview = &deliveryrun.AcceptanceReview{
		ID: "acceptance-historical", Status: deliveryrun.AcceptanceReviewAccepted,
		CandidateGitRevision: sourceRevision, EnvironmentRevision: sourceRevision,
		EnvironmentRef: product.Engineering.SourceRef, Bugs: []deliveryrun.AcceptanceBug{}, Events: []deliveryrun.AcceptanceEvent{},
		OpenedAt: now, AcceptedBy: "acceptor", AcceptedAt: &now,
	}
	if err := lifecycle.InstallDeliveryRun(&product, &run, human("acceptor"), now); err != nil {
		t.Fatal(err)
	}
	if product.CurrentDefinitionRevision != 2 || product.CurrentReleaseRevision != 2 || product.Features[0].Status != delivery.FeatureInstalled || product.Features[0].InstalledReleaseID != "" || product.CurrentDeployment != nil || len(product.Revisions) != 2 {
		t.Fatalf("verified source baseline was not installed without deployment: %#v", product)
	}
	installed := product.Revisions[1]
	if installed.CodeRevision != sourceRevision || installed.ReleaseID != "" || installed.DeliveryRunID != run.ID {
		t.Fatalf("verified source baseline gained a synthetic release: %#v", installed)
	}
}

func backendGuideEvidence(command string) *deliveryrun.BackendGuideEvidence {
	if command != "delivery_unit.verify" {
		return nil
	}
	evidence := &deliveryrun.BackendGuideEvidence{ModelPath: "backend/model.json", ModelSHA256: strings.Repeat("d", 64)}
	evidence.SingleBackendModel = true
	evidence.StrictModelValidation = true
	evidence.CrossReferencesResolved = true
	evidence.GoBehaviorRegistry = true
	evidence.NoExecutableBehaviorJSON = true
	evidence.ProjectHTTP = true
	evidence.HandlerUnitOfWork = true
	evidence.HandlerIdempotency = true
	evidence.DefinitionsRegistered = true
	evidence.RuntimeBootstrap = true
	evidence.NoProjectSchemaSQL = true
	evidence.BackendGoModOnly = true
	evidence.NoRootGoMod = true
	evidence.NoGoWork = true
	evidence.NoCompilerBuilder = true
	evidence.NoGeneratedRuntimeContract = true
	evidence.AuthTenantPermission = true
	evidence.DataAuditPersistence = true
	evidence.EmptyDatabaseInitPassed = true
	evidence.SameModelRestartPassed = true
	evidence.IncrementalModelRestartPassed = true
	evidence.MockJourneyPassed = true
	evidence.RuntimeJourneyPassed = true
	return evidence
}

func TestFeatureDraftKeepsResolvedBusinessDecision(t *testing.T) {
	product := newProduct(t)
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", featureDraftPayload("feature-cancel", "F-001"))
	decisions := product.Features[0].Draft.Decisions
	if len(decisions) != 1 || decisions[0].Resolution != "Cancellation closes two hours before class" {
		t.Fatalf("resolved Feature decision was not retained: %#v", decisions)
	}
}

func TestFeatureSourceMustNameExactlyItsDeliveryDecisions(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	payload["source"].(map[string]any)["decision_ids"] = []string{"decision-other"}

	err := applyProduct(&product, agent("pm-agent"), "feature.discovery.replace", payload)
	assertCode(t, err, "feature_source_decision_mismatch")
}

func TestFeatureReferencesOnlyVerifiedConversationSources(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	payload["discovery"].(map[string]any)["evidence"].([]map[string]any)[0]["source_ids"] = []string{"source-unverified"}

	err := applyProduct(&product, agent("pm-agent"), "feature.discovery.replace", payload)
	assertCode(t, err, "feature_source_reference_unverified")
}

func TestFeatureDiscoveryAcceptsSourcedDomainDefinition(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	officialURL := "https://www.gov.br/receitafederal/pt-br/assuntos/aduana-e-comercio-exterior/classificacao-fiscal-de-mercadorias/ncm"
	payload["discovery"].(map[string]any)["evidence"].([]map[string]any)[0]["kind"] = "domain_definition"
	payload["discovery"].(map[string]any)["evidence"].([]map[string]any)[0]["source_ids"] = []string{officialURL}
	source := payload["source"].(map[string]any)
	source["source_ids"] = append(source["source_ids"].([]string), officialURL)

	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", payload)
	if got := product.Features[0].Draft.Discovery.Evidence[0].Kind; got != "domain_definition" {
		t.Fatalf("domain definition evidence kind was not retained: %q", got)
	}
}

func TestFeatureRevisionNormalizesCoreCollections(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	payload["decisions"] = nil
	source := payload["source"].(map[string]any)
	delete(source, "decision_ids")
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", payload)

	draft := product.Features[0].Draft
	if draft == nil || draft.Decisions == nil || draft.Sources[0].DecisionIDs == nil || draft.Discovery.Options == nil {
		t.Fatalf("Feature discovery collections must have a stable array representation: %#v", draft)
	}
	if draft.Specification.Scenarios == nil || draft.Specification.Impacts == nil || draft.Specification.Acceptance == nil {
		t.Fatalf("Feature contract collections must serialize as arrays: %#v", draft.Specification)
	}
}

func newProduct(t *testing.T) delivery.Product {
	t.Helper()
	product := newQueuedProduct(t)
	confirmInitialFeature(t, &product)
	mustApplyProduct(t, &product, agent("rd-agent"), "product.engineering.prepare.start", map[string]any{})
	mustApplyProduct(t, &product, agent("rd-agent"), "product.engineering.prepare.complete", frontendEvidence())
	systemActor := delivery.Actor{ID: "foundation-installer", Kind: delivery.ActorSystem}
	mustApplyProduct(t, &product, systemActor, "product.engineering.foundation.started", foundationStartEvidence(product))
	mustApplyProduct(t, &product, systemActor, "product.engineering.foundation.completed", foundationCompleteEvidence(product))
	product.Features = []delivery.Feature{}
	return product
}

func frontendEvidence() map[string]any {
	evidence := map[string]any{
		"code_revision": "workspace:frontend-foundation", "artifact_ref": "deck-artifact://sha256/frontend-foundation",
		"design_contract_ref": "deck-evidence://sha256/design", "login_entry": "frontend/src/pages/Login.tsx", "shell_entry": "frontend/src/AppShell.tsx", "preview_entry": "frontend/dist/index.html",
	}
	for key, value := range foundationDesignEvidence() {
		evidence[key] = value
	}
	return evidence
}

func foundationDesignEvidence() map[string]any {
	return map[string]any{
		"model": map[string]any{
			"schema_version": 1,
			"project":        map[string]any{"key": "booking", "name": "Booking product"},
			"roles":          []map[string]any{{"key": "administrator", "name": "Administrator"}},
			"objects":        []any{},
		},
		"capabilities":       []string{"report"},
		"module_deployments": []map[string]any{{"capability": "report", "mode": "module"}},
	}
}

func foundationStartEvidence(product delivery.Product) map[string]any {
	return map[string]any{
		"application_delivery_sha256": strings.Repeat("a", 64),
		"foundation_design_sha256":    product.Engineering.FoundationDesign.DesignSHA256,
		"idempotency_key":             strings.Repeat("b", 64),
	}
}

func foundationCompleteEvidence(product delivery.Product) map[string]any {
	return map[string]any{
		"application_delivery_sha256": strings.Repeat("a", 64),
		"foundation_release_sha256":   strings.Repeat("c", 64),
		"foundation_package_sha256":   strings.Repeat("d", 64),
		"model_sha256":                product.Engineering.FoundationDesign.ModelSHA256,
		"idempotency_key":             strings.Repeat("b", 64),
		"code_revision":               strings.Repeat("1", 40),
		"verification_sha256":         strings.Repeat("2", 64),
		"identity_baseline_result":    "passed",
	}
}

func confirmInitialFeature(t *testing.T, product *delivery.Product) {
	t.Helper()
	mustApplyProduct(t, product, agent("pm-agent"), "feature.discovery.replace", featureDraftPayload("feature-initial", "INIT-001"))
	mustApplyProduct(t, product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": "feature-initial", "draft_version": 1})
}

func newQueuedProduct(t *testing.T) delivery.Product {
	t.Helper()
	payload := map[string]any{
		"name": "Booking product", "code": "BOOKING", "goal": "Make the booking process operational", "industry": "Fitness and wellness",
		"engineering": map[string]any{"mode": "initialize", "source_revision": "", "source_ref": ""},
		"story":       map[string]any{"title": "Booking product", "summary": "Manage bookings consistently", "narrative": "A member requests a booking, and the location confirms capacity and completes the service."},
		"definition":  map[string]any{"schema_version": 2, "actors": []any{}, "scenarios": []any{}, "objects": []any{}, "rules": []any{}, "exceptions": []any{}, "actions": []any{}, "pages": []any{}, "access": map[string]any{}, "integrations": []any{}, "automations": []any{}, "configuration": []any{}, "quality_constraints": []any{}},
		"decisions":   []any{},
	}
	raw, _ := json.Marshal(payload)
	product, err := delivery.NewProduct("tenant-1", "product-booking", delivery.Command{
		Actor: human("product-owner"), Type: "product.create", Payload: raw,
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return product
}

func featureDraftPayload(featureID, code string) map[string]any {
	return map[string]any{
		"feature_id": featureID, "code": code, "title": "Booking cancellation", "summary": "Members can cancel a booking",
		"priority": "high", "baseline_product_revision": 1,
		"discovery": map[string]any{
			"focus":       map[string]any{"topic": "Booking cancellation", "scenario_id": "discovery-cancel", "dialogue_move": "summarize_and_confirm", "rationale": "The real cancellation flow and deadline are confirmed"},
			"evidence":    []map[string]any{{"id": "evidence-cancel", "kind": "fact", "statement": "Members need to cancel bookings they cannot attend", "status": "confirmed", "source_ids": []string{"source-interview"}, "related_ids": []string{"cancel-booking"}}},
			"scenarios":   []map[string]any{{"id": "discovery-cancel", "title": "Member cancels an eligible booking", "actor_ids": []string{"member"}, "trigger": "The member can no longer attend", "current_flow": []string{"Contact the location"}, "pain_points": []string{"Capacity remains held"}, "target_outcome": "Release capacity safely", "failure_modes": []string{"Late cancellation"}, "status": "confirmed"}},
			"assumptions": []any{}, "conflicts": []any{}, "options": []any{}, "open_questions": []any{},
		},
		"specification": map[string]any{
			"intent": map[string]any{
				"problem": "Members need to release bookings they cannot attend", "desired_outcome": "Release capacity safely",
				"success_measures": []string{"Capacity is released for every accepted cancellation"},
			},
			"scope": map[string]any{"in": []string{"Cancel active bookings"}, "out": []string{"Refund processing"}},
			"scenarios": []map[string]any{{
				"id": "cancel-booking", "title": "Cancel an eligible booking", "actor_ids": []string{"member"},
				"trigger": "A member can no longer attend", "preconditions": []string{"The booking is active"},
				"main_flow": []string{"Open booking", "Confirm cancellation"}, "alternate_flows": []string{"Reject late cancellation"},
				"outcome": "The booking is cancelled and capacity is released",
			}},
			"impacts": []map[string]any{{
				"id": "impact-cancel", "operation": "add", "target_kind": "action", "target_id": "booking.cancel",
				"summary": "Add cancellation to Booking", "details": []string{"Transition active bookings to cancelled", "Release reserved capacity"},
			}},
			"authorization": map[string]any{
				"mode": "establish_baseline", "authentication": "required", "permission_model": "fixed",
				"roles":                []map[string]any{{"id": "member", "name": "Member", "actor_ids": []string{"member"}, "responsibilities": []string{"Manage personal bookings"}, "capabilities": []string{"Cancel eligible bookings"}, "data_scopes": []string{"Own bookings"}, "source_ids": []string{"source-interview"}}},
				"grants":               []map[string]any{{"id": "grant-cancel", "role_ids": []string{"member"}, "capability_id": "booking.cancel", "capability": "Cancel an eligible booking", "scenario_ids": []string{"cancel-booking"}, "action_ids": []string{"booking.cancel"}, "data_scopes": []string{"Own bookings"}, "conditions": []string{"Before the cancellation cutoff"}}},
				"permission_admin_ids": []string{}, "assignment_rules": []string{},
			},
			"acceptance": []map[string]any{{
				"id": "accept-cancel", "title": "Eligible cancellation releases capacity",
				"given": []string{"An active booking exists before the deadline"}, "when": "The owning member cancels the booking",
				"then": []string{"The booking becomes cancelled", "The reserved capacity is released"},
			}},
		},
		"decisions": []map[string]any{{
			"id": "decision-window", "title": "Cancellation deadline", "question": "When does cancellation close?", "impact": "high",
			"options":               []map[string]any{{"id": "two-hours", "label": "Two hours", "description": "Close normal cancellation two hours before class"}, {"id": "four-hours", "label": "Four hours", "description": "Close normal cancellation four hours before class"}},
			"recommended_option_id": "two-hours", "selected_option_id": "two-hours", "resolution": "Cancellation closes two hours before class",
			"rationale": "The shared cutoff protects capacity while allowing member changes", "tradeoffs": []string{"A shorter cutoff gives the location less recovery time"},
			"status": "resolved", "source_ids": []string{"source-interview"},
		}},
		"source": map[string]any{"conversation_id": "conversation-cancel", "run_id": "run-cancel-1", "source_ids": []string{"source-interview"}, "decision_ids": []string{"decision-window"}},
	}
}

func TestEveryFeatureRequiresExplicitAuthorization(t *testing.T) {
	product := newProduct(t)
	first := featureDraftPayload("feature-cancel", "F-001")
	firstSpecification := first["specification"].(map[string]any)
	delete(firstSpecification, "authorization")
	setOpenQuestion(first, "Which roles may use the Product and what may each role do?")
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", first)
	if draft := product.Features[0].Draft; draft == nil || !contains(draft.Readiness.BlockingSections, "authorization") {
		t.Fatalf("the first Feature did not require an authorization baseline: %#v", draft)
	}

	complete := featureDraftPayload("feature-cancel", "F-001")
	source := complete["source"].(map[string]any)
	source["run_id"] = "run-cancel-2"
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", complete)
	mustApplyProduct(t, &product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": "feature-cancel", "draft_version": 2})

	second := featureDraftPayload("feature-reschedule", "F-002")
	secondSpecification := second["specification"].(map[string]any)
	authorization := secondSpecification["authorization"].(map[string]any)
	authorization["mode"] = "feature_delta"
	authorization["authentication"] = ""
	authorization["permission_model"] = ""
	authorization["roles"] = []any{}
	authorization["grants"] = []any{}
	setOpenQuestion(second, "Which existing roles may use the rescheduling capability?")
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", second)
	if draft := product.Features[1].Draft; draft == nil || !contains(draft.Readiness.BlockingSections, "authorization") {
		t.Fatalf("a later Feature did not require capability grants: %#v", draft)
	}
}

func TestSourceReconstructedFeatureCannotBecomeReadyWithoutCompleteMappedCoverage(t *testing.T) {
	product := newProduct(t)
	workspaceSource := "source://workspace-snapshot/revision-source-1"
	incomplete := featureDraftPayload("feature-source", "F-001")
	incompleteSource := incomplete["source"].(map[string]any)
	incompleteSource["source_ids"] = []string{"source-interview", workspaceSource}
	err := applyProduct(&product, agent("pm-agent"), "feature.discovery.replace", incomplete)
	domainError, ok := err.(*delivery.Error)
	if !ok || domainError.Code != "feature_source_coverage_required" {
		t.Fatalf("workspace source without coverage was not rejected: %#v", err)
	}

	coverage := map[string]any{
		"source_id": workspaceSource,
		"status":    "incomplete",
		"areas": []map[string]any{{
			"id": "booking-cancellation", "title": "Booking cancellation", "summary": "The current source defines the booking cancellation journey and its user-visible outcome.", "kind": "workflow",
			"source_paths": []string{"backend/model.json", "frontend/src/pages/Bookings.tsx"},
			"findings": []map[string]any{
				{"source_path": "backend/model.json", "summary": "Defines cancellation actions, permissions, and persistent booking state.", "status": "confirmed", "supporting_paths": []string{}},
				{"source_path": "frontend/src/pages/Bookings.tsx", "summary": "Exposes the guarded cancellation interaction and resulting status to the user.", "status": "confirmed", "supporting_paths": []string{}},
			},
			"primary_scenario_id": "cancel-booking", "primary_impact_id": "impact-cancel", "primary_acceptance_id": "accept-cancel",
			"scenario_ids": []string{"cancel-booking"}, "impact_ids": []string{"impact-cancel"},
			"grant_ids": []string{"grant-cancel"}, "acceptance_ids": []string{"accept-cancel"},
			"status": "covered",
		}},
	}
	checkpoint := featureDraftPayload("feature-source", "F-001")
	checkpointSource := checkpoint["source"].(map[string]any)
	checkpointSource["run_id"] = "run-source-2"
	checkpointSource["source_ids"] = []string{"source-interview", workspaceSource}
	checkpoint["source_coverage"] = coverage
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", checkpoint)
	checkpointDraft := product.Features[0].Draft
	if checkpointDraft == nil || checkpointDraft.Readiness.Status != "shaping" || checkpointDraft.NextQuestion != "" || !contains(checkpointDraft.Readiness.BlockingSections, "source_coverage") {
		t.Fatalf("incomplete source checkpoint was not saved for automatic continuation: %#v", checkpointDraft)
	}

	complete := featureDraftPayload("feature-source", "F-001")
	completeSource := complete["source"].(map[string]any)
	completeSource["run_id"] = "run-source-3"
	completeSource["source_ids"] = []string{"source-interview", workspaceSource}
	coverage["status"] = "complete"
	complete["source_coverage"] = coverage

	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", complete)
	draft := product.Features[0].Draft
	if draft == nil || draft.Readiness.Status != "ready" || draft.SourceCoverage == nil {
		t.Fatalf("complete source coverage did not become reviewable: %#v", draft)
	}

	draft.SourceCoverage = nil
	projection := delivery.ProductProjectionFor(product)
	projectedDraft := projection.Product.Features[0].Draft
	if projectedDraft == nil || projectedDraft.Readiness.Status != "shaping" || !contains(projectedDraft.Readiness.BlockingSections, "source_coverage") {
		t.Fatalf("projection exposed stale source readiness: %#v", projectedDraft)
	}
	if hasAction(projection.AvailableActions, "feature.confirm", "feature-source", delivery.ActorHuman) {
		t.Fatalf("projection exposed confirmation without source coverage: %#v", projection.AvailableActions)
	}
	err = applyProduct(&product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": "feature-source", "draft_version": draft.Version})
	domainError, ok = err.(*delivery.Error)
	if !ok || domainError.Code != "feature_source_coverage_required" {
		t.Fatalf("confirmation accepted stale source readiness: %#v", err)
	}
}

func TestFeatureDeleteRequiresHumanAndOnlyRemovesDraft(t *testing.T) {
	product := newProduct(t)
	draft := featureDraftPayload("feature-draft", "F-001")
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", draft)
	if !hasAction(delivery.ProductProjectionFor(product).AvailableActions, "feature.delete", "feature-draft", delivery.ActorHuman) {
		t.Fatalf("draft Feature did not expose human deletion: %#v", delivery.ProductProjectionFor(product).AvailableActions)
	}

	err := applyProduct(&product, agent("pm-agent"), "feature.delete", map[string]any{"feature_id": "feature-draft"})
	domainError, ok := err.(*delivery.Error)
	if !ok || domainError.Code != "human_confirmation_required" {
		t.Fatalf("expected human deletion requirement, got %#v", err)
	}

	mustApplyProduct(t, &product, human("product-owner"), "feature.delete", map[string]any{"feature_id": "feature-draft"})
	if !reflect.DeepEqual(product.Features, []delivery.Feature{}) {
		t.Fatalf("draft Feature was not removed: %#v", product.Features)
	}

	confirmed := featureDraftPayload("feature-confirmed", "F-001")
	mustApplyProduct(t, &product, agent("pm-agent"), "feature.discovery.replace", confirmed)
	mustApplyProduct(t, &product, human("product-owner"), "feature.confirm", map[string]any{"feature_id": "feature-confirmed", "draft_version": 1})
	if hasAction(delivery.ProductProjectionFor(product).AvailableActions, "feature.delete", "feature-confirmed", delivery.ActorHuman) {
		t.Fatalf("confirmed Feature exposed deletion: %#v", delivery.ProductProjectionFor(product).AvailableActions)
	}
	confirmedBefore := product.Features[0]
	err = applyProduct(&product, human("product-owner"), "feature.delete", map[string]any{"feature_id": "feature-confirmed"})
	domainError, ok = err.(*delivery.Error)
	if !ok || domainError.Code != "feature_not_draft" {
		t.Fatalf("expected confirmed Feature deletion to fail, got %#v", err)
	}
	if !reflect.DeepEqual(product.Features, []delivery.Feature{confirmedBefore}) {
		t.Fatalf("rejected deletion changed the confirmed Feature: %#v", product.Features)
	}
}

func TestFeatureAuthorizationUnknownScenarioIdentifiesGrantAndScenario(t *testing.T) {
	product := newProduct(t)
	payload := featureDraftPayload("feature-cancel", "F-001")
	specification := payload["specification"].(map[string]any)
	authorization := specification["authorization"].(map[string]any)
	grants := authorization["grants"].([]map[string]any)
	grants[0]["scenario_ids"] = []string{"missing-scenario"}

	err := applyProduct(&product, agent("pm-agent"), "feature.discovery.replace", payload)
	domainError, ok := err.(*delivery.Error)
	if !ok {
		t.Fatalf("expected Delivery error, got %#v", err)
	}
	if domainError.Code != "feature_authorization_scenario_unknown" {
		t.Fatalf("unexpected error code: %#v", domainError)
	}
	want := map[string]any{"grant_id": "grant-cancel", "scenario_id": "missing-scenario"}
	if !reflect.DeepEqual(domainError.Details, want) {
		t.Fatalf("unexpected error details: %#v", domainError.Details)
	}
}

func TestProductDeleteRequiresHumanAndExposesRecoverableRestore(t *testing.T) {
	product := newProduct(t)
	err := applyProduct(&product, agent("rd-agent"), "product.delete", map[string]any{})
	domainError, ok := err.(*delivery.Error)
	if !ok || domainError.Code != "human_confirmation_required" {
		t.Fatalf("expected human deletion requirement, got %#v", err)
	}

	mustApplyProduct(t, &product, human("product-owner"), "product.delete", map[string]any{})
	if product.Status != delivery.ProductArchived {
		t.Fatalf("expected archived Product, got %q", product.Status)
	}
	actions := delivery.ProductProjectionFor(product).AvailableActions
	if len(actions) != 1 || actions[0].Command != "product.restore" || actions[0].ActorKind != delivery.ActorHuman {
		t.Fatalf("archived Product did not expose only human restore: %#v", actions)
	}

	err = applyProduct(&product, agent("rd-agent"), "product.restore", map[string]any{})
	domainError, ok = err.(*delivery.Error)
	if !ok || domainError.Code != "human_confirmation_required" {
		t.Fatalf("expected human restore requirement, got %#v", err)
	}
	mustApplyProduct(t, &product, human("product-owner"), "product.restore", map[string]any{})
	if product.Status != delivery.ProductShaping {
		t.Fatalf("expected restored shaping Product, got %q", product.Status)
	}
	if !hasAction(delivery.ProductProjectionFor(product).AvailableActions, "product.delete", product.ID, delivery.ActorHuman) {
		t.Fatalf("restored Product did not regain active actions: %#v", delivery.ProductProjectionFor(product).AvailableActions)
	}
}

func TestRestoreReturnsInstalledProductToActiveStatus(t *testing.T) {
	product := newProduct(t)
	product.CurrentDefinitionRevision = 2
	product.CurrentReleaseRevision = 2
	product.Status = delivery.ProductArchived

	mustApplyProduct(t, &product, human("product-owner"), "product.restore", map[string]any{})

	if product.Status != delivery.ProductActive {
		t.Fatalf("expected restored active Product, got %q", product.Status)
	}
}

func setOpenQuestion(payload map[string]any, question string) {
	discovery := payload["discovery"].(map[string]any)
	discovery["open_questions"] = []map[string]any{{
		"id": "question-next", "question": question, "kind": "clarify_business_rule",
		"blocks": []string{"feature-confirmation"},
		"impact": "high", "uncertainty": "high", "dependency": "high", "answer_cost": "low",
		"priority_score": 90, "priority_reason": "Blocks Feature confirmation", "status": "open",
	}}
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func hasAction(actions []delivery.AvailableAction, command, targetID string, actor delivery.ActorKind) bool {
	for _, action := range actions {
		if action.Command == command && action.TargetID == targetID && action.ActorKind == actor {
			return true
		}
	}
	return false
}

func mustApplyProduct(t *testing.T, product *delivery.Product, actor delivery.Actor, commandType string, payload any) {
	t.Helper()
	if err := applyProduct(product, actor, commandType, payload); err != nil {
		t.Fatalf("%s failed: %v", commandType, err)
	}
}

func applyProduct(product *delivery.Product, actor delivery.Actor, commandType string, payload any) error {
	raw, _ := json.Marshal(payload)
	return delivery.ApplyProduct(product, delivery.Command{Actor: actor, Type: commandType, Payload: raw}, time.Now().UTC())
}

func human(id string) delivery.Actor { return delivery.Actor{ID: id, Kind: delivery.ActorHuman} }
func agent(id string) delivery.Actor { return delivery.Actor{ID: id, Kind: delivery.ActorAgent} }

func assertCode(t *testing.T, err error, expected string) {
	t.Helper()
	domainError, ok := err.(*delivery.Error)
	if !ok || domainError.Code != expected {
		t.Fatalf("expected error %q, got %#v", expected, err)
	}
}
