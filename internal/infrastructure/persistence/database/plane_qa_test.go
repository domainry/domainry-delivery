package database

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
	"github.com/domainry/domainry-delivery/internal/infrastructure/attachmentstorage"
	"github.com/domainry/domainry-delivery/internal/testfixture"
	httpapi "github.com/domainry/domainry-delivery/internal/transport/http"
	"github.com/domainry/domainry-delivery/internal/utcjson"
)

// The runner is built in Plane with its own module graph. Use the production
// HTTP handler and SQLite repository, with a test-only authenticated principal.
// Only the isolated test business principal may issue acceptance commands.
// No production credential is available to the runner.
func TestProcurementQAFromPlane(t *testing.T) {
	dir := os.Getenv("DOMAINRY_TEST_PLANE_QA")
	if dir == "" {
		t.Skip("run make procurement-qa-integration in Plane")
	}
	exerciseProcurementQA(t, dir, strings.Repeat("b", 40), verifiedGitRevision, strings.Repeat("c", 40), qaFailure)
}

type procurementRepair int

const (
	qaFailure procurementRepair = iota
	businessReturn
	deploymentFailure
)

func TestDeckProcurementQAFromPlane(t *testing.T) {
	runDeckQAFromPlane(t, qaFailure)
}

func TestDeckProcurementRetestFromPlane(t *testing.T) {
	runDeckQAFromPlane(t, businessReturn)
}

func TestDeckProcurementDeploymentFromPlane(t *testing.T) {
	runDeckQAFromPlane(t, deploymentFailure)
}

func runDeckQAFromPlane(t *testing.T, kind procurementRepair) {
	t.Helper()
	dir := os.Getenv("DOMAINRY_TEST_DECK_QA")
	if dir == "" {
		t.Skip("run make procurement-deck-qa-integration in Plane")
	}
	candidate := func(label string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, label+".revision"))
		if err != nil || !strings.HasPrefix(string(raw), "workspace-") {
			t.Fatalf("missing Deck candidate %s", label)
		}
		return string(raw)
	}
	if kind != qaFailure {
		exerciseProcurementQA(t, dir, "", candidate("observations"), candidate("repair"), kind)
		return
	}
	exerciseProcurementQA(t, dir, candidate("fault"), candidate("observations"), "", kind)
}

func exerciseProcurementQA(t *testing.T, dir, prior, verified, repair string, kind procurementRepair) {
	t.Helper()
	store := openTestStore(t)
	defer store.Close()
	files, err := attachmentstorage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service := application.NewService(application.Ports{Products: store, Runs: store, Lifecycle: store, Conversations: store, AttachmentRecords: store, Attachments: files})
	actor := domain.Actor{ID: "qa-agent", Kind: domain.ActorAgent}
	handler := httpapi.New(service, "qa-test")
	var posts atomic.Int32
	tenant := testfixture.DemoTenantID
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/delivery/descriptor" {
			if r.Header.Get("Authorization") != "" {
				t.Error("credential sent before audience check")
			}
			handler.ServeHTTP(w, r)
			return
		}
		principal := actor
		switch r.Header.Get("Authorization") {
		case "Bearer test-only-owner", "Bearer test-only-planner":
			principal = domain.Actor{ID: "product-owner", Kind: domain.ActorHuman}
			if r.Header.Get("Authorization") == "Bearer test-only-planner" {
				principal = domain.Actor{ID: "pm-agent", Kind: domain.ActorAgent}
			}
			ctx := application.WithTrustedPrincipal(r.Context(), tenant, principal, application.PermissionProductRead, application.PermissionProductWrite)
			handler.ServeHTTP(w, r.WithContext(ctx))
			return
		case "Bearer test-only-reader":
			if r.Method != http.MethodGet {
				t.Errorf("release reader attempted a write")
				w.WriteHeader(http.StatusForbidden)
				return
			}
			principal = domain.Actor{ID: "release-reader", Kind: domain.ActorSystem}
			ctx := application.WithTrustedPrincipal(r.Context(), tenant, principal, application.PermissionDeliveryRunRead)
			handler.ServeHTTP(w, r.WithContext(ctx))
			return
		case "Bearer test-only-business":
			principal = domain.Actor{ID: "m-business", Kind: domain.ActorHuman}
		case "Bearer test-only-qa":
		default:
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ctx := application.WithTrustedPrincipal(r.Context(), tenant, principal, application.PermissionDeliveryRunRead, application.PermissionDeliveryRunWrite)
		r = r.WithContext(ctx)
		if r.Method == http.MethodPost && principal.Kind == domain.ActorAgent && posts.Add(1) == 3 && prior != "" {
			// Persist a QA decision, then simulate a gateway losing the reply.
			saved := httptest.NewRecorder()
			handler.ServeHTTP(saved, r)
			if saved.Code != 200 {
				t.Errorf("dropped command failed with HTTP %d", saved.Code)
			}
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	fixture := prepareProcurementDelivery(t, dir, server.URL, store, service)
	run := fixture.run
	// Before implementation, the confirmed Feature is the only source of
	// approved roles. Exercise the actual read-only SDK and CLI boundary.
	for _, revision := range []string{"2", "1"} {
		cmd := exec.CommandContext(t.Context(), filepath.Join(dir, "business-acceptance"), "prepare-roles",
			"-delivery-url", server.URL, "-delivery-runtime-id", "qa-test", "-delivery-tenant", tenant,
			"-delivery-run-ids", run.ID, "-product", run.Product.ID, "-feature-revision", revision,
			"-contract", filepath.Join(dir, "contract.json"))
		cmd.Env = append(cmd.Environ(), "DOMAINRY_DELIVERY_REVIEW_TOKEN=test-only-reader")
		output, err := cmd.Output()
		if revision == "2" {
			if err == nil || len(output) != 0 {
				t.Fatal("unconfirmed revision produced a Journey role selection")
			}
			continue
		}
		if failure, ok := err.(*exec.ExitError); ok {
			t.Fatalf("read confirmed roles: %s", failure.Stderr)
		}
		if err != nil || strings.TrimSpace(string(output)) != `{"role_keys":["buyer","viewer","reviewer","manager","rule_admin"]}` {
			t.Fatalf("unexpected selection of procurement roles: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "journey-identity.json"), output, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Log("read-only selection includes five confirmed roles and rejects a different feature revision before implementation")
	deck := strings.HasPrefix(verified, "workspace-")
	if deck {
		for _, rev := range []string{prior, verified, repair} {
			if rev == "" {
				continue
			}
			hash, err := os.ReadFile(filepath.Join(dir, rev+".model-sha256"))
			if err != nil {
				t.Fatal(err)
			}
			fixture.models[rev] = string(hash)
		}
		selectPlaneQATarget(t, dir, server.URL, tenant, run.ID, "before-build", false)
	}
	submit := func(capture, rev, want string, successful bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		pin, err := os.ReadFile(filepath.Join(dir, capture+".sha256"))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "business-acceptance"), "record-qa", "-capture-sha256", string(pin), "-url", server.URL, "-runtime-id", "qa-test",
			"-tenant", tenant, "-run", run.ID, "-code-revision", rev, "-contract", filepath.Join(dir, "contract.json"),
			"-capture", filepath.Join(dir, capture), "-out", filepath.Join(dir, "output"))
		if strings.HasPrefix(rev, "workspace-") {
			source := capture
			if baseline := deckQABaseline(capture); baseline != "" {
				cmd.Args = append(cmd.Args, "-baseline-capture", filepath.Join(dir, baseline))
			}
			if capture == "retest" {
				source = "repair"
				cmd.Args = append(cmd.Args, "-retest-workspace", planeQAWorkspace(t, dir, "pending_retest", rev))
			}
			review, err := os.ReadFile(filepath.Join(dir, source+".deck-sha256"))
			if err != nil {
				t.Fatal(err)
			}
			cmd.Args = append(cmd.Args, "-deck-sha256", string(review))
			target, err := os.ReadFile(filepath.Join(dir, capture+".target-sha256"))
			if err != nil {
				t.Fatal(err)
			}
			cmd.Args = append(cmd.Args, "-target-sha256", string(target))
		}
		cmd.Env = append(cmd.Environ(), "DOMAINRY_DELIVERY_QA_TOKEN=test-only-qa")
		output, err := cmd.CombinedOutput()
		if (err == nil) != successful || !strings.Contains(string(output), want) || strings.Contains(string(output), "test-only-qa") {
			t.Fatalf("expected %s, got %v %s", want, err, output)
		}
		*run, err = loadRunState(t.Context(), store.db, store.renderer, tenant, run.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	if kind != qaFailure {
		fixture.implement(verified)
		collectSelectedProject(t, dir, server.URL, tenant, run.ID, "observations", "baseline")
		submit("observations", verified, "qa_recorded", true)
		if run.Stage != deliveryrun.StageAcceptance || len(run.QualityRuns) != 6 {
			t.Fatal("expected initial candidate to pass all six frozen checks")
		}
		if kind == deploymentFailure {
			exerciseDeploymentRepair(t, dir, server.URL, fixture, submit, verified, repair)
			return
		}
		exerciseBusinessReview(t, dir, server.URL, store, fixture, submit, verified, repair)
		verifyPlaneRelease(t, dir, server.URL, *run, repair, "pending_retest", true)
		return
	}
	fixture.implement(prior)
	if deck {
		collectSelectedProject(t, dir, server.URL, tenant, run.ID, "fault", "baseline")
	}
	submit("fault", prior, "repair_required", false)
	if run.Stage != deliveryrun.StageDevelopment || len(run.QualityRuns) != 1 || run.QualityRuns[0].Result != deliveryrun.ResultFail ||
		!strings.Contains(run.QualityRuns[0].Note, "self_error") || len(run.DeliveryUnits[0].DevelopmentRepairItems) != 1 {
		t.Fatal("QA did not open the expected repair")
	}
	submit("fault", prior, "repair_required", false)
	if posts.Load() != 1 {
		t.Fatal("duplicate repair on retry")
	}
	if deck {
		selectPlaneQATarget(t, dir, server.URL, tenant, run.ID, "during-repair", false)
	}
	fixture.implement(verified)
	if deck {
		collectSelectedProject(t, dir, server.URL, tenant, run.ID, "observations", "product")
	}
	submit("fault", prior, "executable code revision", false)
	submit("observations", verified, "not acknowledged", false)
	if len(run.QualityRuns) != 3 {
		t.Fatalf("lost response did not persist the first two passes: %d", len(run.QualityRuns))
	}
	if deck {
		selectPlaneQATarget(t, dir, server.URL, tenant, run.ID, "after-lost-reply", false)
	}
	submit("observations", verified, "qa_recorded", true)
	revision := run.Revision
	submit("observations", verified, "qa_recorded", true)
	if run.Revision != revision || posts.Load() != 7 || len(run.QualityRuns) != 7 || run.Stage != deliveryrun.StageAcceptance ||
		run.AcceptanceReview == nil || run.AcceptanceReview.AcceptedBy != "" || run.AcceptanceReview.AcceptedAt != nil ||
		run.DeliveryUnits[0].DevelopmentRepairItems[0].Status != deliveryrun.DevelopmentTodoCompleted {
		t.Fatal("QA must stop at business review and retain the original failure")
	}
	for _, q := range run.QualityRuns[1:] {
		if q.GitRevision != verified || q.Result != deliveryrun.ResultPass || q.ExecutedBy != actor.ID || len(q.EvidenceRefs) != 3 {
			t.Fatal("invalid persisted QA")
		}
		for _, ref := range q.EvidenceRefs {
			if !strings.HasPrefix(ref, "workspace:"+verified+"#evidence:qa/") {
				t.Fatal("persisted evidence belongs to another candidate")
			}
		}
	}
	projections, err := utcjson.Marshal([]deliveryrun.Projection{deliveryrun.ProjectionFor(*run)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pending-review.json"), projections, 0600); err != nil {
		t.Fatal(err)
	}
	t.Log("1 failure, 1 completed repair, 6 passes, 7 writes including lost reply and retries, business acceptance pending")
	verifyPlaneRelease(t, dir, server.URL, *run, verified, "qa_recorded", false)
	if deck {
		if deckQABaseline("observations") != "" {
			exerciseBusinessReview(t, dir, server.URL, store, fixture, submit, verified, "")
			verifyPlaneRelease(t, dir, server.URL, *run, verified, "qa_recorded", true)
		}
		return
	}
	t.Run("business_return_and_retest", func(t *testing.T) {
		exerciseBusinessReview(t, dir, server.URL, store, fixture, submit, verified, repair)
	})
	if !t.Failed() {
		verifyPlaneRelease(t, dir, server.URL, *run, strings.Repeat("c", 40), "pending_retest", true)
	}
}
