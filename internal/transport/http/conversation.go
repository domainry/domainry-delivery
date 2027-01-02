package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/domain"
	"github.com/domainry/domainry-delivery/internal/domain/conversation"
)

// Only the sender needs the request ID to acknowledge a pending local event.
// It is not part of the shared conversation history.
type messageReceipt struct {
	conversation.Message
	ClientID string `json:"client_id"`
}

func (handler *Handler) appendFeatureMessage(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, 128<<10)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	var input application.AppendFeatureMessage
	if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		handler.writeError(writer, request, domain.Invalid("request_invalid"))
		return
	}
	message, err := handler.service.AppendFeatureMessage(request.Context(), request.PathValue("tenantID"), request.PathValue("productID"), request.PathValue("featureID"), input)
	if err != nil {
		handler.writeError(writer, request, err)
		return
	}
	writeJSON(writer, http.StatusOK, messageReceipt{Message: message, ClientID: input.ClientID})
}

func (handler *Handler) listFeatureMessages(writer http.ResponseWriter, request *http.Request) {
	limit := 0
	if raw := request.URL.Query().Get("limit"); raw != "" {
		var err error
		limit, err = strconv.Atoi(raw)
		if err != nil {
			handler.writeError(writer, request, domain.Invalid("request_invalid"))
			return
		}
	}
	messages, err := handler.service.ListFeatureMessages(request.Context(), request.PathValue("tenantID"), request.PathValue("productID"), request.PathValue("featureID"), request.URL.Query().Get("cursor"), limit)
	if err != nil {
		handler.writeError(writer, request, err)
		return
	}
	writeJSON(writer, http.StatusOK, messages)
}
