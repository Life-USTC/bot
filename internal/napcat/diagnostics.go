package napcat

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"

	"github.com/gorilla/websocket"

	"github.com/Life-USTC/Bot/internal/message"
)

// Adapter errors can carry upstream payloads, private URLs or message values.
// Classify their types only. Never inspect or print the original error text.
func diagnosticFailure(err error) string {
	var rejected napcatActionRejectedError
	var status napcatHTTPStatusError
	var closed *websocket.CloseError
	var syntax *json.SyntaxError
	var shape *json.UnmarshalTypeError
	var network net.Error
	switch {
	case errors.Is(err, message.ErrIncompleteActor):
		return "incomplete-actor"
	case errors.Is(err, message.ErrIncompleteConversation):
		return "incomplete-conversation"
	case errors.Is(err, message.ErrPlatformMismatch):
		return "platform-mismatch"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.As(err, &rejected):
		return "action-rejected"
	case errors.As(err, &status):
		return "http-response"
	case errors.As(err, &closed):
		return "websocket-closed"
	case errors.As(err, &syntax):
		return "invalid-json"
	case errors.As(err, &shape):
		return "unexpected-shape"
	case errors.As(err, &network):
		if network.Timeout() {
			return "timeout"
		}
		return "network"
	default:
		return "other"
	}
}

func diagnosticMessageType(value string) string {
	if !isPrivateOrGroupMessage(value) {
		return "other"
	}
	return strings.ToLower(strings.TrimSpace(value))
}
