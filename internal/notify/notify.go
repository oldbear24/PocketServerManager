// Package notify sends the panel's notifications of alerts (#34): e-mail
// through the panel's own SMTP relay, ntfy, Gotify and signed webhooks. It
// knows nothing of PocketBase: the panel opens a channel's sealed
// configuration right before a send and hands it over with the message, and
// every failure comes back as a *Failure whose reason is redacted, safe to
// store and to show. The HTTP channels go through one client that refuses
// loopback, link-local and, unless a channel allows them, private addresses
// at dial time, follows no redirect and uses no proxy (docs/architecture.md,
// "Alerts and notifications (#34)").
package notify

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"net"
	"slices"
	"time"
)

// Kind is a channel's kind, as notification_channels.kind holds it
// (schema.Channel*).
type Kind string

// The kinds of channels.
const (
	// KindEmail sends through the panel's SMTP relay (settings.smtp_*).
	KindEmail   Kind = "email"
	KindNtfy    Kind = "ntfy"
	KindGotify  Kind = "gotify"
	KindWebhook Kind = "webhook"
)

// EmailConfig is an e-mail channel's sealed configuration.
type EmailConfig struct {
	// To are 1 to 10 addresses, as net/mail parses them.
	To []string `json:"to"`
}

// NtfyConfig is an ntfy channel's sealed configuration. It takes a token or
// a user and password, never both.
type NtfyConfig struct {
	// URL is the server's base, such as https://ntfy.sh.
	URL string `json:"url"`
	// Topic is 1 to 64 of A-Z, a-z, 0-9, - and _.
	Topic    string `json:"topic"`
	Token    string `json:"token,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// GotifyConfig is a Gotify channel's sealed configuration.
type GotifyConfig struct {
	// URL is the server's base; messages go to {URL}/message.
	URL string `json:"url"`
	// Token is the application's token, sent as X-Gotify-Key only.
	Token string `json:"token"`
}

// WebhookConfig is a webhook channel's sealed configuration.
type WebhookConfig struct {
	// URL may have a path and a query: the whole of it is sealed.
	URL string `json:"url"`
	// Secret signs each request (X-PocketCloud-Signature); the panel makes
	// it, and shows it once.
	Secret string `json:"secret"`
}

// SMTP is the panel's relay, as settings.smtp_* hold it, with its password
// opened: an e-mail channel sends through it.
type SMTP struct {
	Host string
	Port int
	// TLS is "tls" (implicit), "starttls" (required) or "off" (plain, which
	// refuses AUTH unless the host is loopback).
	TLS      string
	User     string
	Password string
	From     string
}

// Channel is one channel as a send needs it.
type Channel struct {
	// ID and Name name the channel in what a failure says.
	ID   string
	Name string
	Kind Kind
	// Config is the channel's opened configuration: the JSON of the
	// kind's config struct.
	Config []byte
	// AllowPrivate lets the HTTP channels reach private addresses, such as
	// RFC 1918 ones; never loopback nor link-local.
	AllowPrivate bool
	// QuietTZ is the channel's time zone, in which a message says when its
	// alert began too; empty is UTC only.
	QuietTZ string
	// SMTP is the panel's relay, for an e-mail channel.
	SMTP SMTP
}

// The events a message tells: those of alert_deliveries (schema.Delivery*),
// and a test, which no delivery records.
const (
	EventOpened    = "opened"
	EventEscalated = "escalated"
	EventResolved  = "resolved"
	EventTest      = "test"
)

// Message is what one delivery tells, made from its alert as it is when the
// delivery is claimed.
type Message struct {
	// Event is one of the Event* constants.
	Event string
	// Delivery is the alert_deliveries row's id, the same on every
	// attempt: the webhook's X-PocketCloud-Delivery and the e-mail's
	// Message-ID; empty for a test.
	Delivery string
	// Thread is the delivery id of the alert's opened row, which a
	// resolved e-mail answers (In-Reply-To and References); empty for none.
	Thread string
	// SentAt is when the send is made.
	SentAt time.Time
	// Alert is what the message is about; a test has none.
	Alert *Alert
	// Link is <settings.public_url>/alerts; empty when the panel has no
	// public URL.
	Link string
}

// Alert is an alert as a message tells it, in the webhook's payload too.
type Alert struct {
	ID string
	// Rule is the alert's rule, Kind its alertrules kind.
	Rule   string
	Kind   string
	Target string
	// Host is the server's id, HostName its name; both empty for an alert
	// of no server.
	Host     string
	HostName string
	Severity string
	Status   string
	Message  string
	// Data are the alert's facts, never secrets.
	Data           map[string]any
	FirstSeen      time.Time
	LastSeen       time.Time
	ResolvedAt     time.Time
	AcknowledgedAt time.Time
	// AcknowledgedBy is who acknowledged it, as acknowledged_label says.
	AcknowledgedBy string
}

// Failure is why a send failed. Reason is one of the package's fixed
// sentences, with every part of the channel's configuration that could be a
// secret taken out: it may be stored, logged and shown.
type Failure struct {
	Reason string
	// Permanent failures are not tried again: a redirect, a 4xx other than
	// 408, 425 and 429, an address the channel may not reach, a
	// configuration that is not valid, an SMTP 5xx.
	Permanent bool
	// RetryAfter is what the server asked for with Retry-After, at most an
	// hour; zero when it asked for nothing.
	RetryAfter time.Duration
}

func (f *Failure) Error() string { return f.Reason }

// Network is the policy of the HTTP channels' connections.
type Network struct {
	// AllowLoopback lets them reach 127.0.0.0/8 and ::1: for tests only,
	// whose receivers listen there (panel.NotifyLoopback). Nothing an admin
	// sets reaches it.
	AllowLoopback bool

	// resolver and roots stand in for the system's resolver and
	// certificate roots in the package's own tests: a name that resolves
	// to another address at the send than at the save, a TLS server of
	// the test's own.
	resolver *net.Resolver
	roots    *x509.CertPool
}

// Send delivers one message through one channel, within ctx: the
// dispatcher gives each send 15 seconds. Any failure is a *Failure, which
// says whether to try again: a network's trouble, a 5xx, 408, 425, 429 and
// an SMTP 4xx may pass, with the Retry-After the server asked for; a
// redirect, another 4xx, an address the channel may not reach, a
// configuration that is not valid and an SMTP 5xx will not. A send that
// the cancellation of ctx ended fails too: the caller, which cancelled it,
// tells it apart by its context. A zero SentAt is now.
func Send(ctx context.Context, channel Channel, message Message, network Network) error {
	if message.SentAt.IsZero() {
		message.SentAt = time.Now()
	}
	var failure *Failure
	switch channel.Kind {
	case KindEmail:
		failure = sendEmail(ctx, channel, message, network)
	case KindNtfy:
		failure = sendNtfy(ctx, channel, message, network)
	case KindGotify:
		failure = sendGotify(ctx, channel, message, network)
	case KindWebhook:
		failure = sendWebhook(ctx, channel, message, network)
	default:
		failure = &Failure{Reason: "The channel's kind is not known.", Permanent: true}
	}
	if failure != nil {
		return failure
	}
	return nil
}

// ValidateConfig checks a channel's configuration as an admin saves it, the
// JSON of its kind's config struct with every secret in it, and gives it
// back normalised, to be sealed, with the channel's summary: the recipients
// of an e-mail channel, scheme://host[:port] of the others. An address that
// the channel may not reach is refused, a name is resolved once to say so
// early; the check at dial time stays the one that counts. Problems are a
// validation.Errors keyed by the configuration's fields.
//
// The rules: e-mail takes 1 to 10 addresses that net/mail reads; ntfy a
// server's base URL and a topic of 1 to 64 of A-Z, a-z, 0-9, - and _, with a
// token or a user and a password, never both; Gotify a base URL and a token;
// a webhook a URL that may have a path and a query, and a secret of 16
// characters or more. Every URL: at most 2048 characters; https, or http
// only with allowPrivate; a host, without user information or fragment;
// port 80, 443 or 1024 to 65535. Tokens and secrets are at most 256
// characters, without whitespace; a password may hold spaces but no line
// break. A host name that does not resolve now is no problem. A
// configuration that is no object of its kind's fields is keyed "config",
// a kind that does not exist "kind".
func ValidateConfig(ctx context.Context, kind Kind, config []byte, allowPrivate bool, network Network) (normalized []byte, summary string, err error) {
	checked := validateKind(ctx, kind, config, allowPrivate, network, true)
	if err := checked.errs.Filter(); err != nil {
		return nil, "", err
	}
	normalized, err = encodeJSON(checked.config)
	if err != nil {
		return nil, "", err
	}
	return normalized, checked.summary, nil
}

// encodeJSON writes a value without HTML's escapes, which would make a
// message of < and > six times as long.
func encodeJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

// checkedConfig is a configuration that validateKind checked, as its kind's
// struct, or the Failure of a send that it stops: a problem's message says
// nothing of the configuration's values but the host.
func checkedConfig[T any](checked *validated) (T, *Failure) {
	var config T
	if len(checked.errs) > 0 {
		fields := make([]string, 0, len(checked.errs))
		for field := range checked.errs {
			fields = append(fields, field)
		}
		slices.Sort(fields)
		reason := "The channel's settings are not valid: " + fields[0] + ": " + checked.errs[fields[0]].Error()
		return config, &Failure{Reason: reason, Permanent: true}
	}
	config, ok := checked.config.(T)
	if !ok {
		return config, &Failure{Reason: "The channel's settings are not valid.", Permanent: true}
	}
	return config, nil
}
