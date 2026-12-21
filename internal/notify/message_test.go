package notify

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// TestTitles: the severity leads, or the escalation, the end, the test; on
// one line and at most 200 characters.
func TestTitles(t *testing.T) {
	alert := sampleAlert()
	for _, tc := range []struct {
		event, severity, want string
	}{
		{EventOpened, "critical", "[PocketCloud] Critical: /srv is 91 % full"},
		{EventOpened, "warning", "[PocketCloud] Warning: /srv is 91 % full"},
		{EventOpened, "info", "[PocketCloud] Info: /srv is 91 % full"},
		{EventEscalated, "critical", "[PocketCloud] Escalated to critical: /srv is 91 % full"},
		{EventResolved, "critical", "[PocketCloud] Resolved: /srv is 91 % full"},
	} {
		alert.Severity = tc.severity
		if got := title(Message{Event: tc.event, Alert: alert}); got != tc.want {
			t.Errorf("%s %s: %q", tc.event, tc.severity, got)
		}
	}
	if got := title(Message{Event: EventTest}); got != "[PocketCloud] Test" {
		t.Errorf("test: %q", got)
	}

	alert.Severity = "info"
	alert.Message = "line one\r\nBcc: someone@example.org\nline\tthree"
	if got := title(Message{Event: EventOpened, Alert: alert}); got != "[PocketCloud] Info: line one Bcc: someone@example.org line three" {
		t.Errorf("line breaks: %q", got)
	}
	alert.Message = strings.Repeat("ž", 300)
	got := title(Message{Event: EventOpened, Alert: alert})
	if utf8.RuneCountInString(got) != maxTitle || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) {
		t.Errorf("a long title: %d characters, %q", utf8.RuneCountInString(got), got)
	}
	alert.Message = ""
	if got := title(Message{Event: EventOpened, Alert: alert}); got != "[PocketCloud] Info: host_disk_full" {
		t.Errorf("no message: %q", got)
	}
}

// TestBodies: the message, the server, since when in UTC and the
// channel's zone, how long a resolved one lasted and who acknowledged it,
// and the link.
func TestBodies(t *testing.T) {
	alert := sampleAlert()
	alert.ResolvedAt = alert.FirstSeen.Add(2*time.Hour + 14*time.Minute + 20*time.Second)
	alert.AcknowledgedAt = alert.FirstSeen.Add(time.Minute)
	alert.AcknowledgedBy = "jana@example.org"
	channel := Channel{Name: "Phone", QuietTZ: "Europe/Prague"}
	message := Message{Event: EventResolved, Alert: alert, SentAt: sentAt, Link: "https://panel.example.org/alerts"}
	want := "/srv is 91 % full\n\nServer: vps-wedos\nSince: 2026-12-21 08:14 UTC (2026-12-21 09:14 Europe/Prague)\n" +
		"Lasted 2 h 14 min\nAcknowledged by jana@example.org\n\nhttps://panel.example.org/alerts\n"
	if got := body(channel, message); got != want {
		t.Errorf("resolved:\n%s\nwant\n%s", got, want)
	}

	message = Message{Event: EventOpened, Alert: sampleAlert(), SentAt: sentAt}
	message.Alert.HostName = ""
	want = "/srv is 91 % full\n\nServer: host1\nSince: 2026-12-21 08:14 UTC\n"
	if got := body(Channel{QuietTZ: "UTC"}, message); got != want {
		t.Errorf("opened:\n%s\nwant\n%s", got, want)
	}
	message.Alert.Host = ""
	if got := body(Channel{}, message); strings.Contains(got, "Server:") {
		t.Errorf("an alert of no server:\n%s", got)
	}

	if got := body(Channel{Name: "Phone\r\nX"}, Message{Event: EventTest, Link: "https://panel.example.org/alerts"}); got != "This is a test from PocketCloud: notifications through Phone X work.\n\nhttps://panel.example.org/alerts\n" {
		t.Errorf("test: %q", got)
	}
}

// TestHowLongAnAlertLasted: the two largest units.
func TestHowLongAnAlertLasted(t *testing.T) {
	for duration, want := range map[time.Duration]string{
		30 * time.Second:                "under a minute",
		-time.Minute:                    "under a minute",
		time.Minute:                     "1 min",
		59*time.Minute + 59*time.Second: "59 min",
		time.Hour:                       "1 h",
		2*time.Hour + 14*time.Minute:    "2 h 14 min",
		26 * time.Hour:                  "1 d 2 h",
		72 * time.Hour:                  "3 d",
	} {
		if got := lasted(duration); got != want {
			t.Errorf("%v: %q, want %q", duration, got, want)
		}
	}
}

// TestLooks: ntfy's priority and tag and Gotify's priority of each event
// and severity.
func TestLooks(t *testing.T) {
	for _, tc := range []struct {
		event, severity string
		want            look
	}{
		{EventOpened, "critical", look{5, "rotating_light", 8}},
		{EventOpened, "warning", look{4, "warning", 5}},
		{EventOpened, "info", look{3, "information_source", 2}},
		{EventEscalated, "warning", look{5, "rotating_light", 8}},
		{EventResolved, "critical", look{2, "white_check_mark", 2}},
		{EventTest, "critical", look{3, "information_source", 5}},
	} {
		alert := sampleAlert()
		alert.Severity = tc.severity
		if got := lookOf(Message{Event: tc.event, Alert: alert}); got != tc.want {
			t.Errorf("%s %s: %+v", tc.event, tc.severity, got)
		}
	}
	if got := lookOf(Message{Event: EventTest}); got != (look{3, "information_source", 5}) {
		t.Errorf("a test without an alert: %+v", got)
	}
}
