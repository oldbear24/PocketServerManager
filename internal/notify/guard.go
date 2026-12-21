package notify

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"syscall"
	"time"

	"github.com/oldbear24/PocketServerManager/internal/dns"
)

// The HTTP channels (ntfy, Gotify, webhooks) reach addresses that an admin
// types, from inside the panel: without a guard, a channel would let anyone
// who can set one up make the panel call its own loopback services, the
// cloud's metadata at 169.254.169.254 or the LAN behind it. So every request
// goes through one client whose dialer decides on the address actually
// dialled, after the name was resolved: no rebinding of the name nor odd
// spelling of an address gets past it.

// The limits of the HTTP channels' requests.
const (
	dialTimeout           = 5 * time.Second
	tlsHandshakeTimeout   = 5 * time.Second
	responseHeaderTimeout = 10 * time.Second
	clientTimeout         = 15 * time.Second
	// maxResponseBody is the most read of an answer, and of its headers;
	// the answer is dropped, never stored.
	maxResponseBody = 64 << 10
)

var (
	// zeroNet is "this network": 0.0.0.0 reaches the host itself on
	// Linux, and dns.IsPublic only says that 0.0.0.0/8 is not public,
	// which a channel's allow_private would let through.
	zeroNet = netip.MustParsePrefix("0.0.0.0/8")
	// reservedNet is 240.0.0.0/4, the broadcast address included, which
	// dns.IsPublic only says is not public.
	reservedNet = netip.MustParsePrefix("240.0.0.0/4")
)

// allowed is the only address decision for ntfy, Gotify and webhooks.
// Loopback is for tests only (Network.AllowLoopback); unspecified,
// multicast, link-local (169.254.169.254 and fe80::/10 among them),
// interface-local, 0.0.0.0/8 and 240.0.0.0/4 never; a public address
// always; any other, such as RFC 1918, ULA, CGNAT or 192.0.2.0/24, only for
// a channel that allows private addresses.
func allowed(ip netip.Addr, allowPrivate, allowLoopback bool) bool {
	ip = ip.Unmap()
	switch {
	case !ip.IsValid():
		return false
	case ip.IsLoopback():
		return allowLoopback
	case ip.IsUnspecified(), ip.IsMulticast(), ip.IsLinkLocalUnicast(),
		ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast(),
		zeroNet.Contains(ip), reservedNet.Contains(ip):
		return false
	case dns.IsPublic(ip):
		return true
	default:
		return allowPrivate
	}
}

// allowedPort is the port policy: the web's ports, and none of the
// privileged ones below 1024 that other services listen on, such as SMTP's
// or SSH's.
func allowedPort(port uint64) bool {
	return port == 80 || port == 443 || (port >= 1024 && port <= 65535)
}

// refusal is the guard's answer to an address or a port it does not let
// through. Its text says nothing of the channel; failureOf makes the
// sentence that names the host.
type refusal struct {
	addr netip.Addr
	// port is the port refused; zero when the address is.
	port uint16
	// private tells that the channel's allow_private would let the
	// address through.
	private bool
}

func (r *refusal) Error() string {
	if r.port != 0 {
		return "port " + strconv.Itoa(int(r.port)) + " is refused"
	}
	return "address " + r.addr.String() + " is refused"
}

// refuse says why an address may not be reached, or nil when it may.
func refuse(ip netip.Addr, allowPrivate, allowLoopback bool) *refusal {
	if allowed(ip, allowPrivate, allowLoopback) {
		return nil
	}
	ip = ip.Unmap()
	return &refusal{addr: ip, private: !allowPrivate && allowed(ip, true, allowLoopback)}
}

// guard is the dialer's Control: it sees each address as it is dialled, the
// name resolved, and refuses it unless the policy allows the address and
// the port.
func guard(allowPrivate, allowLoopback bool) func(network, address string, _ syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		addrPort, err := netip.ParseAddrPort(address)
		if err != nil {
			return &refusal{}
		}
		if r := refuse(addrPort.Addr(), allowPrivate, allowLoopback); r != nil {
			return r
		}
		if !allowedPort(uint64(addrPort.Port())) {
			return &refusal{addr: addrPort.Addr().Unmap(), port: addrPort.Port()}
		}
		return nil
	}
}

// newClient is the client of one send of an HTTP channel: the guarded
// dialer, no proxy (the panel's HTTPS_PROXY would dial for it, past the
// guard), the system's roots and TLS 1.2 or later (no trust of a
// self-signed certificate), tight timeouts, and no redirect, which would
// lead the request where the guard did not look at the URL. It keeps no
// connection: notifications are few.
func newClient(allowPrivate bool, network Network) *http.Client {
	dialer := &net.Dialer{
		Timeout:  dialTimeout,
		Control:  guard(allowPrivate, network.AllowLoopback),
		Resolver: network.resolver,
	}
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            dialer.DialContext,
		TLSHandshakeTimeout:    tlsHandshakeTimeout,
		ResponseHeaderTimeout:  responseHeaderTimeout,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: network.roots},
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: maxResponseBody,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   clientTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// refusedSentence says why the guard refused an address of host.
func refusedSentence(refused *refusal, host string) string {
	switch {
	case refused.port != 0:
		return "PocketCloud sends notifications only to port 80, 443 or 1024 to 65535."
	case !refused.addr.IsValid():
		return "PocketCloud could not tell which address " + host + " is."
	}
	address := refused.addr.String()
	if address == host || "["+address+"]" == host {
		if refused.private {
			return address + " is a private address; allow private addresses for this channel to reach it."
		}
		return address + " is an address PocketCloud never sends notifications to."
	}
	if refused.private {
		return host + " resolves to a private address (" + address + "); allow private addresses for this channel to reach it."
	}
	return host + " resolves to " + address + ", an address PocketCloud never sends notifications to."
}
