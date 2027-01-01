package database

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
	"github.com/domainry/domainry-delivery/internal/domain/product"
	"github.com/domainry/domainry-delivery/internal/monitoringmodel"
	ormquery "github.com/domainry/domainry-orm/query"
)

func (store *Store) DeliveryMonitoringSnapshot(ctx context.Context, now time.Time) (monitoringmodel.PersistenceSnapshot, error) {
	now = now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	features, err := store.featureMonitoringSnapshot(ctx, now)
	if err != nil {
		return monitoringmodel.PersistenceSnapshot{}, err
	}
	releases, err := store.releaseMonitoringSnapshot(ctx)
	if err != nil {
		return monitoringmodel.PersistenceSnapshot{}, err
	}
	attempts, err := store.deploymentMonitoringSnapshot(ctx, now)
	if err != nil {
		return monitoringmodel.PersistenceSnapshot{}, err
	}
	featureAttachments, err := store.attachmentScopeHighWater(ctx, false)
	if err != nil {
		return monitoringmodel.PersistenceSnapshot{}, err
	}
	acceptanceAttachments, err := store.attachmentScopeHighWater(ctx, true)
	if err != nil {
		return monitoringmodel.PersistenceSnapshot{}, err
	}
	return monitoringmodel.PersistenceSnapshot{
		FeatureAttachmentHighWater: featureAttachments, AcceptanceAttachmentHighWater: acceptanceAttachments,
		FeatureBacklog: features.backlog, FeatureArrivals: features.arrivals, FeatureStarts: features.starts, OldestFeatureQueuedAt: features.oldest,
		ReconciliationBacklog: releases.reconciliation, OldestReconciliationAt: releases.oldestReconciliation,
		ReleaseTotal: releases.total, ReleaseArtifactInvalid: releases.invalid,
		DeploymentTotal: attempts.total, DeploymentGood: attempts.good, DeploymentBad: attempts.bad,
	}, nil
}

type featureMonitoring struct {
	backlog, arrivals, starts int64
	oldest                    time.Time
}

func (store *Store) featureMonitoringSnapshot(ctx context.Context, now time.Time) (featureMonitoring, error) {
	windowStart := now.Add(-monitoringmodel.ObservationWindow).UnixMilli()
	backlog := ormquery.Equal("status", product.FeatureConfirmed)
	arrived := ormquery.And(ormquery.IsNotNull("queued_at"), ormquery.GreaterThanOrEqual("queued_at", windowStart))
	started := ormquery.And(ormquery.In("status", product.FeatureDelivering, product.FeatureInstalled), ormquery.GreaterThanOrEqual("updated_at", windowStart))
	statement, arguments, err := ormquery.NewSelectBuilder(store.renderer, TableFeatures).Projections(
		ormquery.Project(conditionalCount(backlog)), ormquery.Project(conditionalCount(arrived)), ormquery.Project(conditionalCount(started)),
		ormquery.Project(ormquery.Min(ormquery.CaseWhen(backlog, ormquery.Column("queued_at")))),
	).Build()
	if err != nil {
		return featureMonitoring{}, err
	}
	var out featureMonitoring
	var oldest sql.NullInt64
	if err := store.db.QueryRowContext(ctx, statement, arguments...).Scan(&out.backlog, &out.arrivals, &out.starts, &oldest); err != nil {
		return featureMonitoring{}, fmt.Errorf("aggregate Delivery feature monitoring: %w", err)
	}
	if oldest.Valid {
		out.oldest = time.UnixMilli(oldest.Int64).UTC()
	}
	return out, nil
}

type releaseMonitoring struct {
	total, invalid, reconciliation int64
	oldestReconciliation           time.Time
}

func (store *Store) releaseMonitoringSnapshot(ctx context.Context) (releaseMonitoring, error) {
	reconciliation := ormquery.Equal("status", deliveryrun.ReleaseNeedsReconciliation)
	statement, arguments, err := ormquery.NewSelectBuilder(store.renderer, TableReleases).Projections(
		ormquery.Project(ormquery.CountAll()), ormquery.Project(conditionalCount(ormquery.Equal("artifacts_complete", false))),
		ormquery.Project(conditionalCount(reconciliation)), ormquery.Project(ormquery.Min(ormquery.CaseWhen(reconciliation, ormquery.Column("status_at")))),
	).Build()
	if err != nil {
		return releaseMonitoring{}, err
	}
	var out releaseMonitoring
	var oldest sql.NullInt64
	if err := store.db.QueryRowContext(ctx, statement, arguments...).Scan(&out.total, &out.invalid, &out.reconciliation, &oldest); err != nil {
		return releaseMonitoring{}, fmt.Errorf("aggregate Delivery release monitoring: %w", err)
	}
	if oldest.Valid {
		out.oldestReconciliation = time.UnixMilli(oldest.Int64).UTC()
	}
	return out, nil
}

type deploymentMonitoring struct{ total, good, bad int64 }

func (store *Store) deploymentMonitoringSnapshot(ctx context.Context, now time.Time) (deploymentMonitoring, error) {
	resolved := ormquery.And(ormquery.IsNotNull("resolved_at"), ormquery.NotEqual("outcome", deliveryrun.DeploymentSmokePassed),
		ormquery.GreaterThanOrEqual("resolved_at", now.Add(-monitoringmodel.ObservationWindow).UnixMilli()))
	good := ormquery.And(resolved, ormquery.In("outcome", deliveryrun.DeploymentSuccess, deliveryrun.DeploymentUnpublished))
	bad := ormquery.And(resolved, ormquery.In("outcome", deliveryrun.DeploymentFailure, deliveryrun.DeploymentCancelled, deliveryrun.DeploymentUnknown))
	statement, arguments, err := ormquery.NewSelectBuilder(store.renderer, TableReleaseAttempts).Projections(
		ormquery.Project(conditionalCount(resolved)), ormquery.Project(conditionalCount(good)), ormquery.Project(conditionalCount(bad)),
	).Build()
	if err != nil {
		return deploymentMonitoring{}, err
	}
	var out deploymentMonitoring
	if err := store.db.QueryRowContext(ctx, statement, arguments...).Scan(&out.total, &out.good, &out.bad); err != nil {
		return deploymentMonitoring{}, fmt.Errorf("aggregate Delivery deployment monitoring: %w", err)
	}
	return out, nil
}

func (store *Store) attachmentScopeHighWater(ctx context.Context, acceptance bool) (int64, error) {
	predicate := ormquery.And(ormquery.Equal("active", true), ormquery.NotLike("feature_id", "acceptance-%"))
	if acceptance {
		predicate = ormquery.And(ormquery.Equal("active", true), ormquery.Like("feature_id", "acceptance-%"))
	}
	count := ormquery.CountAll()
	statement, arguments, err := ormquery.NewSelectBuilder(store.renderer, TableFeatureAttachments).
		Projections(ormquery.Project(count)).Where(predicate).
		GroupBy(ormquery.Column("tenant_id"), ormquery.Column("product_id"), ormquery.Column("feature_id")).
		OrderBy(ormquery.DescendingExpression(count)).Limit(1).Build()
	if err != nil {
		return 0, err
	}
	var highWater int64
	err = store.db.QueryRowContext(ctx, statement, arguments...).Scan(&highWater)
	if err == nil {
		return highWater, nil
	}
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return 0, fmt.Errorf("aggregate Delivery attachment scope monitoring: %w", err)
}

func conditionalCount(predicate ormquery.Predicate) ormquery.Expression {
	return ormquery.Coalesce(ormquery.Sum(ormquery.CaseWhen(predicate, int64(1)).Else(int64(0))), ormquery.Value(int64(0)))
}
