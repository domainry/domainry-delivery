package monitoring

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/domainry/domainry-delivery/internal/domain/attachment"
	"github.com/domainry/domainry-delivery/internal/monitoringmodel"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	monitoringmodulehost "github.com/domainry/domainry-monitoring-sdk/modulehost"
)

const (
	ownerDelivery                            = "delivery"
	capacityFeatureAttachments               = "delivery.feature_attachment_slots"
	capacityAcceptanceAttachments            = "delivery.acceptance_attachment_slots"
	queueFeatureBacklog                      = "delivery.feature_backlog"
	queueReleaseReconciliation               = "delivery.release_reconciliation"
	dependencyReleaseArtifactIntegrity       = "delivery.release_artifact_integrity"
	sloDeploymentCompletion                  = "delivery.deployment_completion"
	freshnessSeconds                   int64 = 30
)

type PersistenceSource interface {
	DeliveryMonitoringSnapshot(context.Context, time.Time) (monitoringmodel.PersistenceSnapshot, error)
}

type TraceDetailSource interface {
	DeliveryTraceDetail(context.Context, monitoringcontract.TraceDetailRequest, monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error)
}

type Provider struct {
	source     PersistenceSource
	descriptor monitoringcontract.OwnerDescriptor
	now        func() time.Time
}

func NewProvider(source PersistenceSource, topology string) (*Provider, error) {
	if source == nil {
		return nil, fmt.Errorf("Delivery monitoring persistence source is required")
	}
	if topology != "module" && topology != "saas" {
		return nil, fmt.Errorf("Delivery monitoring topology %q is invalid", topology)
	}
	descriptor := monitoringcontract.SealOwnerDescriptor(monitoringcontract.OwnerDescriptor{
		Owner: ownerDelivery, Module: ownerDelivery, Service: "domainry-delivery", Topology: topology, FreshnessSeconds: freshnessSeconds,
		CapacityKeys:   []string{capacityFeatureAttachments, capacityAcceptanceAttachments},
		QueueKeys:      []string{queueFeatureBacklog, queueReleaseReconciliation},
		DependencyKeys: []string{dependencyReleaseArtifactIntegrity}, SLOKeys: []string{sloDeploymentCompletion},
	})
	return &Provider{source: source, descriptor: descriptor, now: func() time.Time { return time.Now().UTC() }}, nil
}

func (provider *Provider) Descriptor() monitoringcontract.OwnerDescriptor { return provider.descriptor }

func (provider *Provider) ResolveTraceDetail(ctx context.Context, request monitoringcontract.TraceDetailRequest, principal monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	if err := request.Validate(); err != nil || request.Owner != ownerDelivery {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorInvalid, err)
	}
	if err := principal.Validate(); err != nil {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorDenied, err)
	}
	source, ok := provider.source.(TraceDetailSource)
	if !ok || source == nil {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, nil)
	}
	detail, err := source.DeliveryTraceDetail(ctx, request, principal)
	if err != nil {
		return monitoringcontract.TraceDetail{}, err
	}
	if err := detail.ValidateFor(request); err != nil {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	return detail, nil
}

func (provider *Provider) Observe(ctx context.Context) (monitoringcontract.OwnerObservation, error) {
	observedAt := provider.now().UTC()
	snapshot, err := provider.source.DeliveryMonitoringSnapshot(ctx, observedAt)
	if err != nil {
		return monitoringcontract.OwnerObservation{}, err
	}
	observation := monitoringcontract.OwnerObservation{
		Descriptor: provider.descriptor, ObservedAt: observedAt,
		Capacities: []monitoringcontract.CapacityObservation{
			attachmentCapacity(capacityFeatureAttachments, "feature_attachment_scope", snapshot.FeatureAttachmentHighWater, attachment.MaxPerFeature, "delivery.feature_attachment_slots", observedAt),
			attachmentCapacity(capacityAcceptanceAttachments, "acceptance_attachment_scope", snapshot.AcceptanceAttachmentHighWater, attachment.MaxPerAcceptanceReview, "delivery.acceptance_attachment_slots", observedAt),
		},
		Queues: []monitoringcontract.QueueObservation{
			featureQueue(snapshot, observedAt), reconciliationQueue(snapshot, observedAt),
		},
		Dependencies: []monitoringcontract.DependencyObservation{releaseArtifactDependency(snapshot, observedAt)},
		SLOInputs:    []monitoringcontract.SLOInput{deploymentCompletionSLO(snapshot, observedAt)},
	}
	observation.Status = deliveryStatus(observation)
	return observation.Normalize(), nil
}

func attachmentCapacity(key, kind string, current int64, limit int, profile string, observedAt time.Time) monitoringcontract.CapacityObservation {
	state := monitoringcontract.CapacityStateNormal
	ratio := float64(current) / float64(limit)
	switch {
	case current >= int64(limit):
		state = monitoringcontract.CapacityStateExhausted
	case ratio >= .9:
		state = monitoringcontract.CapacityStateCritical
	case ratio >= .7:
		state = monitoringcontract.CapacityStateWarning
	}
	return monitoringcontract.CapacityObservation{
		Key: key, Owner: ownerDelivery, ResourceKind: kind,
		Meta:    monitoringcontract.AvailableMeta(observedAt, "delivery_attachment_scopes", "attachments", 0),
		Current: monitoringcontract.Number(float64(current)), ConfiguredLimit: monitoringcontract.Number(float64(limit)), State: state, ThresholdProfile: profile,
	}
}

func featureQueue(snapshot monitoringmodel.PersistenceSnapshot, observedAt time.Time) monitoringcontract.QueueObservation {
	windowSeconds := monitoringmodel.ObservationWindow.Seconds()
	arrivalRate := float64(snapshot.FeatureArrivals) / windowSeconds
	completionRate := float64(snapshot.FeatureStarts) / windowSeconds
	state := monitoringcontract.QueueStateStable
	switch {
	case snapshot.FeatureBacklog > 0 && arrivalRate > completionRate:
		state = monitoringcontract.QueueStateGrowing
	case snapshot.FeatureBacklog > 0 && completionRate > arrivalRate:
		state = monitoringcontract.QueueStateConverging
	}
	out := monitoringcontract.QueueObservation{
		Key: queueFeatureBacklog, Owner: ownerDelivery,
		Meta:  monitoringcontract.AvailableMeta(observedAt, "delivery_feature_lifecycle", "features", int64(windowSeconds)),
		Depth: monitoringcontract.Number(float64(snapshot.FeatureBacklog)), ArrivalRate: monitoringcontract.Number(arrivalRate), CompletionRate: monitoringcontract.Number(completionRate), State: state,
	}
	if !snapshot.OldestFeatureQueuedAt.IsZero() {
		out.OldestAgeSeconds = monitoringcontract.Number(math.Max(observedAt.Sub(snapshot.OldestFeatureQueuedAt).Seconds(), 0))
	}
	if snapshot.FeatureBacklog > 0 && completionRate > arrivalRate {
		out.DrainETASeconds = monitoringcontract.Number(float64(snapshot.FeatureBacklog) / (completionRate - arrivalRate))
	}
	return out
}

func reconciliationQueue(snapshot monitoringmodel.PersistenceSnapshot, observedAt time.Time) monitoringcontract.QueueObservation {
	state := monitoringcontract.QueueStateStable
	if snapshot.ReconciliationBacklog > 0 {
		state = monitoringcontract.QueueStateNotConverging
	}
	out := monitoringcontract.QueueObservation{
		Key: queueReleaseReconciliation, Owner: ownerDelivery,
		Meta:  monitoringcontract.AvailableMeta(observedAt, "delivery_release_states", "releases", 0),
		Depth: monitoringcontract.Number(float64(snapshot.ReconciliationBacklog)), State: state,
	}
	if !snapshot.OldestReconciliationAt.IsZero() {
		out.OldestAgeSeconds = monitoringcontract.Number(math.Max(observedAt.Sub(snapshot.OldestReconciliationAt).Seconds(), 0))
	}
	return out
}

func releaseArtifactDependency(snapshot monitoringmodel.PersistenceSnapshot, observedAt time.Time) monitoringcontract.DependencyObservation {
	state := monitoringcontract.DependencyAvailable
	if snapshot.ReleaseArtifactInvalid > 0 {
		state = monitoringcontract.DependencyDegraded
	}
	out := monitoringcontract.DependencyObservation{
		Key: dependencyReleaseArtifactIntegrity, Owner: ownerDelivery, Kind: "release_manifest", Required: true,
		Meta: monitoringcontract.AvailableMeta(observedAt, "delivery_release_artifacts", "state", 0), State: state,
	}
	if snapshot.ReleaseTotal > 0 {
		out.ErrorRatio = monitoringcontract.Number(float64(snapshot.ReleaseArtifactInvalid) / float64(snapshot.ReleaseTotal))
	}
	return out
}

func deploymentCompletionSLO(snapshot monitoringmodel.PersistenceSnapshot, observedAt time.Time) monitoringcontract.SLOInput {
	return monitoringcontract.SLOInput{
		Key: sloDeploymentCompletion, Owner: ownerDelivery,
		Meta:      monitoringcontract.AvailableMeta(observedAt, "delivery_deployment_attempts", "attempts", int64(monitoringmodel.ObservationWindow.Seconds())),
		Objective: monitoringcontract.Number(.99), Total: monitoringcontract.Number(float64(snapshot.DeploymentTotal)),
		Good: monitoringcontract.Number(float64(snapshot.DeploymentGood)), Bad: monitoringcontract.Number(float64(snapshot.DeploymentBad)),
	}
}

func deliveryStatus(observation monitoringcontract.OwnerObservation) monitoringcontract.OwnerStatus {
	for _, dependency := range observation.Dependencies {
		if dependency.Required && dependency.State == monitoringcontract.DependencyUnavailable {
			return monitoringcontract.OwnerStatusUnavailable
		}
	}
	status := monitoringcontract.OwnerStatusHealthy
	for _, capacity := range observation.Capacities {
		if capacity.State == monitoringcontract.CapacityStateWarning || capacity.State == monitoringcontract.CapacityStateCritical || capacity.State == monitoringcontract.CapacityStateExhausted {
			status = monitoringcontract.OwnerStatusDegraded
		}
	}
	for _, queue := range observation.Queues {
		if queue.State == monitoringcontract.QueueStateGrowing || queue.State == monitoringcontract.QueueStateNotConverging {
			status = monitoringcontract.OwnerStatusDegraded
		}
	}
	for _, dependency := range observation.Dependencies {
		if dependency.Required && dependency.State != monitoringcontract.DependencyAvailable {
			status = monitoringcontract.OwnerStatusDegraded
		}
	}
	for _, slo := range observation.SLOInputs {
		if slo.Total != nil && slo.Bad != nil && *slo.Total > 0 && *slo.Bad / *slo.Total > .01 {
			status = monitoringcontract.OwnerStatusDegraded
		}
	}
	return status
}

var _ monitoringmodulehost.Provider = (*Provider)(nil)
var _ monitoringmodulehost.TraceDetailResolver = (*Provider)(nil)
