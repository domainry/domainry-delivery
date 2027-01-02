package database

import (
	"errors"
	"strings"
	"testing"

	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/attachment"
)

func TestAttachmentOwnerAndBuildSurviveSQLite(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	ctx := t.Context()
	feature, run := attachment.ForFeature("same-id"), attachment.ForAcceptance("same-id")
	file := attachment.Metadata{
		ID: "photo", Filename: "photo.png", ContentType: "image/png", Bytes: 16, SHA256: strings.Repeat("a", 64),
		ContentRef: "delivery/photo", Active: true, Revision: 1, CreatedBy: "owner", DeviceID: "desktop", CreatedAt: 1,
	}
	shot := file
	shot.ID, shot.BuildID, shot.ContentRef = "screenshot", "build-a", "delivery/screenshot"
	requireCode := func(err error, expected string) {
		t.Helper()
		var rejection *domain.Error
		if !errors.As(err, &rejection) || rejection.Code != expected {
			t.Fatalf("want %s, got %v", expected, err)
		}
	}
	_, err := store.PutAttachment(ctx, "tenant", "product", run, file)
	requireCode(err, "request_invalid")
	_, err = store.PutAttachment(ctx, "tenant", "product", feature, shot)
	requireCode(err, "request_invalid")
	for scope, want := range map[attachment.Scope]attachment.Metadata{feature: file, run: shot} {
		for range 2 {
			if got, err := store.PutAttachment(ctx, "tenant", "product", scope, want); err != nil || got != want {
				t.Fatalf("store or replay %s: %v %+v", scope.Kind(), err, got)
			}
		}
	}
	rebound := shot
	rebound.BuildID = "build-b"
	_, err = store.PutAttachment(ctx, "tenant", "product", run, rebound)
	requireCode(err, "idempotency_key_reused")
	_, err = store.RemoveAttachment(ctx, "tenant", "product", feature, shot.ID, "remove", "desktop", 1)
	requireCode(err, "not_found")
	_, err = store.GetAttachment(ctx, "tenant", "product", run, file.ID)
	requireCode(err, "not_found")
	_, err = store.GetAttachment(ctx, "other", "product", run, shot.ID)
	requireCode(err, "not_found")
	_, err = store.GetAttachment(ctx, "tenant", "other", run, shot.ID)
	requireCode(err, "not_found")
	_, err = store.GetAttachment(ctx, "tenant", "product", attachment.ForAcceptance("other"), shot.ID)
	requireCode(err, "not_found")
	for scope, want := range map[attachment.Scope]attachment.Metadata{feature: file, run: shot} {
		got, err := store.ListAttachments(ctx, "tenant", "product", scope)
		if err != nil || len(got) != 1 || got[0] != want {
			t.Fatalf("list %s: %v %+v", scope.Kind(), err, got)
		}
	}
}
