package monitoring

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/domainry/domainry-delivery/internal/monitoringmodel"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
)

type persistenceStub struct {
	snapshot monitoringmodel.PersistenceSnapshot
}

func (stub persistenceStub) DeliveryMonitoringSnapshot(context.Context, time.Time) (monitoringmodel.PersistenceSnapshot, error) {
	return stub.snapshot, nil
}

type tracePersistenceStub struct{ persistenceStub }

func (tracePersistenceStub) DeliveryTraceDetail(_ context.Context, request monitoringcontract.TraceDetailRequest, _ monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	payload := json.RawMessage(`{"status":"succeeded"}`)
	digest := sha256.Sum256(payload)
	return monitoringcontract.TraceDetail{
		ContractVersion: monitoringcontract.TraceDetailContractVersion, Owner: request.Owner,
		OwnerExecutionID: request.OwnerExecutionID, ContentReference: request.ContentReference, SpanKind: request.SpanKind,
		Title: "Delivery command", Redacted: true, RetrievedAt: time.Now().UTC(),
		Sections: []monitoringcontract.TraceDetailSection{{
			Key: "state", Label: "State", MediaType: monitoringcontract.TraceDetailMediaTypeJSON, Content: payload,
			PayloadSHA256: hex.EncodeToString(digest[:]), OriginalBytes: int64(len(payload)),
		}},
	}, nil
}

func TestProviderExposesBoundedDeliveryFacts(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	provider, err := NewProvider(persistenceStub{snapshot: monitoringmodel.PersistenceSnapshot{
		FeatureAttachmentHighWater: 8, AcceptanceAttachmentHighWater: 20,
		FeatureBacklog: 4, FeatureArrivals: 3, FeatureStarts: 1, OldestFeatureQueuedAt: now.Add(-20 * time.Minute),
		ReconciliationBacklog: 1, OldestReconciliationAt: now.Add(-time.Hour),
		ReleaseTotal: 4, ReleaseArtifactInvalid: 1, DeploymentTotal: 10, DeploymentGood: 9, DeploymentBad: 1,
	}}, "module")
	if err != nil {
		t.Fatal(err)
	}
	provider.now = func() time.Time { return now }
	observation, err := provider.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := observation.Validate(); err != nil {
		t.Fatal(err)
	}
	if observation.Status != monitoringcontract.OwnerStatusDegraded || observation.Descriptor.Owner != "delivery" || observation.Descriptor.Topology != "module" {
		t.Fatalf("unexpected Delivery owner observation: %#v", observation)
	}
	if got := capacityByKey(observation, capacityFeatureAttachments); got == nil || got.Current == nil || *got.Current != 8 || got.ConfiguredLimit == nil || *got.ConfiguredLimit != 10 || got.State != monitoringcontract.CapacityStateWarning {
		t.Fatalf("feature attachment capacity is not explicit: %#v", got)
	}
	if got := queueByKey(observation, queueFeatureBacklog); got == nil || got.Depth == nil || *got.Depth != 4 || got.ArrivalRate == nil || got.CompletionRate == nil || got.State != monitoringcontract.QueueStateGrowing {
		t.Fatalf("feature backlog is not actionable: %#v", got)
	}
	if got := queueByKey(observation, queueReleaseReconciliation); got == nil || got.Depth == nil || *got.Depth != 1 || got.State != monitoringcontract.QueueStateNotConverging {
		t.Fatalf("reconciliation backlog is not actionable: %#v", got)
	}
	if got := observation.Dependencies[0]; got.State != monitoringcontract.DependencyDegraded || got.ErrorRatio == nil || *got.ErrorRatio != .25 {
		t.Fatalf("release artifact integrity is not visible: %#v", got)
	}
	if got := observation.SLOInputs[0]; got.Total == nil || *got.Total != 10 || got.Bad == nil || *got.Bad != 1 {
		t.Fatalf("deployment completion SLO is incomplete: %#v", got)
	}
}

func TestProviderRejectsMissingSourceAndInvalidTopology(t *testing.T) {
	if _, err := NewProvider(nil, "module"); err == nil {
		t.Fatal("nil persistence source accepted")
	}
	if _, err := NewProvider(persistenceStub{}, "remote"); err == nil {
		t.Fatal("invalid topology accepted")
	}
}

func TestProviderRoutesValidatedDeliveryTraceDetail(t *testing.T) {
	provider, err := NewProvider(tracePersistenceStub{}, "module")
	if err != nil {
		t.Fatal(err)
	}
	executionID := "op_" + strings.Repeat("a", 32)
	request := monitoringcontract.TraceDetailRequest{
		ContractVersion: monitoringcontract.TraceDetailContractVersion, Owner: ownerDelivery,
		OwnerExecutionID: executionID, ContentReference: monitoringmodel.DeliveryCommandContentReference(executionID),
		SpanKind: monitoringmodel.DeliveryCommandSpanKind, OperationKey: monitoringmodel.DeliveryCommandExecuteOperation,
	}
	principal := monitoringcontract.TraceDetailPrincipal{WorkspaceID: "workspace", SubjectID: "operator", RequestID: strings.Repeat("1", 32)}
	detail, err := provider.ResolveTraceDetail(t.Context(), request, principal)
	if err != nil || detail.ValidateFor(request) != nil {
		t.Fatalf("detail=%+v err=%v", detail, err)
	}
}

func TestFeatureBacklogWithoutRecentArrivalsIsNotAWorkerFailure(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	provider, err := NewProvider(persistenceStub{snapshot: monitoringmodel.PersistenceSnapshot{
		FeatureBacklog: 1, OldestFeatureQueuedAt: now.Add(-24 * time.Hour),
	}}, "module")
	if err != nil {
		t.Fatal(err)
	}
	provider.now = func() time.Time { return now }
	observation, err := provider.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	queue := queueByKey(observation, queueFeatureBacklog)
	if queue == nil || queue.State != monitoringcontract.QueueStateStable || observation.Status != monitoringcontract.OwnerStatusHealthy {
		t.Fatalf("manual Delivery backlog was misclassified as a broken worker: queue=%#v status=%s", queue, observation.Status)
	}
}

func capacityByKey(observation monitoringcontract.OwnerObservation, key string) *monitoringcontract.CapacityObservation {
	for index := range observation.Capacities {
		if observation.Capacities[index].Key == key {
			return &observation.Capacities[index]
		}
	}
	return nil
}

func queueByKey(observation monitoringcontract.OwnerObservation, key string) *monitoringcontract.QueueObservation {
	for index := range observation.Queues {
		if observation.Queues[index].Key == key {
			return &observation.Queues[index]
		}
	}
	return nil
}
