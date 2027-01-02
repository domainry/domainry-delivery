package database

import (
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/testfixture"
	httpapi "github.com/domainry/domainry-delivery/internal/transport/http"
)

// Feature codes start again at F-001 for each Product. DeliveryRun IDs
// share one namespace across all products in this tenant.
func TestDeckStartsSameCodeInTwoProjects(t *testing.T) {
	desktop := os.Getenv("DOMAINRY_TEST_DECK_DESKTOP")
	if desktop == "" {
		t.Skip("requires the native Deck procurement fixture")
	}
	const tenant = testfixture.DemoTenantID
	store := openTestStore(t)
	defer store.Close()
	service := application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store})
	handler := httpapi.New(service, "qa-test")
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-only-start" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
		actor := domain.Actor{ID: "m-business", Kind: domain.ActorHuman}
		ctx := application.WithTrustedPrincipal(r.Context(), tenant, actor,
			application.PermissionProductRead, application.PermissionProductWrite, application.PermissionDeliveryRunRead)
		handler.ServeHTTP(w, r.WithContext(ctx))
	}))
	defer server.Close()
	projects := []string{"north", "south"}
	for _, key := range projects {
		base := testfixture.DemoProduct(time.Now().UTC())
		base.ID, base.Code = "project-"+key, key
		base.Features = base.Features[:1]
		base.Features[0].ID, base.Features[0].Code = "feature-"+key, "F-001"
		seedProduct(t, store, base)
	}
	for _, key := range projects {
		runDeckDiscussion(t, desktop, server.URL, tenant, "project-"+key,
			"delivery_application::delivery_start::tests::start_confirmed_procurement_delivery",
			"DOMAINRY_TEST_DECK_FEATURE=feature-"+key)
	}
	ids := make(map[string]bool)
	for _, key := range projects {
		selected, err := store.GetProduct(t.Context(), tenant, "project-"+key)
		if err != nil || len(selected.Features) != 1 || selected.Revision != 2 {
			t.Fatalf("unexpected product state for %s: %v", key, err)
		}
		run, err := store.Get(t.Context(), tenant, selected.Features[0].DeliveryRunID)
		if err != nil || ids[run.ID] || run.Product.ID != selected.ID || run.Code != "F-001-RUN" ||
			run.Feature.ID != "feature-"+key || run.Feature.Source.ProductID != selected.ID ||
			run.Feature.Source.FeatureID != run.Feature.ID {
			t.Fatalf("delivery crossed project boundaries for %s: %v", key, err)
		}
		ids[run.ID] = true
	}
	if posts.Load() != 2 {
		t.Fatalf("expected exactly one start per project, got %d", posts.Load())
	}
	t.Log("two F-001 features in one tenant: two starts, two different runs, both sources matched")
}
