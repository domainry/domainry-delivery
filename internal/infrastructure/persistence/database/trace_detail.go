package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/domainry/domainry-delivery/internal/monitoringmodel"
	"github.com/domainry/domainry-foundation/entityid"
	sharedoperation "github.com/domainry/domainry-foundation/operation"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	ormquery "github.com/domainry/domainry-orm/query"
)

type deliveryTraceOperation struct {
	Kind         string
	ActionKey    string
	ResourceType string
	Status       string
	ErrorCode    string
	ResultJSON   string
	CreatedAt    int64
	StartedAt    int64
	FinishedAt   int64
	UpdatedAt    int64
}

func (store *Store) DeliveryTraceDetail(ctx context.Context, request monitoringcontract.TraceDetailRequest, principal monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	if store == nil || store.db == nil {
		return monitoringcontract.TraceDetail{}, deliveryTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, nil)
	}
	if err := request.Validate(); err != nil || request.Owner != operationOwner || request.SpanKind != monitoringmodel.DeliveryCommandSpanKind || request.OperationKey != monitoringmodel.DeliveryCommandExecuteOperation || request.Attempt != nil || request.Step != nil {
		return monitoringcontract.TraceDetail{}, deliveryTraceDetailError(monitoringcontract.TraceDetailErrorInvalid, err)
	}
	if entityid.Validate("op", request.OwnerExecutionID) != nil {
		return monitoringcontract.TraceDetail{}, deliveryTraceDetailError(monitoringcontract.TraceDetailErrorInvalid, nil)
	}
	if err := principal.Validate(); err != nil {
		return monitoringcontract.TraceDetail{}, deliveryTraceDetailError(monitoringcontract.TraceDetailErrorDenied, err)
	}
	if request.ContentReference != monitoringmodel.DeliveryCommandContentReference(request.OwnerExecutionID) {
		return monitoringcontract.TraceDetail{}, deliveryTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	record, err := store.deliveryTraceOperation(ctx, principal.WorkspaceID, request.OwnerExecutionID)
	if err == sql.ErrNoRows {
		return monitoringcontract.TraceDetail{}, deliveryTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	if err != nil {
		return monitoringcontract.TraceDetail{}, deliveryTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	if record.Status != sharedoperation.StatusSucceeded || record.CreatedAt <= 0 || record.StartedAt <= 0 || record.FinishedAt <= 0 || record.UpdatedAt <= 0 {
		return monitoringcontract.TraceDetail{}, deliveryTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, nil)
	}
	command, err := deliveryTraceDetailSection("command", "Command", map[string]any{
		"kind": record.Kind, "action_key": record.ActionKey, "resource_type": record.ResourceType,
	})
	if err != nil {
		return monitoringcontract.TraceDetail{}, deliveryTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	state, err := deliveryTraceDetailSection("durable_state", "Durable state", map[string]any{
		"status": record.Status, "error_code": record.ErrorCode,
		"result_present": json.Valid([]byte(record.ResultJSON)) && strings.TrimSpace(record.ResultJSON) != "{}",
	})
	if err != nil {
		return monitoringcontract.TraceDetail{}, deliveryTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	timing, err := deliveryTraceDetailSection("timing", "Timing", map[string]any{
		"created_at": time.UnixMilli(record.CreatedAt).UTC(), "started_at": time.UnixMilli(record.StartedAt).UTC(),
		"finished_at": time.UnixMilli(record.FinishedAt).UTC(), "updated_at": time.UnixMilli(record.UpdatedAt).UTC(),
		"duration_ms": record.FinishedAt - record.StartedAt,
	})
	if err != nil {
		return monitoringcontract.TraceDetail{}, deliveryTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	return monitoringcontract.TraceDetail{
		ContractVersion: monitoringcontract.TraceDetailContractVersion,
		Owner:           request.Owner, OwnerExecutionID: request.OwnerExecutionID, ContentReference: request.ContentReference,
		SpanKind: request.SpanKind, Title: "Delivery command",
		Sections: []monitoringcontract.TraceDetailSection{command, state, timing},
		Redacted: true, RetrievedAt: time.Now().UTC(),
	}, nil
}

func (store *Store) deliveryTraceOperation(ctx context.Context, workspaceID, operationID string) (deliveryTraceOperation, error) {
	statement, arguments, err := ormquery.NewWorkspaceSelectBuilder(store.renderer, sharedoperation.TableName, workspaceID).
		Columns("kind", "action_key", "resource_type", "status", "error_code", "result_json", "created_at", "started_at", "finished_at", "updated_at").
		Where(ormquery.And(ormquery.Equal("operation_id", operationID), ormquery.Equal("owner", operationOwner))).
		Limit(1).
		Build()
	if err != nil {
		return deliveryTraceOperation{}, err
	}
	var record deliveryTraceOperation
	err = store.db.QueryRowContext(ctx, statement, arguments...).Scan(
		&record.Kind, &record.ActionKey, &record.ResourceType, &record.Status, &record.ErrorCode, &record.ResultJSON,
		&record.CreatedAt, &record.StartedAt, &record.FinishedAt, &record.UpdatedAt,
	)
	return record, err
}

func deliveryTraceDetailSection(key, label string, value any) (monitoringcontract.TraceDetailSection, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return monitoringcontract.TraceDetailSection{}, err
	}
	originalBytes, truncated := int64(len(payload)), false
	if len(payload) > monitoringcontract.TraceDetailMaxSectionBytes {
		digest := sha256.Sum256(payload)
		payload, err = json.Marshal(map[string]any{"truncated": true, "original_bytes": originalBytes, "content_sha256": hex.EncodeToString(digest[:])})
		if err != nil {
			return monitoringcontract.TraceDetailSection{}, err
		}
		truncated = true
	}
	digest := sha256.Sum256(payload)
	return monitoringcontract.TraceDetailSection{
		Key: key, Label: label, MediaType: monitoringcontract.TraceDetailMediaTypeJSON, Content: payload,
		PayloadSHA256: hex.EncodeToString(digest[:]), OriginalBytes: originalBytes, Truncated: truncated,
		RedactionLabels: []string{"workspace_identity", "subject_identity", "resource_identity", "idempotency_identity", "request_payload", "result_payload", "audit_actor", "lease"},
	}, nil
}

func deliveryTraceDetailError(code monitoringcontract.TraceDetailErrorCode, err error) error {
	return monitoringcontract.NewTraceDetailError(code, err)
}
