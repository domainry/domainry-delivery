package application

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/attachment"
	"github.com/domainry/domainry-delivery/internal/domain/deliveryrun"
	"github.com/domainry/domainry-delivery/internal/domain/product"
)

type acceptanceRunStore struct {
	run deliveryrun.DeliveryRun
}

func (store *acceptanceRunStore) Get(_ context.Context, tenantID, deliveryRunID string) (deliveryrun.DeliveryRun, error) {
	if store.run.TenantID != tenantID || store.run.ID != deliveryRunID {
		return deliveryrun.DeliveryRun{}, domain.NotFound("delivery_run", deliveryRunID)
	}
	return store.run, nil
}

func (*acceptanceRunStore) ListDeliveryRuns(context.Context, string, string) ([]deliveryrun.DeliveryRun, error) {
	panic("not used")
}

func (*acceptanceRunStore) ListDeliveryRunSummaries(context.Context, string, string) ([]deliveryrun.Summary, error) {
	panic("not used")
}

func (*acceptanceRunStore) Transact(context.Context, string, string, Mutation, uint64, RunMutation, func(*product.Product, *deliveryrun.DeliveryRun) error) (deliveryrun.DeliveryRun, error) {
	panic("not used")
}

type acceptanceAttachmentStore struct {
	metadata map[string]attachment.Metadata
	objects  map[string][]byte
}

func (store *acceptanceAttachmentStore) Put(_ context.Context, request attachment.PutRequest) (attachment.PutResult, error) {
	store.objects[request.ObjectKey] = bytes.Clone(request.Content)
	return attachment.PutResult{ContentRef: request.ObjectKey}, nil
}

func (store *acceptanceAttachmentStore) Get(_ context.Context, _ string, contentRef string) ([]byte, error) {
	content, ok := store.objects[contentRef]
	if !ok {
		return nil, attachment.ErrContentNotFound
	}
	return bytes.Clone(content), nil
}

func (store *acceptanceAttachmentStore) PutAttachment(_ context.Context, _, productID string, scope attachment.Scope, metadata attachment.Metadata) (attachment.Metadata, error) {
	store.metadata[productID+"/"+scope.Kind()+"/"+scope.ID()+"/"+metadata.ID] = metadata
	return metadata, nil
}

func (store *acceptanceAttachmentStore) GetAttachment(_ context.Context, _, productID string, scope attachment.Scope, attachmentID string) (attachment.Metadata, error) {
	metadata, ok := store.metadata[productID+"/"+scope.Kind()+"/"+scope.ID()+"/"+attachmentID]
	if !ok {
		return attachment.Metadata{}, domain.NotFound("attachment", attachmentID)
	}
	return metadata, nil
}

func (store *acceptanceAttachmentStore) ListAttachments(_ context.Context, _, productID string, scope attachment.Scope) ([]attachment.Metadata, error) {
	result := make([]attachment.Metadata, 0)
	prefix := productID + "/" + scope.Kind() + "/" + scope.ID() + "/"
	for key, metadata := range store.metadata {
		if len(key) >= len(prefix) && key[:len(prefix)] == prefix && metadata.Active {
			result = append(result, metadata)
		}
	}
	return result, nil
}

func (store *acceptanceAttachmentStore) RemoveAttachment(ctx context.Context, tenantID, productID string, scope attachment.Scope, attachmentID, clientID, deviceID string, expectedRevision uint64) (attachment.Metadata, error) {
	metadata, err := store.GetAttachment(ctx, tenantID, productID, scope, attachmentID)
	if err != nil {
		return attachment.Metadata{}, err
	}
	if metadata.Revision != expectedRevision {
		return attachment.Metadata{}, domain.Conflict(metadata.Revision)
	}
	metadata.Active = false
	metadata.Revision++
	metadata.RemoveDeviceID = deviceID
	store.metadata[productID+"/"+scope.Kind()+"/"+scope.ID()+"/"+attachmentID] = metadata
	return metadata, nil
}

func TestAcceptanceScreenshotIsStoredAndReadThroughTheDeliveryRunScope(t *testing.T) {
	content, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/leUAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	runs := &acceptanceRunStore{run: deliveryrun.DeliveryRun{
		ID: "run-1", TenantID: "tenant-1", Product: deliveryrun.ProductSnapshot{ID: "product-1"}, Stage: deliveryrun.StageAcceptance,
		ExecutableRevision: &deliveryrun.ExecutableProductRevision{BuildID: "build-a", CodeRevision: "same-source"},
		AcceptanceReview: &deliveryrun.AcceptanceReview{
			ID: "acceptance-1", Status: deliveryrun.AcceptanceReviewOpen, CandidateBuildID: "build-a", CandidateGitRevision: "same-source",
		},
	}}
	attachments := &acceptanceAttachmentStore{metadata: map[string]attachment.Metadata{}, objects: map[string][]byte{}}
	service := NewService(Ports{Runs: runs, Attachments: attachments, AttachmentRecords: attachments})
	ctx := WithTrustedPrincipal(context.Background(), "tenant-1", domain.Actor{ID: "owner", Kind: domain.ActorHuman}, PermissionDeliveryRunRead, PermissionDeliveryRunWrite)

	uploaded, err := service.UploadAcceptanceAttachment(ctx, "tenant-1", "run-1", UploadFeatureAttachment{
		ClientID: "upload-1", DeviceID: "device-1", Filename: "acceptance.png", Data: content,
	})
	if err != nil || uploaded.ContentType != "image/png" || !uploaded.Active {
		t.Fatalf("upload: value=%#v error=%v", uploaded, err)
	}
	downloaded, err := service.DownloadAcceptanceAttachment(ctx, "tenant-1", "run-1", uploaded.ID)
	if err != nil || downloaded.Data != base64.StdEncoding.EncodeToString(content) {
		t.Fatalf("download: value=%#v error=%v", downloaded, err)
	}
	payload, err := json.Marshal(map[string]any{
		"evidence_refs": []string{"attachment://" + uploaded.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(id string) (attachment.Metadata, error) {
		return attachments.GetAttachment(ctx, "tenant-1", "product-1", attachment.ForAcceptance("run-1"), id)
	}
	if err := validateAcceptanceBugAttachment(&runs.run, lookup, payload); err != nil {
		t.Fatalf("validate bug screenshot: %v", err)
	}
	reviewer := WithTrustedPrincipal(t.Context(), "tenant-1", domain.Actor{ID: "reviewer", Kind: domain.ActorHuman}, PermissionProductRead)
	if _, err := service.DownloadFeatureAttachment(reviewer, "tenant-1", "product-1", "acceptance-run-1", uploaded.ID); !isNotFound(err) {
		t.Errorf("a feature name cannot select the acceptance screenshot: %v", err)
	}
	runs.run.ExecutableRevision.BuildID = "build-b"
	runs.run.AcceptanceReview.CandidateBuildID = "build-b"
	if err := validateAcceptanceBugAttachment(&runs.run, lookup, payload); err == nil {
		t.Error("a new build of the same source accepted an earlier screenshot")
	}
	if _, err := service.UploadAcceptanceAttachment(ctx, "tenant-1", "run-1", UploadFeatureAttachment{
		ClientID: "upload-1", DeviceID: "device-1", Filename: "acceptance.png", Data: content,
	}); err == nil {
		t.Error("a stale upload retry was attached to a new build")
	}
	if old, err := service.DownloadAcceptanceAttachment(ctx, "tenant-1", "run-1", uploaded.ID); err != nil || old.Data != downloaded.Data {
		t.Fatalf("original screenshot lost after rebuilding: %v", err)
	}
	fresh, err := service.UploadAcceptanceAttachment(ctx, "tenant-1", "run-1", UploadFeatureAttachment{
		ClientID: "upload-2", DeviceID: "device-1", Filename: "acceptance.png", Data: content,
	})
	if err != nil || fresh.ID == uploaded.ID || fresh.BuildID != "build-b" {
		t.Fatalf("fresh screenshot was not bound to the new build: %+v %v", fresh, err)
	}
	if err := validateAcceptanceBugAttachment(&runs.run, lookup, bytes.ReplaceAll(payload, []byte(uploaded.ID), []byte(fresh.ID))); err != nil {
		t.Fatalf("fresh screenshot was rejected: %v", err)
	}
	removed, err := service.RemoveAcceptanceAttachment(ctx, "tenant-1", "run-1", uploaded.ID, "remove-1", "device-1", uploaded.Revision)
	if err != nil || removed.Active {
		t.Fatalf("remove: value=%#v error=%v", removed, err)
	}
}
