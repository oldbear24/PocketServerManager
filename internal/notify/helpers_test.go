package notify

import (
	"time"
)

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
