package notify

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
)

// TestAURLErrorNeverReachesAReason: a *url.Error's text holds the whole
// URL, a webhook's secret path and an ntfy token in its query among it; the
// reason is a fixed sentence without either.
func TestAURLErrorNeverReachesAReason(t *testing.T) {
	const raw = "https://hooks.example.org/hooks/PATHMARKER?token=TOKENMARKER"
	target, _ := url.Parse(raw)
	secrets := httpSecrets(target, "SECRETMARKER")
	for _, tc := range []struct {
		err       error
		want      string
		permanent bool
	}{
		{&net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, "The connection was refused.", false},
		{&net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}, "The connection was reset.", false},
		{&net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)}, "hooks.example.org cannot be reached.", false},
		{os.ErrDeadlineExceeded, "The connection timed out.", false},
		{context.DeadlineExceeded, "The connection timed out.", false},
		{context.Canceled, "The send was cancelled.", false},
		{&net.DNSError{Err: "no such host", Name: "hooks.example.org", IsNotFound: true}, "hooks.example.org could not be found.", false},
		{&net.DNSError{Err: "server misbehaving", Name: "hooks.example.org"}, "The name hooks.example.org could not be resolved.", false},
		{&net.OpError{Op: "dial", Net: "tcp", Err: &refusal{addr: netip.MustParseAddr("10.0.0.5"), private: true}},
			"hooks.example.org resolves to a private address (10.0.0.5); allow private addresses for this channel to reach it.", true},
		{&net.OpError{Op: "dial", Net: "tcp", Err: &refusal{addr: netip.MustParseAddr("169.254.169.254")}},
			"hooks.example.org resolves to 169.254.169.254, an address PocketCloud never sends notifications to.", true},
		{fmt.Errorf("tls: failed to verify certificate: %w", x509.UnknownAuthorityError{}), "The TLS handshake failed: the certificate is signed by an unknown authority.", false},
		{fmt.Errorf("tls: %w", x509.HostnameError{Certificate: &x509.Certificate{}, Host: "hooks.example.org"}), "The TLS handshake failed: the certificate is not valid for hooks.example.org.", false},
		{fmt.Errorf("tls: %w", x509.CertificateInvalidError{Reason: x509.Expired}), "The TLS handshake failed: the certificate has expired or is not valid yet.", false},
		{errors.New("tls: handshake failure"), "The TLS handshake failed: the server and PocketCloud could not agree.", false},
		// an error that is none of those known says nothing of itself
		{fmt.Errorf("strange %s with SECRETMARKER", raw), "The request failed.", false},
	} {
		failure := failureOf(context.Background(), &url.Error{Op: "Post", URL: raw, Err: tc.err}, target.Hostname(), secrets)
		if failure.Reason != tc.want || failure.Permanent != tc.permanent {
			t.Errorf("%v: %+v, want %q", tc.err, failure, tc.want)
		}
		for _, secret := range []string{"PATHMARKER", "TOKENMARKER", "SECRETMARKER", "/hooks"} {
			if strings.Contains(failure.Reason, secret) {
				t.Errorf("%q holds %s", failure.Reason, secret)
			}
		}
	}
}

// TestRedact: every secret goes, the longest first; a whole reason is not
// cut by a secret too short to be looked for in it, but what a server said
// is.
func TestRedact(t *testing.T) {
	if got := redact("token abcdef and abc", "abc", "abcdef", ""); got != "token … and …" {
		t.Errorf("%q", got)
	}
	if got := redactReason("The connection was refused.", []string{"on", "the-secret"}); got != "The connection was refused." {
		t.Errorf("a short secret cut the sentence: %q", got)
	}
	if got := redactReason("refused: the-secret", []string{"on", "the-secret"}); got != "refused: …" {
		t.Errorf("%q", got)
	}
	if got := serverText("535 5.7.8 Bad password pw\r\nfor admin", []string{"pw"}); got != "535 5.7.8 Bad password …  for admin" {
		t.Errorf("%q", got)
	}
}
