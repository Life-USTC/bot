package napcat

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
)

const deliveryPlatform = "napcat"

// DeliveryAdapter translates the channel-neutral delivery model at the
// NapCat boundary. It deliberately bypasses the legacy interaction recorder;
// durable delivery state is owned by delivery.Service and its repository.
type DeliveryAdapter struct {
	bridge *Bridge
}

func NewDeliveryAdapter(bridge *Bridge) *DeliveryAdapter {
	return &DeliveryAdapter{bridge: bridge}
}

func (*DeliveryAdapter) Platform() string { return deliveryPlatform }

func (a *DeliveryAdapter) Available() bool {
	return a != nil && a.bridge != nil && a.bridge.ChannelStatus().Available()
}

func (a *DeliveryAdapter) Deliver(ctx context.Context, outbound message.Outbound) delivery.Outcome {
	if strings.ToLower(strings.TrimSpace(outbound.Target.Platform)) != deliveryPlatform {
		return napcatRejected("invalid_platform", fmt.Errorf("napcat adapter cannot deliver platform %q", outbound.Target.Platform))
	}
	if a == nil || a.bridge == nil {
		return napcatRejected("adapter_unavailable", errors.New("napcat bridge is unavailable"))
	}
	event, err := napcatEventFromConversation(outbound.Target)
	if err != nil {
		return napcatRejected("invalid_target", err)
	}

	payload := make([]map[string]any, 0, len(outbound.Content.Parts)+1)
	if replyTo := outbound.ReplyTo; replyTo != nil && strings.TrimSpace(replyTo.MessageID) != "" {
		payload = append(payload, map[string]any{
			"type": "reply",
			"data": map[string]any{"id": strings.TrimSpace(replyTo.MessageID)},
		})
	}
	for _, part := range outbound.Content.Parts {
		if text := strings.TrimSpace(part.Text); text != "" {
			if len(payload) > 0 && payload[len(payload)-1]["type"] == "text" {
				text = "\n\n" + text
			}
			payload = append(payload, map[string]any{"type": "text", "data": map[string]any{"text": text}})
		}
		if part.Attachment == nil {
			continue
		}
		imageURL, imageErr := a.imageFile(ctx, part.Attachment)
		if imageErr != nil {
			if strings.TrimSpace(part.Attachment.URL) != "" {
				return delivery.Outcome{State: delivery.OutcomeRetryable, Code: "attachment_unavailable", Err: imageErr}
			}
			return napcatRejected("invalid_attachment", imageErr)
		}
		payload = append(payload, napcatImageMessage(imageURL)...)
	}
	if len(payload) == 0 {
		return napcatRejected("invalid_message", errors.New("napcat delivery content is empty"))
	}
	conn, writeMu := a.bridge.reverseConnForReply(outbound.ReplyTo)
	var acceptance store.MessageAcceptance
	if conn != nil {
		acceptance, err = a.bridge.sendReversePayload(ctx, conn, writeMu, event, payload)
	} else {
		acceptance, err = a.bridge.sendPayload(ctx, event, payload)
	}
	if err != nil {
		return classifyNapCatDeliveryError(err)
	}
	return delivery.Outcome{State: delivery.OutcomeAccepted, Receipt: napcatReceipt(acceptance)}
}

func napcatEventFromConversation(target message.Conversation) (messageEvent, error) {
	switch strings.ToLower(strings.TrimSpace(target.Type)) {
	case "private":
		id, err := parseNapCatID(target.ID, "user")
		return messageEvent{MessageType: "private", UserID: id}, err
	case "group":
		id, err := parseNapCatID(target.ID, "group")
		return messageEvent{MessageType: "group", GroupID: id}, err
	default:
		return messageEvent{}, fmt.Errorf("napcat does not support conversation type %q", target.Type)
	}
}

func (a *DeliveryAdapter) imageFile(ctx context.Context, attachment *message.Attachment) (string, error) {
	if imageURL := strings.TrimSpace(attachment.URL); imageURL != "" {
		// Fetch on the bot host and include the bytes in the OneBot message.
		data, err := a.downloadPNG(ctx, imageURL)
		if err != nil {
			return "", err
		}
		return "base64://" + base64.StdEncoding.EncodeToString(data), nil
	}
	if !strings.EqualFold(strings.TrimSpace(attachment.MIMEType), "image/png") {
		return "", fmt.Errorf("napcat byte attachment must be image/png, got %q", attachment.MIMEType)
	}
	if len(attachment.Data) == 0 {
		return "", errors.New("napcat PNG attachment is empty")
	}
	return "base64://" + base64.StdEncoding.EncodeToString(attachment.Data), nil
}

func classifyNapCatDeliveryError(err error) delivery.Outcome {
	if isUncertainSendError(err) {
		return delivery.Outcome{State: delivery.OutcomeUnknown, Code: "send_uncertain", Err: err}
	}
	var statusErr napcatHTTPStatusError
	if errors.As(err, &statusErr) {
		if statusErr.status == http.StatusRequestTimeout || statusErr.status == http.StatusTooEarly ||
			statusErr.status == http.StatusTooManyRequests || statusErr.status >= http.StatusInternalServerError {
			return delivery.Outcome{State: delivery.OutcomeRetryable, Code: "platform_unavailable", Err: err}
		}
		return napcatRejected("platform_rejected", err)
	}
	var actionErr napcatActionRejectedError
	if errors.As(err, &actionErr) {
		// NapCat's sendMsg event checker rejects a nonzero kernel result.
		// A listener timeout instead leaves acceptance unknown. Match that
		// envelope, not an arbitrary occurrence of the media error wording.
		const sendEvent = "NTEvent serviceAndMethod:NodeIKernelMsgService/sendMsg ListenerName:NodeIKernelMsgListener/onMsgInfoListUpdate EventRet:"
		if strings.HasPrefix(actionErr.message, "Timeout: "+sendEvent) {
			return delivery.Outcome{State: delivery.OutcomeUnknown, Code: "send_uncertain", Err: fmt.Errorf("napcat send timed out: retcode=%d", actionErr.retCode)}
		}
		if raw, ok := strings.CutPrefix(actionErr.message, "EventChecker Failed: "+sendEvent); ok {
			var result struct {
				Code    *int   `json:"result"`
				Message string `json:"errMsg"`
			}
			if json.Unmarshal([]byte(raw), &result) == nil && result.Code != nil && *result.Code != 0 && result.Message == "rich media transfer failed" {
				return delivery.Outcome{
					State: delivery.OutcomeRetryable, Code: "media_transfer_failed",
					Err: fmt.Errorf("napcat media transfer failed: retcode=%d result=%d", actionErr.retCode, *result.Code),
				}
			}
		}
		return napcatRejected("platform_rejected", err)
	}
	if strings.Contains(err.Error(), "not configured") {
		return delivery.Outcome{State: delivery.OutcomeRetryable, Code: "transport_unavailable", Err: err}
	}
	return napcatRejected("delivery_failed", err)
}

func napcatRejected(code string, err error) delivery.Outcome {
	return delivery.Outcome{State: delivery.OutcomeRejected, Code: code, Err: err}
}

func napcatReceipt(acceptance store.MessageAcceptance) message.Receipt {
	return message.Receipt{
		PlatformMessageID: acceptance.PlatformMessageID,
		DeliveryMethod:    acceptance.DeliveryMethod,
		SourceMessageID:   acceptance.SourceMessageID,
		AcceptedAt:        acceptance.AcceptedAt,
	}
}

var _ delivery.Adapter = (*DeliveryAdapter)(nil)

func (a *DeliveryAdapter) downloadPNG(ctx context.Context, url string) ([]byte, error) {
	const maxBytes = 10 << 20
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	client := a.bridge.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download attachment: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download attachment: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, errors.New("PNG attachment exceeds 10 MiB")
	}
	if http.DetectContentType(data) != "image/png" {
		return nil, errors.New("remote attachment is not PNG")
	}
	return data, nil
}
