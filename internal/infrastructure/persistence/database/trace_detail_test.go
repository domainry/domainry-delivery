package database

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/monitoringmodel"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestDeliveryCommandTraceAndDetailUseCommittedOperationWithoutPrivatePayload(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	recorder := deliveryCommandTraceRecorder(t)
	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	parent := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled}))

	target := commandTarget{workspaceID: "workspace-secret-123", resourceType: "product", resourceID: "product-secret-123", operationKind: "product_command"}
	mutation := application.Mutation{
		ClientID: "client-secret-123", Fingerprint: strings.Repeat("a", 64), CommandType: "product.update",
		ActorID: "actor-secret-123", OccurredAt: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC),
	}
	type commandResult struct {
		Value string `json:"value"`
	}
	commits := 0
	first, err := executeCommand(parent, store, target, mutation, func(_ *sql.Tx) (commandResult, error) {
		commits++
		return commandResult{Value: "customer-result-secret"}, nil
	})
	if err != nil || first.Value != "customer-result-secret" {
		t.Fatalf("first result=%+v err=%v", first, err)
	}
	second, err := executeCommand(parent, store, target, mutation, func(_ *sql.Tx) (commandResult, error) {
		commits++
		return commandResult{}, domain.Internal("unexpected_replay_commit", nil)
	})
	if err != nil || second != first || commits != 1 {
		t.Fatalf("replay result=%+v commits=%d err=%v", second, commits, err)
	}

	spans := deliveryCommandTraceSpans(recorder)
	if len(spans) != 2 || spans[0].SpanKind() != trace.SpanKindInternal || spans[0].Parent().TraceID() != traceID || spans[0].Parent().SpanID() != spanID {
		t.Fatalf("command spans=%+v", spans)
	}
	executionID := operationID(target.workspaceID, target.resourceType, target.resourceID, target.operationKind, mutation.ClientID)
	firstAttributes := deliveryCommandTraceAttributes(spans[0].Attributes())
	secondAttributes := deliveryCommandTraceAttributes(spans[1].Attributes())
	if firstAttributes["domainry.execution_id"] != executionID || firstAttributes["domainry.content.reference"] != monitoringmodel.DeliveryCommandContentReference(executionID) || firstAttributes["domainry.outcome"] != "committed" || secondAttributes["domainry.outcome"] != "replayed" {
		t.Fatalf("first=%v second=%v", firstAttributes, secondAttributes)
	}
	for _, forbidden := range []string{target.workspaceID, target.resourceID, mutation.ClientID, mutation.Fingerprint, mutation.ActorID, "customer-result-secret"} {
		for _, attributes := range []map[string]string{firstAttributes, secondAttributes} {
			for key, value := range attributes {
				if strings.Contains(key, forbidden) || strings.Contains(value, forbidden) {
					t.Fatalf("private value %q escaped into span: %v", forbidden, attributes)
				}
			}
		}
	}

	request := monitoringcontract.TraceDetailRequest{
		ContractVersion: monitoringcontract.TraceDetailContractVersion, Owner: operationOwner,
		OwnerExecutionID: executionID, ContentReference: monitoringmodel.DeliveryCommandContentReference(executionID),
		SpanKind: monitoringmodel.DeliveryCommandSpanKind, OperationKey: monitoringmodel.DeliveryCommandExecuteOperation,
	}
	principal := monitoringcontract.TraceDetailPrincipal{WorkspaceID: target.workspaceID, SubjectID: "operator-secret-123", RequestID: strings.Repeat("1", 32)}
	detail, err := store.DeliveryTraceDetail(t.Context(), request, principal)
	if err != nil || detail.ValidateFor(request) != nil {
		t.Fatalf("detail=%+v err=%v", detail, err)
	}
	encoded, _ := json.Marshal(detail)
	text := string(encoded)
	for _, forbidden := range []string{target.workspaceID, target.resourceID, mutation.ClientID, mutation.Fingerprint, mutation.ActorID, principal.SubjectID, "customer-result-secret"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("private value %q escaped into detail: %s", forbidden, text)
		}
	}
	for _, required := range []string{`"kind":"product_command"`, `"action_key":"product.update"`, `"resource_type":"product"`, `"status":"succeeded"`, `"result_present":true`, `"duration_ms":0`} {
		if !strings.Contains(text, required) {
			t.Fatalf("authorized evidence %q missing: %s", required, text)
		}
	}

	request.ContentReference = monitoringmodel.DeliveryCommandContentReference(operationID("other-workspace", "product", "other-product", "product_command", "other-client"))
	if _, err = store.DeliveryTraceDetail(t.Context(), request, principal); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorNotFound {
		t.Fatalf("forged reference err=%v", err)
	}
	request.ContentReference = monitoringmodel.DeliveryCommandContentReference(executionID)
	principal.WorkspaceID = "another-workspace"
	if _, err = store.DeliveryTraceDetail(t.Context(), request, principal); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorNotFound {
		t.Fatalf("cross-workspace detail err=%v", err)
	}
}

func TestDeliveryCommandRollbackLeavesNoResolvableDetail(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	recorder := deliveryCommandTraceRecorder(t)
	target := commandTarget{workspaceID: "workspace-rollback", resourceType: "product", resourceID: "product-rollback", operationKind: "product_command"}
	mutation := application.Mutation{ClientID: "client-rollback", Fingerprint: strings.Repeat("b", 64), CommandType: "product.update", ActorID: "actor-rollback", OccurredAt: time.Now().UTC()}
	_, err := executeCommand(t.Context(), store, target, mutation, func(_ *sql.Tx) (string, error) {
		return "", domain.Conflict(1)
	})
	if err == nil {
		t.Fatal("rollback command succeeded")
	}
	spans := deliveryCommandTraceSpans(recorder)
	if len(spans) != 1 || deliveryCommandTraceAttributes(spans[0].Attributes())["domainry.outcome"] != "error" {
		t.Fatalf("rollback spans=%+v", spans)
	}
	executionID := operationID(target.workspaceID, target.resourceType, target.resourceID, target.operationKind, mutation.ClientID)
	request := monitoringcontract.TraceDetailRequest{
		ContractVersion: monitoringcontract.TraceDetailContractVersion, Owner: operationOwner, OwnerExecutionID: executionID,
		ContentReference: monitoringmodel.DeliveryCommandContentReference(executionID), SpanKind: monitoringmodel.DeliveryCommandSpanKind,
		OperationKey: monitoringmodel.DeliveryCommandExecuteOperation,
	}
	principal := monitoringcontract.TraceDetailPrincipal{WorkspaceID: target.workspaceID, SubjectID: "operator", RequestID: strings.Repeat("2", 32)}
	if _, err = store.DeliveryTraceDetail(t.Context(), request, principal); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorNotFound {
		t.Fatalf("rolled-back detail err=%v", err)
	}
}

func deliveryCommandTraceRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	previous := otel.GetTracerProvider()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		_ = provider.Shutdown(t.Context())
		otel.SetTracerProvider(previous)
	})
	return recorder
}

func deliveryCommandTraceSpans(recorder *tracetest.SpanRecorder) []sdktrace.ReadOnlySpan {
	out := []sdktrace.ReadOnlySpan{}
	for _, span := range recorder.Ended() {
		if span.Name() == monitoringmodel.DeliveryCommandExecuteOperation {
			out = append(out, span)
		}
	}
	return out
}

func deliveryCommandTraceAttributes(values []attribute.KeyValue) map[string]string {
	out := make(map[string]string, len(values))
	for _, value := range values {
		out[string(value.Key)] = value.Value.AsString()
	}
	return out
}
