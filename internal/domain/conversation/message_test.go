package conversation

import (
	"errors"
	"reflect"
	"testing"

	"github.com/domainry/domainry-delivery/internal/domain"
)

func TestReplayRequiresOriginalEvent(t *testing.T) {
	stored := Message{
		ID: "m", ConversationID: "c", SourceID: SourceID("c", "m"), CreatedAt: 11,
		TurnID: "a", Role: "user", Text: "采购经理不能审批本人申请。", CreatedBy: "owner",
		DeviceID: "desktop", AttachmentIDs: []string{"scope", "quote"},
	}
	retry := stored
	retry.CreatedAt++
	if actual, err := stored.Replay(retry); err != nil || !reflect.DeepEqual(actual, stored) {
		t.Fatalf("original receipt changed: %+v, %v", actual, err)
	}
	for name, change := range map[string]func(*Message){
		"id":           func(m *Message) { m.ID = "other" },
		"conversation": func(m *Message) { m.ConversationID = "other" },
		"turn":         func(m *Message) { m.TurnID = "other" },
		"actor":        func(m *Message) { m.CreatedBy = "other" },
		"device":       func(m *Message) { m.DeviceID = "other" },
		"role":         func(m *Message) { m.Role = "assistant" },
		"text":         func(m *Message) { m.Text += "补充" },
		"removed":      func(m *Message) { m.AttachmentIDs = nil },
		"reordered":    func(m *Message) { m.AttachmentIDs = []string{"quote", "scope"} },
	} {
		t.Run(name, func(t *testing.T) {
			other := retry
			change(&other)
			actual, err := stored.Replay(other)
			var conflict *domain.Error
			if !errors.As(err, &conflict) || conflict.Code != "idempotency_key_reused" || actual.ID != "" {
				t.Fatalf("unexpected replay: %+v, %v", actual, err)
			}
		})
	}
}
