package notify

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// A webhook gets each message as JSON, version 1, signed so that its
// receiver can tell it came from the panel and when: X-PocketCloud-Signature
// is sha256=<hex HMAC-SHA256(secret, timestamp + "." + body)>, the timestamp
// the X-PocketCloud-Timestamp header's Unix seconds, which a receiver
// compares with its clock to refuse a replay. X-PocketCloud-Delivery is the
// same on every attempt of one delivery, to de-duplicate on.

// WebhookVersion is the version of the webhook's payload.
const WebhookVersion = 1

// webhookPayload is the body a webhook gets.
type webhookPayload struct {
	Version  int           `json:"version"`
	Event    string        `json:"event"`
	Delivery string        `json:"delivery"`
	SentAt   string        `json:"sent_at"`
	Alert    *webhookAlert `json:"alert"`
}

// webhookAlert is the alert of a webhook's payload; null in a test.
type webhookAlert struct {
	ID             string         `json:"id"`
	Rule           string         `json:"rule"`
	Kind           string         `json:"kind"`
	Target         string         `json:"target"`
	Host           string         `json:"host"`
	HostName       string         `json:"host_name"`
	Severity       string         `json:"severity"`
	Status         string         `json:"status"`
	Message        string         `json:"message"`
	Data           map[string]any `json:"data"`
	FirstSeen      *string        `json:"first_seen"`
	LastSeen       *string        `json:"last_seen"`
	ResolvedAt     *string        `json:"resolved_at"`
	AcknowledgedAt *string        `json:"acknowledged_at"`
	URL            string         `json:"url"`
}

// sendWebhook posts a message's payload to the webhook's URL, path and query
// as they were set.
func sendWebhook(ctx context.Context, channel Channel, message Message, network Network) *Failure {
	config, failure := checkedConfig[WebhookConfig](validateWebhook(ctx, channel.Config, channel.AllowPrivate, network, false))
	if failure != nil {
		return failure
	}
	target, err := url.Parse(config.URL)
	if err != nil {
		return &Failure{Reason: "The channel's address is not valid.", Permanent: true}
	}
	secrets := httpSecrets(target, config.Secret)

	delivery := deliveryID(message)
	encoded, err := webhookBody(message, delivery)
	if err != nil {
		return &Failure{Reason: "The message could not be written.", Permanent: true}
	}
	timestamp := strconv.FormatInt(message.SentAt.Unix(), 10)
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("X-PocketCloud-Event", message.Event)
	header.Set("X-PocketCloud-Delivery", delivery)
	header.Set("X-PocketCloud-Timestamp", timestamp)
	header.Set("X-PocketCloud-Signature", Signature(config.Secret, timestamp, encoded))
	return post(ctx, newClient(channel.AllowPrivate, network), target, header, encoded, secrets)
}

// Signature is a webhook request's X-PocketCloud-Signature:
// "sha256=" and the hex HMAC-SHA256 of timestamp, ".", and the body, keyed
// by the channel's secret.
func Signature(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// webhookBody is a message's payload as JSON. One too long for a request,
// which a long message with many facts could make, goes without the facts
// and with its message cut.
func webhookBody(message Message, delivery string) ([]byte, error) {
	payload := webhookPayload{
		Version:  WebhookVersion,
		Event:    message.Event,
		Delivery: delivery,
		SentAt:   message.SentAt.UTC().Format(time.RFC3339),
	}
	if alert := message.Alert; alert != nil {
		data := alert.Data
		if data == nil {
			data = map[string]any{}
		}
		payload.Alert = &webhookAlert{
			ID: alert.ID, Rule: alert.Rule, Kind: alert.Kind, Target: alert.Target,
			Host: alert.Host, HostName: alert.HostName, Severity: alert.Severity, Status: alert.Status,
			Message: alert.Message, Data: data,
			FirstSeen: stamp(alert.FirstSeen), LastSeen: stamp(alert.LastSeen),
			ResolvedAt: stamp(alert.ResolvedAt), AcknowledgedAt: stamp(alert.AcknowledgedAt),
			URL: message.Link,
		}
	}
	encoded, err := encodeJSON(payload)
	if err != nil || len(encoded) <= maxRequestBody || payload.Alert == nil {
		return encoded, err
	}
	payload.Alert.Data = map[string]any{}
	payload.Alert.Message = truncate(payload.Alert.Message, maxText)
	return encodeJSON(payload)
}

// stamp is a time of the payload: RFC 3339 in UTC, null for none.
func stamp(at time.Time) *string {
	if at.IsZero() {
		return nil
	}
	text := at.UTC().Format(time.RFC3339)
	return &text
}

// deliveryID is a message's delivery id, or for a test, which has none, a
// new one, so that a receiver that de-duplicates on it takes every test.
func deliveryID(message Message) string {
	if message.Delivery != "" {
		return message.Delivery
	}
	random := make([]byte, 8)
	_, _ = rand.Read(random)
	return "test-" + hex.EncodeToString(random)
}
