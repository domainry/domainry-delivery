package monitoringmodel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	"github.com/domainry/domainry-foundation/requestcontext"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	DeliveryCommandExecuteOperation = "delivery.command.execute"
	DeliveryCommandSpanKind         = "delivery"
)

var deliveryTraceErrorCodePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func DeliveryCommandContentReference(executionID string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(executionID)))
	return "delivery_operation:" + hex.EncodeToString(digest[:])
}

func StartDeliveryCommandSpan(ctx context.Context, executionID string) (context.Context, trace.Span) {
	executionID = strings.TrimSpace(executionID)
	ctx = requestcontext.WithOwnerExecutionID(ctx, executionID)
	return otel.Tracer("github.com/domainry/domainry-delivery/command").Start(ctx, DeliveryCommandExecuteOperation,
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attribute.String("domainry.owner", "delivery"),
			attribute.String("domainry.module", "delivery"),
			attribute.String("domainry.operation.key", DeliveryCommandExecuteOperation),
			attribute.String("domainry.operation.kind", "command"),
			attribute.String("domainry.span.kind", DeliveryCommandSpanKind),
			attribute.String("domainry.execution_id", executionID),
			attribute.String("domainry.content.reference", DeliveryCommandContentReference(executionID)),
		),
	)
}

func FinishDeliveryCommandSpan(span trace.Span, outcome string, err error) {
	if span == nil {
		return
	}
	outcome = strings.TrimSpace(outcome)
	if outcome == "" {
		outcome = "committed"
	}
	if err != nil {
		code := DeliveryTraceErrorCode(err)
		outcome = "error"
		span.SetStatus(codes.Error, code)
		span.SetAttributes(
			attribute.String("domainry.error.code", code),
			attribute.String("domainry.error.kind", "command_execution"),
		)
	}
	span.SetAttributes(attribute.String("domainry.outcome", outcome))
	span.End()
}

func DeliveryTraceErrorCode(err error) string {
	const fallback = "delivery.command_execute_failed"
	if err == nil {
		return fallback
	}
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) {
		candidate := strings.TrimSpace(coded.ErrorCode())
		if deliveryTraceErrorCodePattern.MatchString(candidate) {
			return candidate
		}
	}
	return fallback
}
