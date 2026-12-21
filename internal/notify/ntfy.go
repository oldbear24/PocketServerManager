package notify

import (
	"context"
	"encoding/base64"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// sendNtfy posts a message to {url}/{topic}, its body as text and the rest
// in ntfy's headers. A header that is not ASCII is RFC 2047 encoded, which
// ntfy decodes.
func sendNtfy(ctx context.Context, channel Channel, message Message, network Network) *Failure {
	config, failure := checkedConfig[NtfyConfig](validateNtfy(ctx, channel.Config, channel.AllowPrivate, network, false))
	if failure != nil {
		return failure
	}
	target, err := url.Parse(config.URL + "/" + config.Topic)
	if err != nil {
		return &Failure{Reason: "The channel's address is not valid.", Permanent: true}
	}
	secrets := httpSecrets(target, config.Topic, config.Token, config.Password)

	look := lookOf(message)
	header := http.Header{}
	header.Set("Content-Type", "text/plain; charset=utf-8")
	header.Set("Title", mime.QEncoding.Encode("utf-8", title(message)))
	header.Set("Priority", strconv.Itoa(look.ntfyPriority))
	header.Set("Tags", look.tag)
	if link := strings.TrimSpace(oneLine(message.Link)); link != "" && isASCII(link) {
		header.Set("Click", link)
	}
	switch {
	case config.Token != "":
		header.Set("Authorization", "Bearer "+config.Token)
	case config.Username != "":
		header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(config.Username+":"+config.Password)))
	}
	return post(ctx, newClient(channel.AllowPrivate, network), target, header, []byte(body(channel, message)), secrets)
}

// isASCII tells whether text is printable ASCII, as a header holds it as is.
func isASCII(text string) bool {
	return !strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' })
}
