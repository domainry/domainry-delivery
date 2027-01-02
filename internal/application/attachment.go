package application

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/attachment"
	"github.com/domainry/domainry-delivery/internal/domain/conversation"
	"github.com/domainry/domainry-foundation/entityid"
)

type UploadFeatureAttachment struct {
	ClientID         string `json:"client_id"`
	DeviceID         string `json:"device_id"`
	ExpectedRevision uint64 `json:"expected_revision"`
	Filename         string `json:"filename"`
	Data             []byte `json:"data"`
}

func (service *Service) UploadFeatureAttachment(ctx context.Context, tenantID, productID, featureID string, input UploadFeatureAttachment) (attachment.Metadata, error) {
	actor, err := authenticatedActor(ctx, tenantID, PermissionProductWrite, nil)
	if err != nil {
		return attachment.Metadata{}, err
	}
	if !conversation.ValidID(productID) || !conversation.ValidID(featureID) || !conversation.ValidID(input.ClientID) || !conversation.ValidID(input.DeviceID) || input.ExpectedRevision != 0 || invalidFilename(input.Filename) {
		return attachment.Metadata{}, domain.Invalid("request_invalid")
	}
	if len(input.Data) == 0 || int64(len(input.Data)) > attachment.MaxUploadBytes {
		return attachment.Metadata{}, domain.Invalid("request_invalid")
	}
	if _, err := service.ports.Products.GetProduct(ctx, tenantID, productID); err != nil {
		return attachment.Metadata{}, err
	}
	return service.uploadAttachment(ctx, tenantID, productID, attachment.ForFeature(featureID), actor.ID, "", input)
}

func (service *Service) UploadAcceptanceAttachment(ctx context.Context, tenantID, deliveryRunID string, input UploadFeatureAttachment) (attachment.Metadata, error) {
	actor, err := authenticatedActor(ctx, tenantID, PermissionDeliveryRunWrite, nil)
	if err != nil {
		return attachment.Metadata{}, err
	}
	if !conversation.ValidID(deliveryRunID) || !conversation.ValidID(input.ClientID) || !conversation.ValidID(input.DeviceID) || input.ExpectedRevision != 0 || invalidFilename(input.Filename) || len(input.Data) == 0 || int64(len(input.Data)) > attachment.MaxUploadBytes {
		return attachment.Metadata{}, domain.Invalid("request_invalid")
	}
	if contentType, _, supported := attachment.ClassifyContent(input.Data); !supported || contentType != "image/png" {
		return attachment.Metadata{}, domain.Invalid("attachment_type_unsupported")
	}
	run, err := service.ports.Runs.Get(ctx, tenantID, deliveryRunID)
	if err != nil {
		return attachment.Metadata{}, err
	}
	buildID, open := run.ScreenshotBuildID()
	if !open {
		return attachment.Metadata{}, domain.Invalid("acceptance_stage_invalid")
	}
	return service.uploadAttachment(ctx, tenantID, run.Product.ID, attachment.ForAcceptance(deliveryRunID), actor.ID, buildID, input)
}

func (service *Service) uploadAttachment(ctx context.Context, tenantID, productID string, scope attachment.Scope, actorID, buildID string, input UploadFeatureAttachment) (attachment.Metadata, error) {
	contentType, extension, supported := attachment.ClassifyContent(input.Data)
	if !supported {
		return attachment.Metadata{}, domain.Invalid("attachment_type_unsupported")
	}
	id, err := entityid.Derive("delatt", "delivery.attachment", tenantID, productID, scope.Kind(), scope.ID(), input.ClientID)
	if err != nil {
		return attachment.Metadata{}, domain.Invalid("request_invalid")
	}
	contentDigest := sha256.Sum256(input.Data)
	sha := hex.EncodeToString(contentDigest[:])
	metadata := attachment.Metadata{
		ID: id, Filename: input.Filename, ContentType: contentType, Bytes: int64(len(input.Data)), SHA256: sha,
		CreatedBy: actorID, DeviceID: input.DeviceID, BuildID: buildID, Active: true, Revision: 1,
	}
	if previous, err := service.ports.AttachmentRecords.GetAttachment(ctx, tenantID, productID, scope, id); err == nil {
		if previous.SameUpload(metadata) {
			return previous, nil
		}
		return attachment.Metadata{}, domain.ConflictCode("idempotency_key_reused")
	} else if !isNotFound(err) {
		return attachment.Metadata{}, err
	}
	current, err := service.ports.AttachmentRecords.ListAttachments(ctx, tenantID, productID, scope)
	if err != nil {
		return attachment.Metadata{}, err
	}
	if len(current) >= scope.Limit() {
		return attachment.Metadata{}, domain.Invalid("attachment_limit_exceeded")
	}
	createdAt := service.now().UTC()
	objectKey := attachment.BuildObjectKey(createdAt, id, sha, extension)
	stored, err := service.ports.Attachments.Put(ctx, attachment.PutRequest{
		TenantID: tenantID, ObjectKey: objectKey, ContentType: contentType,
		Content: input.Data, ContentSHA256: sha, IdempotencyKey: id,
	})
	if err != nil {
		return attachment.Metadata{}, err
	}
	metadata.ContentRef, metadata.CreatedAt = stored.ContentRef, createdAt.UnixMilli()
	return service.ports.AttachmentRecords.PutAttachment(ctx, tenantID, productID, scope, metadata)
}

func (service *Service) ListFeatureAttachments(ctx context.Context, tenantID, productID, featureID string) ([]attachment.Metadata, error) {
	if _, err := authenticatedActor(ctx, tenantID, PermissionProductRead, nil); err != nil {
		return nil, err
	}
	if !conversation.ValidID(productID) || !conversation.ValidID(featureID) {
		return nil, domain.Invalid("request_invalid")
	}
	if _, err := service.ports.Products.GetProduct(ctx, tenantID, productID); err != nil {
		return nil, err
	}
	return service.ports.AttachmentRecords.ListAttachments(ctx, tenantID, productID, attachment.ForFeature(featureID))
}

func (service *Service) DownloadFeatureAttachment(ctx context.Context, tenantID, productID, featureID, attachmentID string) (attachment.Download, error) {
	if _, err := authenticatedActor(ctx, tenantID, PermissionProductRead, nil); err != nil {
		return attachment.Download{}, err
	}
	if !conversation.ValidID(productID) || !conversation.ValidID(featureID) || !conversation.ValidID(attachmentID) {
		return attachment.Download{}, domain.Invalid("request_invalid")
	}
	metadata, err := service.ports.AttachmentRecords.GetAttachment(ctx, tenantID, productID, attachment.ForFeature(featureID), attachmentID)
	if err != nil {
		return attachment.Download{}, err
	}
	content, err := service.ports.Attachments.Get(ctx, tenantID, metadata.ContentRef)
	if err != nil {
		return attachment.Download{}, err
	}
	digest := sha256.Sum256(content)
	if int64(len(content)) != metadata.Bytes || hex.EncodeToString(digest[:]) != metadata.SHA256 {
		return attachment.Download{}, domain.Invalid("attachment_content_corrupt")
	}
	return attachment.Download{Attachment: metadata, Data: base64.StdEncoding.EncodeToString(content)}, nil
}

func (service *Service) DownloadAcceptanceAttachment(ctx context.Context, tenantID, deliveryRunID, attachmentID string) (attachment.Download, error) {
	if _, err := authenticatedActor(ctx, tenantID, PermissionDeliveryRunRead, nil); err != nil {
		return attachment.Download{}, err
	}
	if !conversation.ValidID(deliveryRunID) || !conversation.ValidID(attachmentID) {
		return attachment.Download{}, domain.Invalid("request_invalid")
	}
	run, err := service.ports.Runs.Get(ctx, tenantID, deliveryRunID)
	if err != nil {
		return attachment.Download{}, err
	}
	metadata, err := service.ports.AttachmentRecords.GetAttachment(ctx, tenantID, run.Product.ID, attachment.ForAcceptance(deliveryRunID), attachmentID)
	if err != nil {
		return attachment.Download{}, err
	}
	content, err := service.ports.Attachments.Get(ctx, tenantID, metadata.ContentRef)
	if err != nil {
		return attachment.Download{}, err
	}
	digest := sha256.Sum256(content)
	if int64(len(content)) != metadata.Bytes || hex.EncodeToString(digest[:]) != metadata.SHA256 {
		return attachment.Download{}, domain.Invalid("attachment_content_corrupt")
	}
	return attachment.Download{Attachment: metadata, Data: base64.StdEncoding.EncodeToString(content)}, nil
}

func (service *Service) RemoveFeatureAttachment(ctx context.Context, tenantID, productID, featureID, attachmentID, clientID, deviceID string, expectedRevision uint64) (attachment.Metadata, error) {
	if _, err := authenticatedActor(ctx, tenantID, PermissionProductWrite, nil); err != nil {
		return attachment.Metadata{}, err
	}
	if !conversation.ValidID(productID) || !conversation.ValidID(featureID) || !conversation.ValidID(attachmentID) || !conversation.ValidID(clientID) || !conversation.ValidID(deviceID) || expectedRevision == 0 {
		return attachment.Metadata{}, domain.Invalid("request_invalid")
	}
	return service.ports.AttachmentRecords.RemoveAttachment(ctx, tenantID, productID, attachment.ForFeature(featureID), attachmentID, clientID, deviceID, expectedRevision)
}

func (service *Service) RemoveAcceptanceAttachment(ctx context.Context, tenantID, deliveryRunID, attachmentID, clientID, deviceID string, expectedRevision uint64) (attachment.Metadata, error) {
	if _, err := authenticatedActor(ctx, tenantID, PermissionDeliveryRunWrite, nil); err != nil {
		return attachment.Metadata{}, err
	}
	if !conversation.ValidID(deliveryRunID) || !conversation.ValidID(attachmentID) || !conversation.ValidID(clientID) || !conversation.ValidID(deviceID) || expectedRevision == 0 {
		return attachment.Metadata{}, domain.Invalid("request_invalid")
	}
	run, err := service.ports.Runs.Get(ctx, tenantID, deliveryRunID)
	if err != nil {
		return attachment.Metadata{}, err
	}
	return service.ports.AttachmentRecords.RemoveAttachment(ctx, tenantID, run.Product.ID, attachment.ForAcceptance(deliveryRunID), attachmentID, clientID, deviceID, expectedRevision)
}

func invalidFilename(name string) bool {
	return name == "" || len(name) > 255 || strings.TrimSpace(name) != name || strings.ContainsAny(name, "/\\\x00\r\n") || name == "." || name == ".."
}

func isNotFound(err error) bool {
	var domainError *domain.Error
	return errors.As(err, &domainError) && domainError.Code == "not_found"
}
