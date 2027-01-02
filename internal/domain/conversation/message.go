package conversation

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/domainry/domainry-delivery/internal/domain"
)

const MaxMessageBytes = 64 << 10

type Message struct {
	ID             string   `json:"id"`
	ConversationID string   `json:"conversation_id"`
	TurnID         string   `json:"turn_id"`
	Role           string   `json:"role"`
	Text           string   `json:"text"`
	AttachmentIDs  []string `json:"attachment_ids"`
	SourceID       string   `json:"source_id"`
	CreatedBy      string   `json:"created_by"`
	DeviceID       string   `json:"device_id"`
	CreatedAt      int64    `json:"created_at"`
}

// Replay returns the first receipt even if the delivery time or attachment
// availability has since changed. SourceID is derived from the stored IDs.
func (m Message) Replay(request Message) (Message, error) {
	if m.ID != request.ID || m.ConversationID != request.ConversationID ||
		m.TurnID != request.TurnID || m.Role != request.Role || m.Text != request.Text ||
		m.CreatedBy != request.CreatedBy || m.DeviceID != request.DeviceID ||
		!slices.Equal(m.AttachmentIDs, request.AttachmentIDs) {
		return Message{}, domain.ConflictCode("idempotency_key_reused")
	}
	return m, nil
}

// MessagePage keeps the storage cursor separate from the public Message ID.
// NextAfterID is the last auto-increment row id returned by the repository.
type MessagePage struct {
	Messages    []Message
	NextAfterID int64
	HasMore     bool
}

// ConversationID is stable for one Tenant/Product/Feature scope. It does
// not disclose tenant identifiers in cross-service source references.
func ConversationID(tenantID, productID, featureID string) string {
	digest := sha256.Sum256([]byte(tenantID + "\x00" + productID + "\x00" + featureID))
	return "conversation-" + hex.EncodeToString(digest[:16])
}

func SourceID(conversationID, messageID string) string {
	return fmt.Sprintf("conversation://%s/message/%s", conversationID, messageID)
}

func ValidID(value string) bool {
	if value == "" || len(value) > 191 || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if !((character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') || character == '-' || character == '_') {
			return false
		}
	}
	return true
}
