package database

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/domainry/domainry-delivery/internal/domain/attachment"
	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
	productdomain "github.com/domainry/domainry-delivery/internal/domain/product"
)

func TestDeliveryMonitoringSnapshotUsesDurableLifecycleFacts(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	oldQueued := now.Add(-10 * time.Minute)
	recentQueued := now.Add(-2 * time.Minute)
	seedProduct(t, store, productdomain.Product{
		ID: "monitoring-product", TenantID: "monitoring-tenant", Name: "Monitoring", Code: "MON", Status: productdomain.ProductActive,
		Revision: 1, CurrentDefinitionRevision: 1, CurrentReleaseRevision: 1, CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		Features: []productdomain.Feature{
			{ID: "monitoring-feature-backlog", Code: "F-001", Status: productdomain.FeatureConfirmed, CurrentRevision: 1, ConfirmedRevision: 1, DeliverySequence: 1, QueuedAt: &oldQueued, CreatedAt: oldQueued, UpdatedAt: oldQueued},
			{ID: "monitoring-feature-started", Code: "F-002", Status: productdomain.FeatureDelivering, CurrentRevision: 1, ConfirmedRevision: 1, DeliverySequence: 2, QueuedAt: &recentQueued, DeliveryRunID: "monitoring-run", CreatedAt: recentQueued, UpdatedAt: now.Add(-time.Minute)},
		},
	})
	// Identical owner IDs, even those starting with "acceptance-", are distinct.
	seedAttachments(t, store, "monitoring-tenant", "monitoring-product", attachment.ForFeature("acceptance-monitoring-run"), 2, now)
	seedAttachments(t, store, "monitoring-tenant", "monitoring-product", attachment.ForAcceptance("acceptance-monitoring-run"), 3, now)
	resolved := now.Add(-time.Minute)
	unknownStarted := now.Add(-2 * time.Minute)
	seedRun(t, store, deliveryrun.DeliveryRun{
		ID: "monitoring-run", TenantID: "monitoring-tenant", Code: "RUN", Stage: deliveryrun.StageRelease, Revision: 1,
		Product: deliveryrun.ProductSnapshot{ID: "monitoring-product"}, CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		Releases: []deliveryrun.Release{
			{ID: "REL-004", Version: "1.0.2", CodeRevision: strings.Repeat("e", 40), ProductRevision: 3,
				ProductRevisionRef: "product://revision/3", ModelSHA256: strings.Repeat("f", 64), EnvironmentRef: "environment://production",
				Status: deliveryrun.ReleaseSmokePassed, CreatedAt: now.Add(-5 * time.Minute),
				DeploymentAttempts: []deliveryrun.DeploymentAttempt{{ID: "ATT-004", Outcome: deliveryrun.DeploymentSmokePassed, StartedAt: now.Add(-2 * time.Minute), ResolvedAt: &resolved}}},
			{ID: "REL-001", Version: "1.0.0", CodeRevision: strings.Repeat("a", 40), ProductRevision: 1, ProductRevisionRef: "product://revision/1", ModelSHA256: strings.Repeat("b", 64), EnvironmentRef: "environment://production", Status: deliveryrun.ReleaseLive, CreatedAt: now.Add(-5 * time.Minute), DeploymentAttempts: []deliveryrun.DeploymentAttempt{{ID: "ATT-001", Outcome: deliveryrun.DeploymentSuccess, StartedAt: now.Add(-2 * time.Minute), ResolvedAt: &resolved}}},
			{ID: "REL-002", Status: deliveryrun.ReleaseNeedsReconciliation, CreatedAt: now.Add(-30 * time.Minute), DeploymentAttempts: []deliveryrun.DeploymentAttempt{{ID: "ATT-002", Outcome: deliveryrun.DeploymentUnknown, StartedAt: unknownStarted}}},
			{ID: "REL-003", Version: "1.0.1", CodeRevision: strings.Repeat("c", 40), ProductRevision: 2, ProductRevisionRef: "product://revision/2", ModelSHA256: strings.Repeat("d", 64), EnvironmentRef: "environment://production", Status: deliveryrun.ReleaseFailed, CreatedAt: now.Add(-4 * time.Minute), DeploymentAttempts: []deliveryrun.DeploymentAttempt{{ID: "ATT-003", Outcome: deliveryrun.DeploymentFailure, StartedAt: now.Add(-2 * time.Minute), ResolvedAt: &resolved}}},
		},
	})

	snapshot, err := store.DeliveryMonitoringSnapshot(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.FeatureAttachmentHighWater != 2 || snapshot.AcceptanceAttachmentHighWater != 3 {
		t.Fatalf("attachment scope capacity is wrong: %#v", snapshot)
	}
	if snapshot.FeatureBacklog != 1 || snapshot.FeatureArrivals != 1 || snapshot.FeatureStarts != 1 || !snapshot.OldestFeatureQueuedAt.Equal(oldQueued) {
		t.Fatalf("feature lifecycle aggregate is wrong: %#v", snapshot)
	}
	if snapshot.ReleaseTotal != 4 || snapshot.ReleaseArtifactInvalid != 1 || snapshot.ReconciliationBacklog != 1 || !snapshot.OldestReconciliationAt.Equal(unknownStarted) {
		t.Fatalf("release integrity aggregate is wrong: %#v", snapshot)
	}
	if snapshot.DeploymentTotal != 2 || snapshot.DeploymentGood != 1 || snapshot.DeploymentBad != 1 {
		t.Fatalf("deployment SLO aggregate is wrong: %#v", snapshot)
	}
}

func seedAttachments(t *testing.T, store *Store, tenantID, productID string, scope attachment.Scope, count int, now time.Time) {
	t.Helper()
	buildID := ""
	if scope.Kind() == attachment.AcceptanceKind {
		buildID = "monitoring-build"
	}
	for index := 0; index < count; index++ {
		id := fmt.Sprintf("attachment-%s-%d", scope.Kind(), index)
		_, err := store.PutAttachment(t.Context(), tenantID, productID, scope, attachment.Metadata{
			ID: id, BuildID: buildID, Filename: id + ".txt", ContentType: "text/plain", Bytes: 1, SHA256: strings.Repeat("a", 64), ContentRef: "domainry-delivery/" + id,
			Active: true, Revision: 1, CreatedBy: "monitor", DeviceID: "device", CreatedAt: now.Add(time.Duration(index) * time.Second).UnixMilli(),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
