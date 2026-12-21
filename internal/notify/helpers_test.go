package notify

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// configJSON is a configuration as the panel opens it.
func configJSON(t *testing.T, config any) []byte {
	t.Helper()
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// sentAt is when the tests' messages are sent.
var sentAt = time.Date(2026, 12, 21, 10, 28, 30, 0, time.UTC)

// sampleAlert is an open disk alert of a server.
func sampleAlert() *Alert {
	return &Alert{
		ID: "alrt000000000a1", Rule: "host_disk_full", Kind: "host_disk_full", Target: "host1:/srv",
		Host: "host1", HostName: "vps-wedos", Severity: "warning", Status: "open",
		Message: "/srv is 91 % full", Data: map[string]any{"mount": "/srv", "percent": 91.0, "threshold": 85.0},
		FirstSeen: time.Date(2026, 12, 21, 8, 14, 5, 0, time.UTC), LastSeen: time.Date(2026, 12, 21, 10, 28, 0, 0, time.UTC),
	}
}

// fakeDNS is a DNS server that answers every A question with the address
// it holds at the time, and AAAA with nothing: a name that resolves to
// another address whenever a test says so.
type fakeDNS struct {
	address atomic.Value // string
	asked   atomic.Int32
	addr    string
}

func newFakeDNS(t *testing.T, address string) *fakeDNS {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	server := &fakeDNS{addr: conn.LocalAddr().String()}
	server.address.Store(address)
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			var query dnsmessage.Message
			if err := query.Unpack(buf[:n]); err != nil || len(query.Questions) != 1 {
				continue
			}
			question := query.Questions[0]
			reply := dnsmessage.Message{Header: dnsmessage.Header{ID: query.ID, Response: true, Authoritative: true}, Questions: query.Questions}
			if question.Type == dnsmessage.TypeA && strings.HasSuffix(question.Name.String(), ".example.") {
				server.asked.Add(1)
				var a [4]byte
				copy(a[:], net.ParseIP(server.address.Load().(string)).To4())
				header := dnsmessage.ResourceHeader{Name: question.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 0}
				reply.Answers = append(reply.Answers, dnsmessage.Resource{Header: header, Body: &dnsmessage.AResource{A: a}})
			}
			if packed, err := reply.Pack(); err == nil {
				_, _ = conn.WriteTo(packed, from)
			}
		}
	}()
	return server
}

// resolver is a resolver that asks this server only.
func (server *fakeDNS) resolver() *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "udp", server.addr)
	}}
}
