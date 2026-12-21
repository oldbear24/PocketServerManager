package notify

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
)

// A failure's reason is stored in alert_deliveries.error and a channel's
// last_error, logged as an event and shown, so it is never an error's own
// text: a *url.Error holds the whole URL, with a webhook's secret path and
// query, and other errors whatever their server said. failureOf picks one of
// a few fixed sentences instead, which name at most the host and an address,
// and redact takes out what is left of the channel's secrets.

// minRedacted is the shortest secret that redact looks for in a whole
// reason; shorter ones would cut words out of its fixed sentences. The parts
// of a reason that a server wrote are redacted of every secret, however
// short.
const minRedacted = 4

// redact replaces every occurrence of a secret in text with "…", the
// longest secrets first, so that one that holds another goes whole.
func redact(text string, secrets ...string) string {
	sorted := slices.Clone(secrets)
	slices.SortFunc(sorted, func(a, b string) int { return len(b) - len(a) })
	for _, secret := range sorted {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "…")
		}
	}
	return text
}

// redactReason redacts a whole reason of the secrets long enough to be
// looked for in it.
func redactReason(reason string, secrets []string) string {
	long := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		if len(secret) >= minRedacted {
			long = append(long, secret)
		}
	}
	return redact(reason, long...)
}

// serverText is what a server said, made fit for a reason: one line, at
// most 200 characters, without any secret.
func serverText(text string, secrets []string) string {
	return truncate(oneLine(redact(text, secrets...)), 200)
}

// failureOf turns an error of a send to host into a Failure of fixed
// sentences. A *url.Error is unwrapped first, as its text holds the URL; an
// error that is none of those known gives a sentence that says nothing of
// it. Refused addresses fail for good; everything else of the network is
// tried again.
func failureOf(ctx context.Context, err error, host string, secrets []string) *Failure {
	var urlError *url.Error
	if errors.As(err, &urlError) {
		err = urlError.Err
	}
	failure := &Failure{Reason: describe(ctx, err, host)}
	var refused *refusal
	if errors.As(err, &refused) {
		failure.Permanent = true
	}
	failure.Reason = redactReason(failure.Reason, secrets)
	return failure
}

// describe says in a fixed sentence why a connection to host failed.
func describe(ctx context.Context, err error, host string) string {
	var refused *refusal
	var dnsError *net.DNSError
	var netError net.Error
	switch {
	case errors.As(err, &refused):
		return refusedSentence(refused, host)
	case errors.Is(err, context.Canceled), ctx != nil && errors.Is(ctx.Err(), context.Canceled):
		return "The send was cancelled."
	case errors.As(err, &dnsError):
		if dnsError.IsNotFound {
			return host + " could not be found."
		}
		return "The name " + host + " could not be resolved."
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded),
		errors.As(err, &netError) && netError.Timeout():
		return "The connection timed out."
	case errors.Is(err, syscall.ECONNREFUSED):
		return "The connection was refused."
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return "The connection was reset."
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return host + " cannot be reached."
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "The server closed the connection."
	}
	if reason := tlsReason(err, host); reason != "" {
		return "The TLS handshake failed: " + reason + "."
	}
	return "The request failed."
}

// tlsReason says why a TLS handshake failed, from the x509 reasons; empty
// for an error that is none of TLS.
func tlsReason(err error, host string) string {
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var recordHeader tls.RecordHeaderError
	var alert tls.AlertError
	var verification *tls.CertificateVerificationError
	var operation *net.OpError
	switch {
	case errors.As(err, &unknownAuthority):
		return "the certificate is signed by an unknown authority"
	case errors.As(err, &hostname):
		return "the certificate is not valid for " + host
	case errors.As(err, &invalid):
		if invalid.Reason == x509.Expired {
			return "the certificate has expired or is not valid yet"
		}
		return "the certificate is not valid"
	case errors.As(err, &verification):
		return "the certificate is not valid"
	case errors.As(err, &recordHeader):
		return "the server does not speak TLS"
	case errors.As(err, &alert), errors.As(err, &operation) && operation.Op == "remote error":
		// crypto/tls reports the server's alert as a "remote error"
		return "the server refused it"
	case strings.Contains(err.Error(), "tls: "):
		return "the server and PocketCloud could not agree"
	}
	return ""
}

// httpSecrets are what a reason of an HTTP channel must not hold: its whole
// URL, the URL's path and query, and the channel's own secrets.
func httpSecrets(target *url.URL, more ...string) []string {
	secrets := append([]string{target.String(), target.RawQuery}, more...)
	for _, path := range []string{target.Path, target.EscapedPath()} {
		if path != "/" {
			secrets = append(secrets, path)
		}
	}
	return secrets
}
