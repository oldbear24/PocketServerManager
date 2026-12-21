package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// gotifyMessage is the body of Gotify's POST /message.
type gotifyMessage struct {
	Title    string         `json:"title"`
	Message  string         `json:"message"`
	Priority int            `json:"priority"`
	Extras   map[string]any `json:"extras,omitempty"`
}

// sendGotify posts a message to {url}/message. The application's token goes
// in the X-Gotify-Key header only, never as ?token=, which proxies and
// servers log with the URL.
func sendGotify(ctx context.Context, channel Channel, message Message, network Network) *Failure {
	config, failure := checkedConfig[GotifyConfig](validateGotify(ctx, channel.Config, channel.AllowPrivate, network, false))
	if failure != nil {
		return failure
	}
	target, err := url.Parse(config.URL + "/message")
	if err != nil {
		return &Failure{Reason: "The channel's address is not valid.", Permanent: true}
	}
	secrets := httpSecrets(target, config.Token)

	payload := gotifyMessage{Title: title(message), Message: body(channel, message), Priority: lookOf(message).gotifyPriority}
	if link := strings.TrimSpace(oneLine(message.Link)); link != "" {
		payload.Extras = map[string]any{"client::notification": map[string]any{"click": map[string]string{"url": link}}}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return &Failure{Reason: "The message could not be written.", Permanent: true}
	}
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("X-Gotify-Key", config.Token)
	return post(ctx, newClient(channel.AllowPrivate, network), target, header, encoded, secrets)
}
