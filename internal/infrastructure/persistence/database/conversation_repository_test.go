package database

import (
	"errors"
	"reflect"
	"testing"

	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/conversation"
)

// Both callers can observe an absent row before either one inserts. Exercise
// the unique-constraint path deterministically without relying on scheduling.
func TestConversationCompetingAppendUsesCommittedReceipt(t *testing.T) {
	store := openTestStore(t)
	defer store.Close()
	const tenant, product, feature = "tenant-a", "purchase", "feature-one"
	cid := conversation.ConversationID(tenant, product, feature)
	event := conversation.Message{
		ID: "event-1", ConversationID: cid, SourceID: conversation.SourceID(cid, "event-1"),
		TurnID: "turn-1", Role: "user", Text: "采购员不能自己审批。", AttachmentIDs: []string{"example"},
		CreatedBy: "owner", DeviceID: "device-1", CreatedAt: 1000,
	}
	put := func(m conversation.Message) (conversation.Message, error) {
		return store.PutMessage(t.Context(), tenant, product, feature, m)
	}
	winner, err := put(event)
	if err != nil {
		t.Fatal(err)
	}
	event.CreatedAt++
	if receipt, err := put(event); err != nil || !reflect.DeepEqual(receipt, winner) {
		t.Fatalf("duplicate insert did not return the original receipt: %v", err)
	}
	event.CreatedBy = "other"
	var conflict *domain.Error
	if receipt, err := put(event); !errors.As(err, &conflict) || conflict.Code != "idempotency_key_reused" || receipt.ID != "" {
		t.Fatalf("duplicate insert with different author returned a receipt: %v", err)
	}
	page, err := store.ListMessages(t.Context(), tenant, product, feature, 0, 10)
	if err != nil || !reflect.DeepEqual(page.Messages, []conversation.Message{winner}) {
		t.Fatalf("changed stored messages: %+v, %v", page, err)
	}
}
