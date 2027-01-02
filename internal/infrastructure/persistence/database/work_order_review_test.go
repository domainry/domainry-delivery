package database

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	sdk "github.com/domainry/domainry-delivery-sdk"
	"github.com/domainry/domainry-delivery-sdk/contract"
	"github.com/domainry/domainry-delivery-sdk/remote"
	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
	"github.com/domainry/domainry-delivery/internal/domain/product"
	"github.com/domainry/domainry-delivery/internal/infrastructure/attachmentstorage"
	"github.com/domainry/domainry-delivery/internal/testfixture"
	httpapi "github.com/domainry/domainry-delivery/internal/transport/http"
	"github.com/domainry/domainry-delivery/internal/utcjson"
)

// Plane validates the observations. This isolated fixture owns the Delivery
// lifecycle and uses the same HTTP commands and attachments as the desktop.
func TestWorkOrderReviewFromPlane(t *testing.T) {
	dir, revision := os.Getenv("DOMAINRY_TEST_WORK_ORDER_CAPTURE"), os.Getenv("DOMAINRY_TEST_WORK_ORDER_REVISION")
	if dir == "" || revision == "" {
		t.Skip("run make work-order-delivery-integration in Plane")
	}
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	var record struct {
		Tenant string `json:"tenant"`
		Model  string `json:"model_sha256"`
		Photo  string `json:"photo"`
	}
	var spec contract.FeatureSpecification
	if json.Unmarshal(read("record.json"), &record) != nil || record.Tenant != "tenant-primary" || record.Photo == "" ||
		json.Unmarshal(read("specification.json"), &spec) != nil || len(spec.Acceptance) != 2 || revision != fmt.Sprintf("workspace-%x", sha256.Sum256(read("source.json"))) {
		t.Fatal("missing work order capture or mismatched revision")
	}
	for i, id := range []string{"T7-P1", "T7-N1"} {
		if spec.Acceptance[i].ID != id || spec.Acceptance[i].Title == "" || !json.Valid(read(id+".json")) {
			t.Fatalf("missing checked observation %s", id)
		}
	}
	store := openTestStore(t)
	defer store.Close()
	files, err := attachmentstorage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service := application.NewService(application.Ports{
		Products: store, Runs: store, Lifecycle: store, Conversations: store, AttachmentRecords: store, Attachments: files,
	})
	server := workOrderServer(service, record.Tenant)
	defer server.Close()
	client, err := remote.Open(t.Context(), remote.Config{BaseURL: server.URL, RuntimeID: "desk-review"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close(context.WithoutCancel(t.Context()))
	fixture := prepareWorkOrderDelivery(t, store, service, client, record.Tenant, spec)
	fixture.models[revision] = record.Model
	fixture.implement(revision)
	run := fixture.run
	qa := sdk.WithAccessToken(t.Context(), "test-only-qa")
	business := sdk.WithAccessToken(t.Context(), "test-only-business")
	reader := sdk.WithAccessToken(t.Context(), "test-only-reader")
	png := read("review.png")
	shot := contract.AcceptanceAttachmentUpload{ClientID: "review-shot", DeviceID: "desk-review", Filename: "review.png", Data: png}
	_, err = client.UploadAcceptanceAttachment(business, run.TenantID, run.ID, shot)
	var failure *sdk.Error
	if !errors.As(err, &failure) || failure.Code != "acceptance_stage_invalid" {
		t.Fatalf("expected an early upload rejection, got %v", err)
	}
	for i, tc := range run.TestCases {
		id := spec.Acceptance[i].ID
		payload := contract.QualityRecordPayload{
			TestCaseID: tc.ID, GitRevision: revision, Result: contract.ResultPass, Note: spec.Acceptance[i].Title,
			EvidenceRefs: []string{"workspace:" + revision + "#evidence:" + id + ".json"},
		}
		cmd, err := contract.NewCommand("desk-"+id, run.Revision, payload)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			p, err := client.DispatchDeliveryRun(qa, run.TenantID, run.ID, cmd)
			if err != nil || p.Revision != run.Revision+1 || len(p.DeliveryRun.QualityRuns) != i+1 {
				t.Fatalf("QA submission or replay %s: %v", id, err)
			}
		}
		saved, err := loadRunState(t.Context(), store.db, store.renderer, run.TenantID, run.ID)
		if err != nil || saved.Revision != run.Revision+1 || len(saved.QualityRuns) != i+1 ||
			saved.QualityRuns[i].BuildID != run.ExecutableRevision.BuildID || saved.QualityRuns[i].TestCaseID != tc.ID {
			t.Fatalf("QA persistence %s: %v", id, err)
		}
		*run = saved
	}
	if len(run.QualityRuns) != 2 || run.Stage != deliveryrun.StageAcceptance || run.AcceptanceReview == nil ||
		run.AcceptanceReview.CandidateBuildID != run.ExecutableRevision.BuildID || run.AcceptanceReview.AcceptedBy != "" {
		t.Fatal("QA must open, never confirm, the work order review")
	}
	_, err = client.UploadAcceptanceAttachment(reader, run.TenantID, run.ID, shot)
	if !errors.As(err, &failure) || failure.Class != contract.ErrorClassForbidden {
		t.Fatalf("a read-only reviewer cannot upload: %v", err)
	}
	meta, err := client.UploadAcceptanceAttachment(business, run.TenantID, run.ID, shot)
	if err != nil || meta.CreatedBy != "m-business" || meta.ID == "" {
		t.Fatalf("acceptance upload: %v", err)
	}
	again, err := client.UploadAcceptanceAttachment(business, run.TenantID, run.ID, shot)
	if err != nil || again != meta {
		t.Fatalf("screenshot replay: %v", err)
	}
	owner := sdk.WithAccessToken(t.Context(), "test-only-owner")
	for _, feature := range []string{run.ID, "acceptance-" + run.ID} {
		items, err := client.ListFeatureAttachments(owner, run.TenantID, run.Product.ID, feature)
		if err != nil || len(items) != 0 {
			t.Fatalf("a feature listed an acceptance screenshot: %v", err)
		}
		_, err = client.DownloadFeatureAttachment(owner, run.TenantID, run.Product.ID, feature, meta.ID)
		if !errors.As(err, &failure) || failure.Class != contract.ErrorClassNotFound {
			t.Fatalf("a feature downloaded an acceptance screenshot: %v", err)
		}
	}
	shot.Filename = "different.png"
	_, err = client.UploadAcceptanceAttachment(business, run.TenantID, run.ID, shot)
	if !errors.As(err, &failure) || failure.Code != "idempotency_key_reused" {
		t.Fatalf("changed replay: %v", err)
	}
	_, err = client.DownloadAcceptanceAttachment(reader, run.TenantID, run.ID, record.Photo)
	if !errors.As(err, &failure) || failure.Class != contract.ErrorClassNotFound {
		t.Fatalf("business photo appeared in acceptance storage: %v", err)
	}
	download, err := client.DownloadAcceptanceAttachment(reader, run.TenantID, run.ID, meta.ID)
	if err != nil || download.Attachment != meta {
		t.Fatalf("read-only reviewer cannot inspect the attachment: %v", err)
	}
	raw, err := base64.StdEncoding.DecodeString(download.Data)
	if err != nil || !bytes.Equal(raw, png) {
		t.Fatal("screenshot bytes changed in Delivery")
	}
	saved, err := loadRunState(t.Context(), store.db, store.renderer, run.TenantID, run.ID)
	if err != nil || saved.Revision != run.Revision || saved.AcceptanceReview == nil || saved.AcceptanceReview.AcceptedBy != "" {
		t.Fatalf("screenshot changed the business decision: %v", err)
	}
	for name, value := range map[string]any{"projection.json": deliveryrun.ProjectionFor(saved), "attachment.json": meta} {
		data, err := utcjson.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func prepareWorkOrderDelivery(t *testing.T, store *Store, service *application.Service, client *remote.Binding, tenant string, spec contract.FeatureSpecification) deliveryFixture {
	t.Helper()
	const id, feature = "service-desk-product", "work_order"
	now := time.Now().UTC()
	story := product.ProductStory{Title: "售后服务", Summary: spec.Intent.DesiredOutcome, Narrative: spec.Intent.Problem}
	seedProduct(t, store, product.Product{
		ID: id, TenantID: tenant, Name: story.Title, Code: "SERVICE_DESK", Goal: story.Summary, Industry: "维修服务",
		Engineering: testfixture.DemoProduct(now).Engineering, Status: product.ProductShaping,
		Revision: 1, CurrentDefinitionRevision: 1, CurrentReleaseRevision: 1,
		Revisions: []product.ProductRevision{{
			Number: 1, CreatedBy: "product-owner", CreatedAt: now, Story: story, Definition: product.ProductDefinition{SchemaVersion: 2},
		}},
		CreatedAt: now, UpdatedAt: now,
	})
	owner := sdk.WithAccessToken(t.Context(), "test-only-owner")
	planner := sdk.WithAccessToken(t.Context(), "test-only-planner")
	d := testDiscussion{t: t, client: client, tenant: tenant, product: id, owner: owner}
	p := d.dispatch(owner, "open", contract.FeatureDiscoveryOpenPayload{FeatureID: feature}, "")
	if len(p.Features) != 1 || p.Features[0].ID != feature {
		t.Fatal("work order discussion not opened")
	}
	msg := d.message(feature, "handover", "维修工单换人后，原维修员和采购员都不能看讨论和照片。新维修员能接着看，但退款金额只能给调度员看。质量负责人要能核对验收结果。")
	proposal := proposalFromMessage(&p.Features[0], spec, msg, "工单改派", "售后工单", "核对维修员交接前后的访问权限")
	p = d.dispatch(planner, "propose", proposal, "")
	if len(p.Features) != 1 || p.Features[0].Draft == nil || p.Features[0].Draft.Readiness.Status != "ready" {
		t.Fatalf("work order draft is incomplete: %+v", p.Features)
	}
	d.dispatch(owner, "confirm", contract.FeatureConfirmPayload{FeatureID: feature, DraftVersion: p.Features[0].Draft.Version}, "")
	saved, err := store.GetProduct(t.Context(), tenant, id)
	if err != nil || len(saved.Features) != 1 || len(saved.Features[0].Revisions) != 1 {
		t.Fatalf("missing confirmed work order: %v", err)
	}
	rev := saved.Features[0].Revisions[0]
	if rev.CreatedBy != "product-owner" || len(rev.Sources) != 1 || !slices.Contains(rev.Sources[0].SourceIDs, msg.SourceID) ||
		rev.Sources[0].ConversationID != msg.ConversationID || rev.Sources[0].RunID != msg.TurnID {
		t.Fatal("work order confirmation lost the original discussion")
	}
	return startConfirmedDelivery(t, service, saved, feature, revisionFromSpecification(story, rev.Specification))
}

func workOrderServer(service *application.Service, tenant string) *httptest.Server {
	handler := httpapi.New(service, "desk-review")
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/delivery/descriptor" {
			handler.ServeHTTP(w, r)
			return
		}
		var actor domain.Actor
		grants := []string{application.PermissionDeliveryRunRead, application.PermissionDeliveryRunWrite}
		switch r.Header.Get("Authorization") {
		case "Bearer test-only-owner":
			actor = domain.Actor{ID: "product-owner", Kind: domain.ActorHuman}
			grants = []string{application.PermissionProductRead, application.PermissionProductWrite}
		case "Bearer test-only-planner":
			actor = domain.Actor{ID: "pm-agent", Kind: domain.ActorAgent}
			grants = []string{application.PermissionProductRead, application.PermissionProductWrite}
		case "Bearer test-only-qa":
			actor = domain.Actor{ID: "qa-agent", Kind: domain.ActorAgent}
		case "Bearer test-only-business":
			actor = domain.Actor{ID: "m-business", Kind: domain.ActorHuman}
		case "Bearer test-only-reader":
			actor = domain.Actor{ID: "review-reader", Kind: domain.ActorHuman}
			grants = grants[:1]
		default:
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r.WithContext(application.WithTrustedPrincipal(r.Context(), tenant, actor, grants...)))
	}))
}
