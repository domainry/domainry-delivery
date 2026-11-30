package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/domainry/domainry-delivery/internal/application"
	delivery "github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/conversation"
	"github.com/domainry/domainry-delivery/internal/infrastructure/persistence/sqlite"
	"github.com/domainry/domainry-delivery/internal/testfixture"
	httpapi "github.com/domainry/domainry-delivery/internal/transport/http"
	"github.com/domainry/domainry-foundation/httpresponse"
	"github.com/domainry/domainry-foundation/telemetry"
)

func TestHandlerRecordsMatchedRouteForOuterProcessTelemetry(t *testing.T) {
	var observed telemetry.HTTPServerObservation
	handler := telemetry.HTTPServerMiddleware(telemetry.HTTPServerConfig{
		ListenerGroup: "public",
		Observe: func(value telemetry.HTTPServerObservation) {
			observed = value
		},
	}, httpapi.New(nil, "delivery-test"))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/delivery/descriptor", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("descriptor status=%d body=%s", response.Code, response.Body.String())
	}
	if observed.Route != "/api/v1/delivery/descriptor" {
		t.Fatalf("observed route=%q", observed.Route)
	}
}

func TestExistingSourceProductCreateReadAndAgentContext(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "delivery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler := httpapi.New(application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store}), "delivery-test")
	sourceRevision := "workspace-" + strings.Repeat("a", 64)
	sourceRef := "source://workspace-snapshot/" + sourceRevision

	command := map[string]any{
		"client_id": "create-product-1", "expected_revision": 0,
		"type": "product.create",
		"payload": map[string]any{
			"name": "Booking Product", "code": "BOOKING", "goal": "Make booking operations executable", "industry": "Fitness and wellness",
			"engineering": map[string]any{"mode": "adopt_existing_source", "source_revision": sourceRevision, "source_ref": sourceRef},
			"story":       map[string]any{"title": "Booking Product", "summary": "Unified booking", "narrative": "A member books a session, and the location confirms and fulfills it."},
			"definition":  map[string]any{"schema_version": 2, "actors": []any{}, "scenarios": []any{}, "objects": []any{}, "rules": []any{}, "exceptions": []any{}, "actions": []any{}, "pages": []any{}, "access": map[string]any{}, "integrations": []any{}, "automations": []any{}, "configuration": []any{}, "quality_constraints": []any{}},
			"decisions":   []any{},
		},
	}
	body, _ := json.Marshal(command)
	requestContext := application.WithTrustedPrincipal(
		context.Background(), "workspace-1", delivery.Actor{ID: "owner", Kind: delivery.ActorHuman},
		application.PermissionProductRead, application.PermissionProductWrite,
	)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/workspace-1/products/product-1/commands", strings.NewReader(string(body))).WithContext(requestContext)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", response.Code, response.Body.String())
	}
	storedProduct, err := store.GetProduct(requestContext, "workspace-1", "product-1")
	if err != nil || storedProduct.Engineering.SourceRef != sourceRef {
		t.Fatalf("stored Product source mismatch: source=%q error=%v", storedProduct.Engineering.SourceRef, err)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/workspace-1/products/product-1", nil).WithContext(requestContext)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"current_definition_revision":1`) || !strings.Contains(response.Body.String(), `"mode":"adopt_existing_source"`) || !strings.Contains(response.Body.String(), `"status":"ready"`) {
		t.Fatalf("get status=%d body=%s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/workspace-1/products/product-1/agent-context", nil).WithContext(requestContext)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"feature.discovery.replace"`) || strings.Contains(response.Body.String(), `"product.engineering.prepare.start"`) {
		t.Fatalf("agent context status=%d body=%s", response.Code, response.Body.String())
	}

	featureID := "feature-existing-source"
	featurePayload := testfixture.InitialFeatureCommandPayload("workspace-1", "product-1")
	featurePayload["feature_id"] = featureID
	featurePayload["code"] = "F-SOURCE"
	featurePayload["source"] = map[string]any{
		"conversation_id": conversation.ConversationID("workspace-1", "product-1", featureID),
		"run_id":          "run-existing-source-1",
		"source_ids":      []string{sourceRef, "https://example.com/evidence/initial-journey"},
		"decision_ids":    []string{},
	}
	featurePayload["source_coverage"] = map[string]any{
		"source_id": sourceRef,
		"status":    "complete",
		"areas": []map[string]any{{
			"id": "initial-journey-source", "title": "Initial journey", "summary": "The current source defines the complete initial journey behavior.", "kind": "workflow",
			"source_paths":        []string{"backend/model.json"},
			"findings":            []map[string]any{{"source_path": "backend/model.json", "summary": "Defines the initial journey object, action, and permission contract.", "status": "confirmed", "supporting_paths": []string{}}},
			"primary_scenario_id": "initial-journey", "primary_impact_id": "initial-impact", "primary_acceptance_id": "initial-acceptance",
			"scenario_ids": []string{"initial-journey"}, "impact_ids": []string{"initial-impact"},
			"grant_ids": []string{"initial-grant"}, "acceptance_ids": []string{"initial-acceptance"},
			"status": "covered",
		}},
	}
	command = map[string]any{
		"client_id": "feature-source-1", "expected_revision": 1,
		"type":    "feature.discovery.replace",
		"payload": featurePayload,
	}
	body, _ = json.Marshal(command)
	request = httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/workspace-1/products/product-1/commands", strings.NewReader(string(body))).WithContext(requestContext)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("registered Product source was rejected: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestArchivedProductsCanBeListedAndRestored(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "delivery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler := httpapi.New(application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store}), "delivery-test")
	requestContext := application.WithTrustedPrincipal(
		context.Background(), "workspace-1", delivery.Actor{ID: "owner", Kind: delivery.ActorHuman},
		application.PermissionProductRead, application.PermissionProductWrite,
	)
	dispatch := func(clientID string, expectedRevision uint64, commandType string, payload map[string]any, expectedStatus int) []byte {
		t.Helper()
		body, marshalErr := json.Marshal(map[string]any{
			"client_id": clientID, "expected_revision": expectedRevision, "type": commandType, "payload": payload,
		})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/workspace-1/products/product-1/commands", strings.NewReader(string(body))).WithContext(requestContext)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != expectedStatus {
			t.Fatalf("%s status=%d body=%s", commandType, response.Code, response.Body.String())
		}
		return response.Body.Bytes()
	}
	dispatch("create-product", 0, "product.create", map[string]any{
		"name": "Booking Product", "code": "BOOKING", "goal": "Make booking operations executable", "industry": "Fitness and wellness",
		"engineering": map[string]any{"mode": "initialize", "source_revision": "", "source_ref": ""},
		"story":       map[string]any{"title": "Booking Product", "summary": "Unified booking", "narrative": "A member books a session."},
		"definition":  map[string]any{"schema_version": 2, "actors": []any{}, "scenarios": []any{}, "objects": []any{}, "rules": []any{}, "exceptions": []any{}, "actions": []any{}, "pages": []any{}, "access": map[string]any{}, "integrations": []any{}, "automations": []any{}, "configuration": []any{}, "quality_constraints": []any{}},
		"decisions":   []any{},
	}, http.StatusCreated)
	dispatch("delete-product", 1, "product.delete", map[string]any{}, http.StatusOK)

	request := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/workspace-1/archived-products", nil).WithContext(requestContext)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"product.restore"`) {
		t.Fatalf("archived list status=%d body=%s", response.Code, response.Body.String())
	}

	dispatch("restore-product", 2, "product.restore", map[string]any{}, http.StatusOK)
	request = httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/workspace-1/products", nil).WithContext(requestContext)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"id":"product-1"`) {
		t.Fatalf("restored list status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestVerifiedFrontendCompletionProjectsFoundationInstallation(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "delivery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler := httpapi.New(application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store}), "delivery-test")
	humanContext := application.WithTrustedPrincipal(
		context.Background(), "workspace-1", delivery.Actor{ID: "owner", Kind: delivery.ActorHuman},
		application.PermissionProductRead, application.PermissionProductWrite,
	)
	agentContext := application.WithTrustedPrincipal(
		context.Background(), "workspace-1", delivery.Actor{ID: "rd-agent", Kind: delivery.ActorAgent},
		application.PermissionProductWrite,
	)
	systemContext := application.WithTrustedPrincipal(
		context.Background(), "workspace-1", delivery.Actor{ID: "deck", Kind: delivery.ActorSystem},
		application.PermissionDeploymentRecord,
	)
	dispatch := func(requestContext context.Context, clientID string, expectedRevision uint64, commandType string, payload map[string]any, expectedStatus int) []byte {
		t.Helper()
		body, marshalErr := json.Marshal(map[string]any{
			"client_id": clientID, "expected_revision": expectedRevision, "type": commandType, "payload": payload,
		})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/workspace-1/products/product-1/commands", strings.NewReader(string(body))).WithContext(requestContext)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != expectedStatus {
			t.Fatalf("%s status=%d body=%s", commandType, response.Code, response.Body.String())
		}
		return response.Body.Bytes()
	}

	dispatch(humanContext, "create-product", 0, "product.create", map[string]any{
		"name": "Booking Product", "code": "BOOKING", "goal": "Make booking operations executable", "industry": "Fitness and wellness",
		"engineering": map[string]any{"mode": "initialize", "source_revision": "", "source_ref": ""},
		"story":       map[string]any{"title": "Booking Product", "summary": "Unified booking", "narrative": "A member books a session, and the location confirms and fulfills it."},
		"definition":  map[string]any{"schema_version": 2, "actors": []any{}, "scenarios": []any{}, "objects": []any{}, "rules": []any{}, "exceptions": []any{}, "actions": []any{}, "pages": []any{}, "access": map[string]any{}, "integrations": []any{}, "automations": []any{}, "configuration": []any{}, "quality_constraints": []any{}},
		"decisions":   []any{},
	}, http.StatusCreated)
	dispatch(agentContext, "initial-feature", 1, "feature.discovery.replace", testfixture.InitialFeatureCommandPayload("workspace-1", "product-1"), http.StatusOK)
	dispatch(humanContext, "confirm-initial-feature", 2, "feature.confirm", map[string]any{"feature_id": "feature-initial", "draft_version": 1}, http.StatusOK)
	dispatch(agentContext, "engineering-start", 3, "product.engineering.prepare.start", map[string]any{}, http.StatusOK)
	designResponse := dispatch(agentContext, "engineering-complete", 4, "product.engineering.prepare.complete", map[string]any{
		"code_revision": "workspace:frontend", "artifact_ref": "artifact://frontend", "design_contract_ref": "evidence://design",
		"login_entry": "frontend/login.tsx", "shell_entry": "frontend/shell.tsx", "preview_entry": "frontend/dist/index.html",
		"model": map[string]any{
			"schema_version": 1,
			"project":        map[string]any{"key": "booking", "name": "Booking Product"},
			"roles":          []map[string]any{{"key": "administrator", "name": "Administrator"}},
			"objects": map[string]any{
				"inspection": map[string]any{
					"fields": map[string]any{"inspected_at": "datetime!"},
				},
			},
		},
		"capabilities":       []string{"report"},
		"module_deployments": []map[string]any{{"capability": "report", "mode": "module"}},
	}, http.StatusOK)
	var designed struct {
		Product struct {
			Engineering struct {
				FoundationDesign struct {
					DesignSHA256 string `json:"design_sha256"`
					ModelSHA256  string `json:"model_sha256"`
				} `json:"foundation_design"`
			} `json:"engineering"`
		} `json:"product"`
		AvailableActions []delivery.AvailableAction `json:"available_actions"`
	}
	if err := json.Unmarshal(designResponse, &designed); err != nil {
		t.Fatal(err)
	}
	if designed.Product.Engineering.FoundationDesign.DesignSHA256 == "" || !slices.ContainsFunc(designed.AvailableActions, func(action delivery.AvailableAction) bool {
		return action.Command == "product.engineering.foundation.started" && action.ActorKind == delivery.ActorSystem
	}) {
		t.Fatalf("foundation installation was not exposed after design: %#v", designed)
	}
	dispatch(systemContext, "foundation-start", 5, "product.engineering.foundation.started", map[string]any{
		"application_delivery_sha256": strings.Repeat("a", 64), "foundation_design_sha256": designed.Product.Engineering.FoundationDesign.DesignSHA256, "idempotency_key": strings.Repeat("b", 64),
	}, http.StatusOK)
	dispatch(systemContext, "foundation-complete", 6, "product.engineering.foundation.completed", map[string]any{
		"application_delivery_sha256": strings.Repeat("a", 64),
		"foundation_release_sha256":   strings.Repeat("c", 64),
		"foundation_package_sha256":   strings.Repeat("d", 64),
		"model_sha256":                designed.Product.Engineering.FoundationDesign.ModelSHA256,
		"idempotency_key":             strings.Repeat("b", 64),
		"code_revision":               "workspace-0123456789abcdef",
		"verification_sha256":         strings.Repeat("f", 64),
		"identity_baseline_result":    "passed",
	}, http.StatusOK)

	request := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/workspace-1/products/product-1", nil).WithContext(humanContext)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"status":"ready"`) {
		t.Fatalf("Foundation completion did not cross the public SDK and domain boundaries: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestAcceptLanguageLocalizesErrorsWithoutChangingCodes(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "delivery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler := httpapi.New(application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store}), "delivery-test")
	requestContext := application.WithTrustedPrincipal(
		context.Background(), "workspace-1", delivery.Actor{ID: "owner", Kind: delivery.ActorHuman},
		application.PermissionProductRead,
	)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/workspace-1/products/missing", nil).WithContext(requestContext)
	request.Header.Set("Accept-Language", "es-MX,es;q=0.9")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body httpresponse.ErrorResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != "delivery.not_found" || body.Message != "No se encontró el recurso solicitado." {
		t.Fatalf("localized error differs: %#v", body)
	}
}

func TestCommandEnvelopeIsValidatedBeforeDispatch(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "delivery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler := httpapi.New(application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store}), "delivery-test")
	requestContext := application.WithTrustedPrincipal(
		context.Background(), "workspace-1", delivery.Actor{ID: "owner", Kind: delivery.ActorHuman},
		application.PermissionProductWrite,
	)
	for _, test := range []struct {
		name string
		body string
		code string
	}{
		{name: "missing client id", body: `{"expected_revision":0,"type":"product.create","payload":{}}`, code: "delivery.client_id_required"},
		{name: "unknown command", body: `{"client_id":"request-1","expected_revision":0,"type":"product.unknown","payload":{}}`, code: "delivery.command_unknown"},
		{name: "missing payload", body: `{"client_id":"request-1","expected_revision":0,"type":"product.create"}`, code: "delivery.payload_invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces/workspace-1/products/product-1/commands", strings.NewReader(test.body)).WithContext(requestContext)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+test.code+`"`) {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/workspaces/workspace-1/products/missing/commands",
		strings.NewReader(`{"client_id":"rebase-1","expected_revision":1,"type":"feature.rebase","payload":{"feature_id":"feature-1","feature_revision":1}}`),
	).WithContext(requestContext)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"delivery.not_found"`) {
		t.Fatalf("feature.rebase did not cross the public SDK boundary: status=%d body=%s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(
		http.MethodPost,
		"/api/v1/workspaces/workspace-1/products/missing/commands",
		strings.NewReader(`{"client_id":"delete-1","expected_revision":1,"type":"feature.delete","payload":{"feature_id":"feature-1"}}`),
	).WithContext(requestContext)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"delivery.not_found"`) {
		t.Fatalf("feature.delete did not cross the public SDK boundary: status=%d body=%s", response.Code, response.Body.String())
	}

	systemContext := application.WithTrustedPrincipal(
		context.Background(), "workspace-1", delivery.Actor{ID: "deck", Kind: delivery.ActorSystem},
		application.PermissionDeploymentRecord,
	)
	request = httptest.NewRequest(
		http.MethodPost,
		"/api/v1/workspaces/workspace-1/delivery-runs/missing/commands",
		strings.NewReader(`{"client_id":"release-reissue-1","expected_revision":72,"type":"release.reissue","payload":{"release_id":"REL-001"}}`),
	).WithContext(systemContext)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"delivery.not_found"`) {
		t.Fatalf("release.reissue did not cross the public SDK boundary: status=%d body=%s", response.Code, response.Body.String())
	}
}
