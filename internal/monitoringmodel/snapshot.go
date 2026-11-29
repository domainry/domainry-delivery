package monitoringmodel

import "time"

const ObservationWindow = 5 * time.Minute

type PersistenceSnapshot struct {
	FeatureAttachmentHighWater    int64
	AcceptanceAttachmentHighWater int64
	FeatureBacklog                int64
	FeatureArrivals               int64
	FeatureStarts                 int64
	OldestFeatureQueuedAt         time.Time
	ReconciliationBacklog         int64
	OldestReconciliationAt        time.Time
	ReleaseTotal                  int64
	ReleaseArtifactInvalid        int64
	DeploymentTotal               int64
	DeploymentGood                int64
	DeploymentBad                 int64
}
