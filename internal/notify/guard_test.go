package notify

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// TestAllowedAddresses is the address policy of the HTTP channels:
// loopback only for tests, link-local, unspecified, multicast, 0.0.0.0/8
// and 240.0.0.0/4 never, private addresses only with the channel's opt-in,
// public ones always. The guard's tests run without the loopback seam.
func TestAllowedAddresses(t *testing.T) {
	for _, tc := range []struct {
		address  string
		private  bool // allowPrivate
		loopback bool // allowLoopback
		want     bool
	}{
		{"127.0.0.1", false, false, false},
		{"127.0.0.1", true, false, false},
		{"127.0.0.1", false, true, true},
		{"127.1.2.3", true, false, false},
		{"::ffff:127.0.0.1", true, false, false},
		{"::ffff:127.0.0.1", false, true, true},
		{"::1", true, false, false},
		{"169.254.169.254", true, false, false},
		{"169.254.169.254", true, true, false},
		{"0.0.0.0", true, false, false},
		{"0.1.2.3", true, false, false},
		{"::", true, false, false},
		{"255.255.255.255", true, false, false},
		{"240.0.0.1", true, false, false},
		{"224.0.0.1", true, false, false},
		{"ff02::1", true, false, false},
		{"fe80::1", true, false, false},
		{"fe80::1", true, true, false},
		{"10.0.0.5", false, false, false},
		{"10.0.0.5", true, false, true},
		{"::ffff:10.0.0.5", false, false, false},
		{"::ffff:10.0.0.5", true, false, true},
		{"192.168.1.10", true, false, true},
		{"172.16.0.1", false, false, false},
		{"100.64.0.1", false, false, false},
		{"100.64.0.1", true, false, true},
		{"fd00::1", false, false, false},
		{"fd00::1", true, false, true},
		{"192.0.2.2", false, false, false},
		{"192.0.2.2", true, false, true},
		{"1.1.1.1", false, false, true},
		{"2606:4700:4700::1111", false, false, true},
	} {
		if got := allowed(netip.MustParseAddr(tc.address), tc.private, tc.loopback); got != tc.want {
			t.Errorf("allowed(%s, private %v, loopback %v) = %v", tc.address, tc.private, tc.loopback, got)
		}
	}
	if allowed(netip.Addr{}, true, true) {
		t.Error("an invalid address is allowed")
	}
}

// TestThePortPolicy: the web's ports and 1024 to 65535; the guard checks the
// port it dials as well as the address.
func TestThePortPolicy(t *testing.T) {
	for port, want := range map[uint64]bool{0: false, 22: false, 25: false, 80: true, 443: true, 587: false, 1023: false, 1024: true, 8080: true, 65535: true, 65536: false} {
		if allowedPort(port) != want {
			t.Errorf("port %d allowed: %v", port, !want)
		}
	}

	control := guard(true, false)
	for address, want := range map[string]string{
		"1.1.1.1:443":             "",
		"1.1.1.1:8443":            "",
		"10.0.0.5:443":            "",
		"1.1.1.1:25":              "port 25 is refused",
		"[2606:4700::1111]:22":    "port 22 is refused",
		"127.0.0.1:8080":          "address 127.0.0.1 is refused",
		"[::ffff:127.0.0.1]:8080": "address 127.0.0.1 is refused",
		"169.254.169.254:80":      "address 169.254.169.254 is refused",
		"not an address":          "address invalid IP is refused",
	} {
		err := control("tcp", address, nil)
		switch {
		case want == "" && err != nil:
			t.Errorf("%s refused: %v", address, err)
		case want != "" && (err == nil || err.Error() != want):
			t.Errorf("%s: %v, want %q", address, err, want)
		}
	}
	var refused *refusal
	if err := guard(false, false)("tcp", "10.0.0.5:443", nil); !errors.As(err, &refused) || !refused.private {
		t.Errorf("a private address without the opt-in: %v", err)
	}
}

// TestTheClientHasNoProxyAndFollowsNoRedirect: the panel's proxy would dial
// past the guard, and a redirect would lead where the guard did not look.
func TestTheClientHasNoProxyAndFollowsNoRedirect(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://192.0.2.9:3128")
	t.Setenv("HTTP_PROXY", "http://192.0.2.9:3128")
	client := newClient(false, Network{})
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport.Proxy != nil {
		t.Fatalf("the transport has a proxy: %#v", client.Transport)
	}
	if transport.TLSClientConfig.MinVersion < 0x0303 || transport.TLSClientConfig.InsecureSkipVerify {
		t.Errorf("TLS: %+v", transport.TLSClientConfig)
	}
	if !errors.Is(client.CheckRedirect(nil, nil), http.ErrUseLastResponse) {
		t.Error("the client follows redirects")
	}
	if client.Timeout != clientTimeout || transport.ResponseHeaderTimeout != responseHeaderTimeout || transport.TLSHandshakeTimeout != tlsHandshakeTimeout {
		t.Errorf("timeouts: %v %v %v", client.Timeout, transport.ResponseHeaderTimeout, transport.TLSHandshakeTimeout)
	}
}

// TestANameThatRebindsToLoopbackIsRefusedAtTheDial: the name resolved to a
// public address as the channel was saved, and to 127.0.0.1 at the send.
// The dialer sees the address it dials, and the receiver there gets
// nothing; with the tests' loopback seam the same send goes through, so it
// is the guard that stopped it.
func TestANameThatRebindsToLoopbackIsRefusedAtTheDial(t *testing.T) {
	rec := newReceiver(t)
	dns := newFakeDNS(t, "93.184.215.14")
	network := Network{resolver: dns.resolver()}
	config := configJSON(t, WebhookConfig{URL: "http://rebind.example:" + port(t, rec.URL) + "/hook", Secret: strings.Repeat("s", 48)})

	normalized, _, err := ValidateConfig(context.Background(), KindWebhook, config, true, network)
	if err != nil {
		t.Fatalf("a public address at the save: %v", err)
	}
	if dns.asked.Load() == 0 {
		t.Fatal("the save did not resolve the name")
	}

	dns.address.Store("127.0.0.1")
	channel := Channel{ID: "ch1", Name: "Hook", Kind: KindWebhook, Config: normalized, AllowPrivate: true}
	failure := mustFail(t, Send(context.Background(), channel, opened(sampleAlert()), network))
	if !failure.Permanent || failure.Reason != "rebind.example resolves to 127.0.0.1, an address PocketCloud never sends notifications to." {
		t.Errorf("failure: %+v", failure)
	}
	if got := rec.got(); len(got) != 0 {
		t.Fatalf("the receiver got %d requests", len(got))
	}

	network.AllowLoopback = true
	if err := Send(context.Background(), channel, opened(sampleAlert()), network); err != nil {
		t.Fatalf("with the loopback seam: %v", err)
	}
	rec.only(t)
}

// TestAPrivateAddressNeedsTheOptInAtTheDial: a name that resolves to a LAN
// address is refused at the dial without allow_private, with the sentence
// that says how to reach it, and is dialled with it.
func TestAPrivateAddressNeedsTheOptInAtTheDial(t *testing.T) {
	dns := newFakeDNS(t, "10.0.0.5")
	network := Network{resolver: dns.resolver()}
	config := configJSON(t, WebhookConfig{URL: "https://lan.example:8443/hook?key=abc123", Secret: strings.Repeat("s", 48)})
	channel := Channel{ID: "ch1", Name: "LAN", Kind: KindWebhook, Config: config}

	failure := mustFail(t, Send(context.Background(), channel, opened(sampleAlert()), network))
	if !failure.Permanent || failure.Reason != "lan.example resolves to a private address (10.0.0.5); allow private addresses for this channel to reach it." {
		t.Errorf("without allow_private: %+v", failure)
	}

	// allowed, it is dialled: 10.0.0.5:8443 does not answer here, which is
	// a failure of the network, tried again, and no refusal
	channel.AllowPrivate = true
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	failure = mustFail(t, Send(ctx, channel, opened(sampleAlert()), network))
	if failure.Permanent || strings.Contains(failure.Reason, "private address") {
		t.Errorf("with allow_private: %+v", failure)
	}
}
