package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/domainry/domainry-delivery/internal/application"
	delivery "github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/conversation"
	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
	productdomain "github.com/domainry/domainry-delivery/internal/domain/product"
	"github.com/domainry/domainry-delivery/internal/testfixture"
	"github.com/domainry/domainry-delivery/internal/utcjson"
	_ "modernc.org/sqlite"
)

const verifiedGitRevision = "0123456789abcdef0123456789abcdef01234567"

func storeBackendGuideEvidence(run deliveryrun.DeliveryRun, actor delivery.Actor, command, revision string) map[string]any {
	evidence := map[string]any{
		"tenant_id": run.TenantID, "product_id": run.Product.ID, "feature_revision": run.Feature.Source.FeatureRevision,
		"repository_identity": "github.com/domainry/product-fixture", "git_revision": revision,
		"check_suite": "plane-backend-guide", "check_version": "1", "executed_by": actor.ID, "occurred_at": time.Now().UTC(),
		"evidence_refs": []string{"workspace:" + revision + "#evidence:backend-guide.json"},
		"model_path":    "backend/model.json", "model_sha256": strings.Repeat("d", 64),
	}
	if command != "delivery_unit.verify" {
		return nil
	}
	evidence["single_backend_model"] = true
	evidence["strict_model_validation"] = true
	evidence["cross_references_resolved"] = true
	evidence["go_behavior_registry"] = true
	evidence["no_executable_behavior_json"] = true
	evidence["project_http"] = true
	evidence["handler_unit_of_work"] = true
	evidence["handler_idempotency"] = true
	evidence["definitions_registered"] = true
	evidence["runtime_bootstrap"] = true
	evidence["no_project_schema_sql"] = true
	evidence["backend_go_mod_only"] = true
	evidence["no_root_go_mod"] = true
	evidence["no_go_work"] = true
	evidence["no_compiler_builder"] = true
	evidence["no_generated_runtime_contract"] = true
	evidence["auth_tenant_permission"] = true
	evidence["data_audit_persistence"] = true
	evidence["empty_database_init_passed"] = true
	evidence["same_model_restart_passed"] = true
	evidence["incremental_model_restart_passed"] = true
	evidence["mock_journey_passed"] = true
	evidence["runtime_journey_passed"] = true
	return evidence
}

func TestCommandReceiptIsIdempotentAndRevisionIsOptimistic(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	service := application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store})
	ctx := context.Background()
	seed := testfixture.DemoDeliveryRun(time.Now().UTC())
	seedRun(t, store, seed)
	actor := delivery.Actor{ID: "rd-agent", Kind: delivery.ActorAgent}
	dispatchContext := application.WithTrustedPrincipal(ctx, testfixture.DemoTenantID, actor, application.PermissionDeliveryRunWrite)
	command := delivery.Command{
		ClientID:         "client-once",
		ExpectedRevision: 1,
		Actor:            actor,
		Type:             "delivery_unit.implementation.complete",
		Payload:          json.RawMessage(`{"delivery_unit_id":"F-001","phase":"implementation","git_revision":"0123456","summary":"integrated implementation completed","evidence_refs":["workspace:0123456#evidence:implementation.json"]}`),
	}
	first, err := service.Dispatch(dispatchContext, testfixture.DemoTenantID, testfixture.DemoDeliveryRunID, command)
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.Dispatch(dispatchContext, testfixture.DemoTenantID, testfixture.DemoDeliveryRunID, command)
	if err != nil {
		t.Fatal(err)
	}
	if first.Revision != 2 || second.Revision != 2 || second.DeliveryUnits[0].Phase != deliveryrun.DeliveryUnitVerification {
		t.Fatalf("idempotent retry changed state: first=%d second=%d", first.Revision, second.Revision)
	}
	progress := delivery.Command{
		ClientID: "client-progress", ExpectedRevision: 2,
		Actor: delivery.Actor{ID: "integrated-verifier", Kind: delivery.ActorSystem}, Type: "delivery_unit.gap.report",
		Payload: json.RawMessage(`{"delivery_unit_id":"F-001","phase":"verification","git_revision":"0123456","summary":"verification needs a repair","evidence_refs":["workspace:0123456#evidence:verification.json"],"failure_owner":"engineer","diagnostics":[{"code":"verification_failed","severity":"error","path":"/","message":"repair required","owner":"engineer","category":"contract"}]}`),
	}
	systemContext := application.WithTrustedPrincipal(ctx, testfixture.DemoTenantID, progress.Actor, application.PermissionDeploymentRecord)
	current, err := service.Dispatch(systemContext, testfixture.DemoTenantID, testfixture.DemoDeliveryRunID, progress)
	if err != nil {
		t.Fatal(err)
	}
	if current.Revision != 3 || current.DeliveryUnits[0].Phase != deliveryrun.DeliveryUnitImplementation {
		t.Fatalf("progress command did not advance current state: %#v", current)
	}
	lateReplay, err := service.Dispatch(dispatchContext, testfixture.DemoTenantID, testfixture.DemoDeliveryRunID, command)
	if err != nil {
		t.Fatal(err)
	}
	if lateReplay.Revision != first.Revision || lateReplay.DeliveryUnits[0].Phase != deliveryrun.DeliveryUnitVerification {
		t.Fatalf("late replay was rebuilt from current state instead of the original receipt: %#v", lateReplay)
	}
	changedFingerprint := command
	changedFingerprint.Payload = json.RawMessage(`{"delivery_unit_id":"F-001","phase":"implementation","git_revision":"0123456","summary":"different content","evidence_refs":["workspace:0123456#evidence:implementation.json"]}`)
	_, err = service.Dispatch(dispatchContext, testfixture.DemoTenantID, testfixture.DemoDeliveryRunID, changedFingerprint)
	domainError, ok := err.(*delivery.Error)
	if !ok || domainError.Code != "idempotency_key_reused" {
		t.Fatalf("expected changed fingerprint conflict, got %#v", err)
	}
	stale := command
	stale.ClientID = "client-stale"
	stale.Type = "delivery_unit.implementation.complete"
	_, err = service.Dispatch(dispatchContext, testfixture.DemoTenantID, testfixture.DemoDeliveryRunID, stale)
	domainError, ok = err.(*delivery.Error)
	if !ok || domainError.Code != "revision_conflict" {
		t.Fatalf("expected revision conflict, got %#v", err)
	}
}

func TestListDeliveryRunSummariesReadsTheBatchedTenantProjection(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	run := testfixture.DemoDeliveryRun(time.Now().UTC())
	seedRun(t, store, run)

	summaries, err := store.ListDeliveryRunSummaries(t.Context(), run.TenantID, run.Product.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 1 {
		t.Fatalf("expected one DeliveryRun summary, got %#v", summaries)
	}
	summary := summaries[0]
	if summary.ID != run.ID || summary.Revision != run.Revision || summary.Feature.ID != run.Feature.ID {
		t.Fatalf("summary lost persisted DeliveryRun identity: %#v", summary)
	}
	if summary.Progress.DeliveryUnitsTotal != len(run.DeliveryUnits) {
		t.Fatalf("summary did not read batched DeliveryUnits: %#v", summary.Progress)
	}

	missing, err := store.ListDeliveryRunSummaries(t.Context(), run.TenantID, "another-product")
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 {
		t.Fatalf("product filter returned another Product's runs: %#v", missing)
	}
}

func TestProductCommandsAreIdempotentAndRevisionFenced(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	service := application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store})
	ctx := application.WithTrustedPrincipal(
		context.Background(), "tenant-1", delivery.Actor{ID: "owner", Kind: delivery.ActorHuman},
		application.PermissionProductRead, application.PermissionProductWrite,
	)
	createPayload, _ := json.Marshal(map[string]any{
		"name": "Booking Product", "code": "BOOKING", "goal": "Make booking operations executable", "industry": "Fitness and wellness",
		"engineering": map[string]any{"mode": "initialize", "source_revision": "", "source_ref": ""},
		"story":       map[string]any{"title": "Booking Product", "summary": "Unified booking", "narrative": "A member books a session, and the location confirms and fulfills it."},
		"definition":  map[string]any{"schema_version": 2, "actors": []any{}, "scenarios": []any{}, "objects": []any{}, "rules": []any{}, "exceptions": []any{}, "actions": []any{}, "pages": []any{}, "access": map[string]any{}, "integrations": []any{}, "automations": []any{}, "configuration": []any{}, "quality_constraints": []any{}},
		"decisions":   []any{},
	})
	create := delivery.Command{
		ClientID: "create-once", ExpectedRevision: 0, Actor: delivery.Actor{ID: "owner", Kind: delivery.ActorHuman},
		Type: "product.create", Payload: createPayload,
	}
	first, err := service.DispatchProduct(ctx, "tenant-1", "product-1", create)
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.DispatchProduct(ctx, "tenant-1", "product-1", create)
	if err != nil {
		t.Fatal(err)
	}
	if first.Revision != 1 || second.Revision != 1 {
		t.Fatalf("idempotent product create changed revision: first=%d second=%d", first.Revision, second.Revision)
	}
	products, err := service.ListProducts(ctx, "tenant-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(products) != 1 || products[0].ID != "product-1" {
		t.Fatalf("created product is not listed: %#v", products)
	}
	duplicateCode := create
	duplicateCode.ClientID = "create-duplicate-code"
	_, err = service.DispatchProduct(ctx, "tenant-1", "product-2", duplicateCode)
	domainError, ok := err.(*delivery.Error)
	if !ok || domainError.Code != "product_code_duplicate" {
		t.Fatalf("expected duplicate product code error, got %#v", err)
	}

	stale := create
	stale.ClientID = "stale-product-command"
	stale.Type = "feature.confirm"
	stale.Payload = json.RawMessage(`{"feature_id":"missing","feature_revision":1}`)
	_, err = service.DispatchProduct(ctx, "tenant-1", "product-1", stale)
	domainError, ok = err.(*delivery.Error)
	if !ok || domainError.Code != "revision_conflict" {
		t.Fatalf("expected product revision conflict, got %#v", err)
	}

	deleted, err := service.DispatchProduct(ctx, "tenant-1", "product-1", delivery.Command{
		ClientID: "delete-product", ExpectedRevision: 1, Type: "product.delete", Payload: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if deleted.Status != productdomain.ProductArchived {
		t.Fatalf("expected archived Product, got %q", deleted.Status)
	}
	products, err = service.ListProducts(ctx, "tenant-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(products) != 0 {
		t.Fatalf("deleted Product is still visible: %#v", products)
	}
	_, err = service.GetProduct(ctx, "tenant-1", "product-1")
	domainError, ok = err.(*delivery.Error)
	if !ok || domainError.Code != "not_found" {
		t.Fatalf("expected deleted Product to be hidden, got %#v", err)
	}
	retained, err := store.GetProduct(ctx, "tenant-1", "product-1")
	if err != nil {
		t.Fatal(err)
	}
	if retained.Status != productdomain.ProductArchived || retained.ID != "product-1" {
		t.Fatalf("logical deletion did not retain the Product: %#v", retained)
	}
	replacementCreate := create
	replacementCreate.ClientID = "create-replacement"
	replacement, err := service.DispatchProduct(ctx, "tenant-1", "product-2", replacementCreate)
	if err != nil {
		t.Fatal(err)
	}
	if replacement.Code != retained.Code {
		t.Fatalf("replacement did not reuse the archived Product code: %#v", replacement)
	}
	_, err = service.DispatchProduct(ctx, "tenant-1", "product-1", delivery.Command{
		ClientID: "restore-conflicting-product", ExpectedRevision: retained.Revision, Type: "product.restore", Payload: json.RawMessage(`{}`),
	})
	domainError, ok = err.(*delivery.Error)
	if !ok || domainError.Code != "product_code_duplicate" {
		t.Fatalf("expected active replacement to prevent restore, got %#v", err)
	}
	_, err = service.DispatchProduct(ctx, "tenant-1", "product-2", delivery.Command{
		ClientID: "delete-replacement", ExpectedRevision: replacement.Revision, Type: "product.delete", Payload: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	restored, err := service.DispatchProduct(ctx, "tenant-1", "product-1", delivery.Command{
		ClientID: "restore-product", ExpectedRevision: retained.Revision, Type: "product.restore", Payload: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if restored.Status != productdomain.ProductShaping {
		t.Fatalf("restored Product has unexpected status: %#v", restored)
	}
	products, err = service.ListProducts(ctx, "tenant-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(products) != 1 || products[0].ID != "product-1" {
		t.Fatalf("restored Product is not visible: %#v", products)
	}
}

func TestFeatureDeletePersistsAcrossReloadAndRetainsConversationArchive(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	service := application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store})
	product := testfixture.DemoProduct(time.Now().UTC())
	deletedFeature := &product.Features[0]
	deletedFeature.Status = productdomain.FeatureDraft
	deletedFeature.CurrentRevision = 0
	deletedFeature.ConfirmedRevision = 0
	deletedFeature.DeliverySequence = 0
	deletedFeature.QueuedAt = nil
	deletedFeature.Revisions = []productdomain.FeatureRevision{}
	deletedFeature.Draft = &productdomain.FeatureDraftState{Version: 1, Title: "Draft cancellation"}
	deletedFeatureID := deletedFeature.ID
	seedProduct(t, store, product)

	message := conversation.Message{
		ID: "message-1", ConversationID: conversation.ConversationID(product.TenantID, product.ID, deletedFeatureID),
		TurnID: "turn-1", Role: "user", Text: "Keep this archived requirement evidence.", AttachmentIDs: []string{},
		CreatedBy: "owner", DeviceID: "device-1", CreatedAt: time.Now().UTC().UnixMilli(),
	}
	if _, err := store.PutMessage(t.Context(), product.TenantID, product.ID, deletedFeatureID, message); err != nil {
		t.Fatal(err)
	}

	ctx := application.WithTrustedPrincipal(
		context.Background(), product.TenantID, delivery.Actor{ID: "owner", Kind: delivery.ActorHuman},
		application.PermissionProductRead, application.PermissionProductWrite,
	)
	updated, err := service.DispatchProduct(ctx, product.TenantID, product.ID, delivery.Command{
		ClientID: "delete-feature", ExpectedRevision: product.Revision,
		Type: "feature.delete", Payload: json.RawMessage(`{"feature_id":"F-001"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := store.GetProduct(t.Context(), product.TenantID, product.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reloaded.Features, updated.Features) {
		t.Fatalf("deleted Feature returned after reload: got %#v, want %#v", reloaded.Features, updated.Features)
	}

	archived, err := store.ListMessages(t.Context(), product.TenantID, product.ID, deletedFeatureID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	message.SourceID = conversation.SourceID(message.ConversationID, message.ID)
	if !reflect.DeepEqual(archived.Messages, []conversation.Message{message}) {
		t.Fatalf("Feature conversation archive changed during deletion: got %#v, want %#v", archived.Messages, []conversation.Message{message})
	}
}

func TestFeatureMessagePaginationUsesAutoIncrementID(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	tenantID, productID, featureID := "tenant-cursor", "product-cursor", "feature-cursor"
	conversationID := conversation.ConversationID(tenantID, productID, featureID)
	for index, messageID := range []string{"message-z", "message-a", "message-m"} {
		message := conversation.Message{
			ID: messageID, ConversationID: conversationID, TurnID: "turn-" + messageID,
			Role: "user", Text: messageID, AttachmentIDs: []string{}, CreatedBy: "owner", DeviceID: "device",
			CreatedAt: int64(300 - index),
		}
		if _, err := store.PutMessage(t.Context(), tenantID, productID, featureID, message); err != nil {
			t.Fatal(err)
		}
	}
	first, err := store.ListMessages(t.Context(), tenantID, productID, featureID, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !first.HasMore || first.NextAfterID < 1 || len(first.Messages) != 2 || first.Messages[0].ID != "message-z" || first.Messages[1].ID != "message-a" {
		t.Fatalf("first page=%#v", first)
	}
	second, err := store.ListMessages(t.Context(), tenantID, productID, featureID, first.NextAfterID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if second.HasMore || second.NextAfterID != 0 || len(second.Messages) != 1 || second.Messages[0].ID != "message-m" {
		t.Fatalf("second page=%#v", second)
	}
}

func TestFoundationCommandsRequireSystemDeploymentPermissionAndPersistEvidence(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	service := application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store})
	createPayload, _ := json.Marshal(map[string]any{
		"name": "Foundation Product", "code": "FOUNDATION", "goal": "Verify initialization", "industry": "Software",
		"engineering": map[string]any{"mode": "initialize", "source_revision": "", "source_ref": ""},
		"story":       map[string]any{"title": "Foundation Product", "summary": "Verified initialization", "narrative": "A product repository is initialized and verified before Feature delivery."},
		"definition":  map[string]any{"schema_version": 2, "actors": []any{}, "scenarios": []any{}, "objects": []any{}, "rules": []any{}, "exceptions": []any{}, "actions": []any{}, "pages": []any{}, "access": map[string]any{}, "integrations": []any{}, "automations": []any{}, "configuration": []any{}, "quality_constraints": []any{}},
		"decisions":   []any{},
	})
	humanContext := application.WithTrustedPrincipal(
		context.Background(), "tenant-1", delivery.Actor{ID: "owner", Kind: delivery.ActorHuman},
		application.PermissionProductRead, application.PermissionProductWrite,
	)
	product, err := service.DispatchProduct(humanContext, "tenant-1", "product-foundation", delivery.Command{
		ClientID: "create-foundation", ExpectedRevision: 0, Type: "product.create", Payload: createPayload,
	})
	if err != nil {
		t.Fatal(err)
	}
	agentContext := application.WithTrustedPrincipal(
		context.Background(), "tenant-1", delivery.Actor{ID: "rd-agent", Kind: delivery.ActorAgent},
		application.PermissionProductWrite,
	)
	initialFeaturePayload, _ := json.Marshal(testfixture.InitialFeatureCommandPayload("tenant-1", product.ID))
	product, err = service.DispatchProduct(agentContext, "tenant-1", product.ID, delivery.Command{
		ClientID: "initial-feature", ExpectedRevision: product.Revision, Type: "feature.discovery.replace", Payload: initialFeaturePayload,
	})
	if err != nil {
		t.Fatal(err)
	}
	product, err = service.DispatchProduct(humanContext, "tenant-1", product.ID, delivery.Command{
		ClientID: "confirm-initial-feature", ExpectedRevision: product.Revision, Type: "feature.confirm", Payload: json.RawMessage(`{"feature_id":"feature-initial","draft_version":1}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	product, err = service.DispatchProduct(agentContext, "tenant-1", product.ID, delivery.Command{
		ClientID: "engineering-start", ExpectedRevision: product.Revision, Type: "product.engineering.prepare.start", Payload: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	preparationPayload, _ := json.Marshal(map[string]any{
		"code_revision": "workspace:frontend", "artifact_ref": "artifact://frontend", "design_contract_ref": "evidence://design",
		"login_entry": "frontend/login.tsx", "shell_entry": "frontend/shell.tsx", "preview_entry": "frontend/dist/index.html",
		"model": map[string]any{
			"schema_version": 1,
			"project":        map[string]any{"key": "foundation", "name": "Foundation Product"},
			"roles":          []map[string]any{{"key": "administrator", "name": "Administrator"}},
			"objects":        []any{},
		},
		"capabilities":       []string{"report"},
		"module_deployments": []map[string]any{{"capability": "report", "mode": "module"}},
	})
	product, err = service.DispatchProduct(agentContext, "tenant-1", product.ID, delivery.Command{
		ClientID: "engineering-complete", ExpectedRevision: product.Revision, Type: "product.engineering.prepare.complete", Payload: preparationPayload,
	})
	if err != nil {
		t.Fatal(err)
	}
	startPayload, _ := json.Marshal(map[string]any{
		"application_delivery_sha256": strings.Repeat("a", 64), "foundation_design_sha256": product.Engineering.FoundationDesign.DesignSHA256, "idempotency_key": strings.Repeat("b", 64),
	})
	_, err = service.DispatchProduct(humanContext, "tenant-1", product.ID, delivery.Command{
		ClientID: "foundation-start-denied", ExpectedRevision: product.Revision, Type: "product.engineering.foundation.started", Payload: startPayload,
	})
	domainError, ok := err.(*delivery.Error)
	if !ok || domainError.Code != "permission_denied" {
		t.Fatalf("expected deployment permission denial, got %#v", err)
	}
	systemContext := application.WithTrustedPrincipal(
		context.Background(), "tenant-1", delivery.Actor{ID: "foundation-installer", Kind: delivery.ActorAgent},
		application.PermissionProductRead, application.PermissionDeploymentRecord,
	)
	product, err = service.DispatchProduct(systemContext, "tenant-1", product.ID, delivery.Command{
		ClientID: "foundation-start", ExpectedRevision: product.Revision, Type: "product.engineering.foundation.started", Payload: startPayload,
	})
	if err != nil {
		t.Fatal(err)
	}
	completePayload, _ := json.Marshal(map[string]any{
		"application_delivery_sha256": strings.Repeat("a", 64), "foundation_release_sha256": strings.Repeat("c", 64),
		"foundation_package_sha256": strings.Repeat("d", 64), "model_sha256": product.Engineering.FoundationDesign.ModelSHA256,
		"idempotency_key": strings.Repeat("b", 64), "code_revision": "workspace-" + strings.Repeat("1", 64),
		"verification_sha256": strings.Repeat("2", 64), "identity_baseline_result": "passed",
	})
	product, err = service.DispatchProduct(systemContext, "tenant-1", product.ID, delivery.Command{
		ClientID: "foundation-complete", ExpectedRevision: product.Revision, Type: "product.engineering.foundation.completed", Payload: completePayload,
	})
	if err != nil {
		t.Fatal(err)
	}
	persisted, err := store.GetProduct(context.Background(), "tenant-1", product.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Engineering.Status != productdomain.EngineeringReady || persisted.Engineering.FoundationCompletedBy != "foundation-installer" || persisted.Engineering.FoundationPackageSHA256 != strings.Repeat("d", 64) {
		t.Fatalf("foundation evidence was not persisted: %#v", persisted.Engineering)
	}
}

func TestDeliveryStartAndSuccessfulInstallAreAtomic(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	service := application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store})
	ctx := context.Background()
	product := testfixture.DemoProduct(time.Now().UTC())
	seedProduct(t, store, product)

	startPayload, _ := json.Marshal(map[string]any{
		"feature_id": "F-001", "feature_revision": 1,
		"name": "Booking Cancellation Delivery", "code": "RUN-ATOMIC-1",
		"goal": "Deliver a verified cancellation capability", "target_date": "2026-10-15",
		"members": []map[string]any{
			{"id": "m-product", "name": "Product Owner", "roles": []string{deliveryrun.RoleProductOwner}, "initials": "PO"},
			{"id": "m-dev", "name": "Development Lead", "roles": []string{deliveryrun.RoleDevelopmentLead}, "initials": "DL"},
			{"id": "m-qa", "name": "Quality Lead", "roles": []string{deliveryrun.RoleQualityLead}, "initials": "QL"},
			{"id": "m-business", "name": "Business Acceptor", "roles": []string{deliveryrun.RoleBusinessAcceptor}, "initials": "BA"},
			{"id": "m-release", "name": "Release Approver", "roles": []string{deliveryrun.RoleReleaseApprover}, "initials": "RA"},
		},
	})
	startCommand := delivery.Command{
		ClientID: "start-delivery-once", ExpectedRevision: product.Revision,
		Actor: delivery.Actor{ID: "rd-agent", Kind: delivery.ActorAgent},
		Type:  "feature.delivery.start", Payload: startPayload,
	}
	startContext := application.WithTrustedPrincipal(ctx, product.TenantID, startCommand.Actor, application.PermissionProductWrite)
	updatedProduct, run, err := service.StartDelivery(startContext, product.TenantID, product.ID, "run-atomic-1", startCommand)
	if err != nil {
		t.Fatal(err)
	}
	if updatedProduct.Revision != 2 || updatedProduct.Features[0].Status != productdomain.FeatureDelivering || run.Feature.Source.FeatureRevision != 1 {
		t.Fatalf("delivery start did not atomically freeze and mark the feature: product=%#v run=%#v", updatedProduct, run)
	}
	retriedProduct, retriedRun, err := service.StartDelivery(startContext, product.TenantID, product.ID, "run-atomic-1", startCommand)
	if err != nil {
		t.Fatal(err)
	}
	if retriedProduct.Revision != 2 || retriedRun.Revision != 1 {
		t.Fatalf("delivery start retry was not idempotent: product=%d run=%d", retriedProduct.Revision, retriedRun.Revision)
	}
	stored, err := loadRunState(ctx, store.db, store.renderer, run.TenantID, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Mode != run.Mode || stored.SourceRevision != run.SourceRevision || stored.SourceRef != run.SourceRef {
		t.Fatalf("delivery mode source binding was not persisted: stored=%#v run=%#v", stored, run)
	}
	if len(stored.DeliveryUnits) != 1 || len(stored.DeliveryUnits[0].DevelopmentTodos) != 2 {
		t.Fatalf("coarse engineering boundaries were not persisted inside the DeliveryUnit row: %#v", stored.DeliveryUnits)
	}

	phaseCommands := []struct {
		client  string
		actor   delivery.Actor
		command string
		phase   string
	}{
		{"implementation", delivery.Actor{ID: "engineer", Kind: delivery.ActorAgent}, "delivery_unit.implementation.complete", "implementation"},
		{"verification", delivery.Actor{ID: "runner", Kind: delivery.ActorSystem}, "delivery_unit.verify", "verification"},
	}
	for _, phase := range phaseCommands {
		payload := map[string]any{
			"delivery_unit_id": run.Feature.ID, "phase": phase.phase,
			"git_revision": verifiedGitRevision, "summary": "The trusted delivery phase completed.",
			"evidence_refs": []string{"workspace:" + verifiedGitRevision + "#evidence:" + phase.phase + ".json"},
		}
		if evidence := storeBackendGuideEvidence(run, phase.actor, phase.command, verifiedGitRevision); evidence != nil {
			payload["backend_guide"] = evidence
		}
		run = dispatchRunCommand(t, ctx, service, run, phase.client, phase.actor, phase.command, payload)
	}
	baseRevision := product.Revisions[0]
	run = dispatchRunCommand(t, ctx, service, run, "product-revision", delivery.Actor{ID: "rd-agent", Kind: delivery.ActorAgent}, "product_revision.record", map[string]any{
		"content":       map[string]any{"story": baseRevision.Story, "definition": baseRevision.Definition, "decisions": baseRevision.Decisions},
		"evidence_ref":  "workspace:" + verifiedGitRevision + "#evidence:evidence/product-revision.json",
		"code_revision": verifiedGitRevision, "model_sha256": strings.Repeat("d", 64),
	})
	for _, testCase := range run.TestCases {
		run = dispatchRunCommand(t, ctx, service, run, "quality-"+testCase.ID, delivery.Actor{ID: "qa-agent", Kind: delivery.ActorAgent}, "quality.record", map[string]any{
			"test_case_id": testCase.ID, "git_revision": verifiedGitRevision,
			"result": "pass", "note": "Observed result matches the acceptance criterion.",
			"evidence_refs": []string{"workspace:" + verifiedGitRevision + "#evidence:evidence/quality/" + testCase.ID + ".md"},
		})
	}
	run = dispatchRunCommand(t, ctx, service, run, "acceptance-environment", delivery.Actor{ID: "acceptance-runtime", Kind: delivery.ActorSystem}, "acceptance.environment.ready", map[string]any{
		"git_revision": verifiedGitRevision, "environment_ref": "acceptance://" + run.ID + "/" + verifiedGitRevision,
		"runtime_url": "http://127.0.0.1:4173",
	})
	acceptor := delivery.Actor{ID: "m-business", Kind: delivery.ActorHuman}
	confirmation := map[string]any{
		"git_revision": verifiedGitRevision, "note": "Business outcome is accepted.",
		"effort": map[string]any{"business_minutes": 8, "engineer_interventions": 0, "ai_repair_minutes": 3},
	}
	original := run
	run = dispatchRunCommand(t, ctx, service, original, "acceptance-confirm", acceptor, "acceptance.confirm", confirmation)
	replay := dispatchRunCommand(t, ctx, service, original, "acceptance-confirm", acceptor, "acceptance.confirm", confirmation)
	readRun := application.WithTrustedPrincipal(ctx, run.TenantID, acceptor, application.PermissionDeliveryRunRead)
	loaded, err := service.Get(readRun, run.TenantID, run.ID)
	if err != nil || replay.Revision != run.Revision || loaded.Revision != run.Revision ||
		len(loaded.AcceptanceReview.Events) != len(original.AcceptanceReview.Events)+1 {
		t.Fatalf("confirmation retry changed the review: %v", err)
	}
	event := loaded.AcceptanceReview.Events[len(loaded.AcceptanceReview.Events)-1]
	wantEffort := &deliveryrun.AcceptanceEffort{
		BusinessMinutes: new(uint32(8)), EngineerInterventions: new(uint32(0)), AIRepairMinutes: new(uint32(3)),
	}
	if event.Kind != "acceptance_confirmed" || !reflect.DeepEqual(event.Effort, wantEffort) {
		t.Fatalf("stored effort differs from submission: %+v", event.Effort)
	}
	run = dispatchRunCommand(t, ctx, service, run, "release-checks", delivery.Actor{ID: "op-agent", Kind: delivery.ActorAgent}, "release_checks.replace", map[string]any{
		"environment_ref": "env://production/greenfit",
		"checks":          []map[string]any{{"id": "RC-01", "title": "Production configuration and rollback path verified", "required": true}},
	})
	run = dispatchRunCommand(t, ctx, service, run, "release-check-result", delivery.Actor{ID: "op-agent", Kind: delivery.ActorAgent}, "release_check.record", map[string]any{
		"check_id": "RC-01", "status": "passed", "note": "Configuration and rollback evidence verified.",
		"evidence_refs": []string{"workspace:" + verifiedGitRevision + "#evidence:evidence/release/RC-01.md"},
	})
	var reviews []deliveryrun.Projection
	review := func() {
		t.Helper()
		saved, err := service.Get(readRun, run.TenantID, run.ID)
		if err != nil || saved.Revision != run.Revision {
			t.Fatalf("read human release review: %v", err)
		}
		reviews = append(reviews, deliveryrun.ProjectionFor(saved))
	}
	review()
	run = dispatchRunCommand(t, ctx, service, run, "release-prepare", delivery.Actor{ID: "m-product", Kind: delivery.ActorHuman}, "release.prepare", map[string]any{
		"version": "1.1.0", "environment_ref": "env://production/greenfit",
	})
	review()
	run = dispatchRunCommand(t, ctx, service, run, "release-approve", delivery.Actor{ID: "m-release", Kind: delivery.ActorHuman}, "release.approve", map[string]any{
		"release_id": "REL-001",
	})
	// Preserve a failed attempt from a prior release of the same executable.
	// An explicit replacement supersedes it, even after going offline.
	adapter := delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}
	run = dispatchRunCommand(t, ctx, service, run, "platform-failure", adapter, "release.deploy_result", map[string]any{
		"release_id": "REL-001", "outcome": "failure", "failure_kind": "platform",
		"environment_ref": "env://production/greenfit", "receipt_ref": "deployment://greenfit/platform-failure",
	})
	run = dispatchRunCommand(t, ctx, service, run, "replace-prepare", delivery.Actor{ID: "m-product", Kind: delivery.ActorHuman}, "release.prepare", map[string]any{
		"version": "1.1.1", "environment_ref": "env://production/greenfit",
	})
	run = dispatchRunCommand(t, ctx, service, run, "replace-approve", delivery.Actor{ID: "m-release", Kind: delivery.ActorHuman}, "release.approve", map[string]any{
		"release_id": "REL-002",
	})
	readContext := application.WithTrustedPrincipal(ctx, product.TenantID, delivery.Actor{ID: "reader", Kind: delivery.ActorHuman}, application.PermissionProductRead)
	beforeSmoke, err := service.GetProduct(readContext, product.TenantID, product.ID)
	if err != nil {
		t.Fatal(err)
	}
	approved := run
	probe := map[string]any{
		"release_id": "REL-002", "outcome": "smoke_passed", "environment_ref": "env://production/greenfit",
		"receipt_ref": "deployment://greenfit/smoke",
	}
	run = dispatchRunCommand(t, ctx, service, approved, "sqlite-probe", adapter, "release.deploy_result", probe)
	repeated := dispatchRunCommand(t, ctx, service, approved, "sqlite-probe", adapter, "release.deploy_result", probe)
	smokeRun, err := service.Get(readRun, run.TenantID, run.ID)
	if err != nil || smokeRun.Stage != deliveryrun.StageRelease || run.Revision != repeated.Revision || smokeRun.Revision != run.Revision ||
		len(smokeRun.Releases[1].DeploymentAttempts) != 1 || smokeRun.Releases[1].Status != deliveryrun.ReleaseSmokePassed {
		t.Fatalf("smoke receipt was lost or repeated: %v", err)
	}
	afterSmoke, err := service.GetProduct(readContext, product.TenantID, product.ID)
	if err != nil || !reflect.DeepEqual(beforeSmoke, afterSmoke) {
		t.Fatalf("temporary verification changed the installed product: %v", err)
	}
	deploymentCommand := delivery.Command{
		ClientID: "run-command-deploy-success", ExpectedRevision: run.Revision,
		Actor: delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}, Type: "release.deploy_result",
		Payload: json.RawMessage(`{"release_id":"REL-002","outcome":"success","environment_ref":"env://production/greenfit","launch_url":"https://greenfit.example.test","receipt_ref":"verdent://deployments/greenfit/versions/v1"}`),
	}
	deploymentContext := application.WithTrustedPrincipal(ctx, run.TenantID, deploymentCommand.Actor, application.PermissionDeploymentRecord)
	snapshots := []deliveryrun.Projection{deliveryrun.ProjectionFor(smokeRun)}
	snapshot := func() {
		t.Helper()
		saved, err := service.Get(readRun, run.TenantID, run.ID)
		if err != nil || saved.Revision != run.Revision {
			t.Fatalf("read deployment projection: %v", err)
		}
		snapshots = append(snapshots, deliveryrun.ProjectionFor(saved))
	}
	run, err = service.Dispatch(deploymentContext, run.TenantID, run.ID, deploymentCommand)
	if err != nil {
		t.Fatal(err)
	}
	if run.Stage != deliveryrun.StageLive || run.Releases[1].CodeRevision != verifiedGitRevision || len(run.Releases[1].DeploymentAttempts) != 2 ||
		run.Releases[1].DeploymentAttempts[0].ReceiptRef != "deployment://greenfit/smoke" || run.Releases[1].DeploymentAttempts[1].ReceiptRef != "verdent://deployments/greenfit/versions/v1" {
		t.Fatalf("successful deployment lost release evidence: %#v", run.Releases[1])
	}
	snapshot()
	installedProduct, err := service.GetProduct(readContext, product.TenantID, product.ID)
	if err != nil {
		t.Fatal(err)
	}
	if installedProduct.Revision != 3 || installedProduct.CurrentDefinitionRevision != product.CurrentDefinitionRevision+1 || installedProduct.CurrentReleaseRevision != product.CurrentReleaseRevision+1 || installedProduct.Features[0].Status != productdomain.FeatureInstalled || installedProduct.Features[0].InstalledReleaseID != "REL-002" || installedProduct.CurrentDeployment == nil || installedProduct.CurrentDeployment.LaunchURL != "https://greenfit.example.test" {
		t.Fatalf("live delivery was not atomically installed: %#v", installedProduct)
	}
	if len(installedProduct.Revisions) != len(product.Revisions)+1 {
		t.Fatalf("installation did not append exactly one executable ProductRevision: %#v", installedProduct.Revisions)
	}
	if _, err := service.Dispatch(deploymentContext, run.TenantID, run.ID, deploymentCommand); err != nil {
		t.Fatal(err)
	}
	afterRetry, err := service.GetProduct(readContext, product.TenantID, product.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterRetry.Revision != installedProduct.Revision {
		t.Fatalf("deployment retry installed the feature twice: before=%d after=%d", installedProduct.Revision, afterRetry.Revision)
	}
	run = dispatchRunCommand(t, ctx, service, run, "unpublish", delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}, "release.deploy_result", map[string]any{
		"release_id": "REL-002", "outcome": "unpublished", "environment_ref": "env://production/greenfit", "receipt_ref": "verdent://deployments/greenfit/versions/v1",
	})
	unpublished, err := service.GetProduct(readContext, product.TenantID, product.ID)
	if err != nil {
		t.Fatal(err)
	}
	expectedUnpublished := installedProduct
	expectedUnpublished.CurrentDeployment = nil
	expectedUnpublished.Revision = unpublished.Revision
	expectedUnpublished.UpdatedAt = unpublished.UpdatedAt
	expectedJSON, err := json.Marshal(expectedUnpublished)
	if err != nil {
		t.Fatal(err)
	}
	actualJSON, err := json.Marshal(unpublished)
	if err != nil {
		t.Fatal(err)
	}
	if string(actualJSON) != string(expectedJSON) || unpublished.Revision != installedProduct.Revision+1 {
		t.Fatalf("unpublish changed installed history or failed to clear current deployment: %s", actualJSON)
	}
	// A delayed acknowledgement may be replayed with its original idempotency
	// key. A new command must not resurrect the removed cloud version.
	if _, err := service.Dispatch(deploymentContext, run.TenantID, run.ID, deploymentCommand); err != nil {
		t.Fatal(err)
	}
	stale := deploymentCommand
	stale.ClientID, stale.ExpectedRevision = "late-success", run.Revision
	if _, err := service.Dispatch(deploymentContext, run.TenantID, run.ID, stale); err == nil {
		t.Error("a new command reused an unpublished deployment receipt")
	}
	stale.ClientID = "late-superseded"
	stale.Payload = json.RawMessage(`{"release_id":"REL-001","outcome":"success","environment_ref":"env://production/greenfit","launch_url":"https://greenfit.example.test","receipt_ref":"verdent://deployments/greenfit/versions/late"}`)
	if _, err := service.Dispatch(deploymentContext, run.TenantID, run.ID, stale); err == nil {
		t.Fatal("a fresh receipt resurrected an earlier release after unpublish")
	}
	afterStale, err := service.GetProduct(readContext, product.TenantID, product.ID)
	if err != nil || !reflect.DeepEqual(unpublished, afterStale) {
		t.Fatalf("late success changed the installed product: deployment restored=%v err=%v", afterStale.CurrentDeployment != nil, err)
	}
	storedRun, err := service.Get(readRun, run.TenantID, run.ID)
	if err != nil || storedRun.Revision != run.Revision || storedRun.Stage != deliveryrun.StageRelease ||
		len(storedRun.Releases) != 2 || storedRun.Releases[0].Status != deliveryrun.ReleaseFailed || len(storedRun.Releases[0].DeploymentAttempts) != 1 ||
		storedRun.Releases[1].Status != deliveryrun.ReleaseUnpublished || len(storedRun.Releases[1].DeploymentAttempts) != 3 {
		t.Fatalf("rejected deployment changed release history: %v", err)
	}
	snapshot()
	run = dispatchRunCommand(t, ctx, service, run, "republish", delivery.Actor{ID: "deployment-adapter", Kind: delivery.ActorSystem}, "release.deploy_result", map[string]any{
		"release_id": "REL-002", "outcome": "success", "environment_ref": "env://production/greenfit", "launch_url": "https://greenfit.example.test", "receipt_ref": "verdent://deployments/greenfit/versions/v2",
	})
	republished, err := service.GetProduct(readContext, product.TenantID, product.ID)
	if err != nil {
		t.Fatal(err)
	}
	if republished.CurrentDeployment == nil || republished.CurrentDeployment.ReceiptRef != "verdent://deployments/greenfit/versions/v2" || len(republished.Revisions) != len(installedProduct.Revisions) || len(run.Releases) != 2 {
		t.Fatalf("republish lost deployment or duplicated installation: %#v", republished)
	}
	snapshot()
	if path := os.Getenv("DOMAINRY_TEST_UNPUBLISH_PROJECTIONS"); path != "" {
		raw, err := utcjson.Marshal(snapshots)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Same executable, release and address. Each unknown result still needs
	// its own human decision, separate from the platform receipt.
	approver := delivery.Actor{ID: "m-release", Kind: delivery.ActorHuman}
	for _, version := range []string{"v3", "v4"} {
		receipt := "verdent://deployments/greenfit/versions/" + version
		run = dispatchRunCommand(t, ctx, service, run, "unknown-"+version, adapter, "release.deploy_result", map[string]any{
			"release_id": "REL-002", "outcome": "unknown", "environment_ref": "env://production/greenfit",
			"launch_url": "https://greenfit.example.test", "receipt_ref": receipt,
		})
		review()
		attempts := run.Releases[1].DeploymentAttempts
		pending := attempts[len(attempts)-1]
		if pending.ResolvedAt != nil || pending.ReviewRef != "" || pending.ReceiptRef != receipt || run.Stage == deliveryrun.StageLive {
			t.Fatal("unknown attempt was treated as a completed deployment")
		}
		if version == "v4" {
			reviewer := application.WithTrustedPrincipal(ctx, run.TenantID, approver, application.PermissionDeliveryRunWrite)
			stale := delivery.Command{
				ClientID: "stale-review", ExpectedRevision: reviews[2].Revision, Type: "release.reconcile", Actor: approver,
				Payload: json.RawMessage(`{"release_id":"REL-002","outcome":"success","launch_url":"https://greenfit.example.test/","receipt_ref":"review://stale"}`),
			}
			_, err := service.Dispatch(reviewer, run.TenantID, run.ID, stale)
			if conflict, ok := err.(*delivery.Error); !ok || conflict.Code != "revision_conflict" {
				t.Fatalf("expected revision conflict for the previous deployment review, got %v", err)
			}
		}
		run = dispatchRunCommand(t, ctx, service, run, "confirm-"+version, approver, "release.reconcile", map[string]any{
			"release_id": "REL-002", "outcome": "success", "launch_url": "https://greenfit.example.test/",
			"receipt_ref": "review://greenfit/" + version,
		})
		review()
		saved := reviews[len(reviews)-1].Releases[1].DeploymentAttempts
		resolved := saved[len(saved)-1]
		if len(saved) != len(attempts) || resolved.ID != pending.ID || resolved.ResolvedAt == nil ||
			resolved.ReceiptRef != receipt || resolved.ReviewRef != "review://greenfit/"+version || run.Stage != deliveryrun.StageLive {
			t.Fatal("reconciliation did not preserve both receipts on the original attempt")
		}
		current, err := service.GetProduct(readContext, product.TenantID, product.ID)
		if err != nil || current.CurrentDeployment == nil || current.CurrentDeployment.ReceiptRef != receipt || len(current.Revisions) != len(installedProduct.Revisions) {
			t.Fatalf("review did not update exactly the deployed version: %v", err)
		}
	}
	if path := os.Getenv("DOMAINRY_TEST_RELEASE_REVIEW_PROJECTIONS"); path != "" {
		raw, err := utcjson.Marshal(reviews)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "delivery.db"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := New(t.Context(), db, "sqlite", true)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	return store
}

func seedProduct(t *testing.T, store *Store, product productdomain.Product) {
	t.Helper()
	transaction, err := store.db.BeginTx(t.Context(), &sql.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()
	if err := store.insertProductState(t.Context(), transaction, product); err != nil {
		t.Fatal(err)
	}
	if err := transaction.Commit(); err != nil {
		t.Fatal(err)
	}
}

func seedRun(t *testing.T, store *Store, run deliveryrun.DeliveryRun) {
	t.Helper()
	transaction, err := store.db.BeginTx(t.Context(), &sql.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()
	if err := store.insertRunState(t.Context(), transaction, run); err != nil {
		t.Fatal(err)
	}
	if err := transaction.Commit(); err != nil {
		t.Fatal(err)
	}
}

func dispatchRunCommand(t *testing.T, ctx context.Context, service *application.Service, run deliveryrun.DeliveryRun, clientSuffix string, actor delivery.Actor, commandType string, payload any) deliveryrun.DeliveryRun {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	permission := application.PermissionDeliveryRunWrite
	if actor.Kind == delivery.ActorSystem {
		permission = application.PermissionDeploymentRecord
	}
	ctx = application.WithTrustedPrincipal(ctx, run.TenantID, actor, permission)
	updated, err := service.Dispatch(ctx, run.TenantID, run.ID, delivery.Command{
		ClientID: "run-command-" + clientSuffix, ExpectedRevision: run.Revision,
		Actor: actor, Type: commandType, Payload: raw,
	})
	if err != nil {
		t.Fatalf("%s failed: %v", commandType, err)
	}
	return updated
}
