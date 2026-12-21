package notify

import (
	"context"
	"mime"
	"strings"
	"testing"
)

// ntfyChannel is an ntfy channel of a receiver on 127.0.0.1.
func ntfyChannel(t *testing.T, config NtfyConfig) Channel {
	t.Helper()
	return Channel{ID: "chntfy", Name: "Phone", Kind: KindNtfy, Config: configJSON(t, config), AllowPrivate: true}
}

// TestNtfyPostsTheMessageToItsTopic: POST {url}/{topic}, the body as text,
// the title, priority, tags and link in ntfy's headers, and the token only
// in Authorization, never in the URL.
func TestNtfyPostsTheMessageToItsTopic(t *testing.T) {
	rec := newReceiver(t)
	channel := ntfyChannel(t, NtfyConfig{URL: rec.URL + "/ntfy/", Topic: "pc-check", Token: "tk_marker0token"})
	if err := Send(context.Background(), channel, opened(sampleAlert()), loopback); err != nil {
		t.Fatal(err)
	}
	got := rec.only(t)
	if got.Method != "POST" || got.URL != "/ntfy/pc-check" {
		t.Errorf("%s %s", got.Method, got.URL)
	}
	for name, want := range map[string]string{
		"Title":         "[PocketCloud] Warning: /srv is 91 % full",
		"Priority":      "4",
		"Tags":          "warning",
		"Click":         "https://panel.example.org/alerts",
		"Authorization": "Bearer tk_marker0token",
		"Content-Type":  "text/plain; charset=utf-8",
	} {
		if value := got.Header.Get(name); value != want {
			t.Errorf("%s: %q, want %q", name, value, want)
		}
	}
	text := string(got.Body)
	for _, want := range []string{"/srv is 91 % full\n", "Server: vps-wedos\n", "Since: 2026-12-21 08:14 UTC\n", "https://panel.example.org/alerts\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("the body lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(got.URL, "tk_marker0token") {
		t.Error("the token is in the URL")
	}
}

// TestNtfyPriorities: 5 critical, 4 warning, 3 info, 2 resolved, with
// their tags; an escalation is critical, a test an ordinary notification.
func TestNtfyPriorities(t *testing.T) {
	rec := newReceiver(t)
	channel := ntfyChannel(t, NtfyConfig{URL: rec.URL, Topic: "pc-check"})
	for _, tc := range []struct {
		event, severity, priority, tags string
	}{
		{EventOpened, "critical", "5", "rotating_light"},
		{EventOpened, "warning", "4", "warning"},
		{EventOpened, "info", "3", "information_source"},
		{EventEscalated, "critical", "5", "rotating_light"},
		{EventResolved, "critical", "2", "white_check_mark"},
		{EventResolved, "warning", "2", "white_check_mark"},
		{EventTest, "", "3", "information_source"},
	} {
		message := opened(sampleAlert())
		message.Event = tc.event
		message.Alert.Severity = tc.severity
		if tc.event == EventTest {
			message = Message{Event: EventTest, SentAt: sentAt}
		}
		before := len(rec.got())
		if err := Send(context.Background(), channel, message, loopback); err != nil {
			t.Fatal(err)
		}
		got := rec.got()[before]
		if got.Header.Get("Priority") != tc.priority || got.Header.Get("Tags") != tc.tags {
			t.Errorf("%s %s: priority %q, tags %q", tc.event, tc.severity, got.Header.Get("Priority"), got.Header.Get("Tags"))
		}
		if got.Header.Get("Authorization") != "" {
			t.Error("a channel without a token sends Authorization")
		}
	}
}

// TestNtfyLogsInWithAUserAndPassword: Basic, as ntfy takes it.
func TestNtfyLogsInWithAUserAndPassword(t *testing.T) {
	rec := newReceiver(t)
	channel := ntfyChannel(t, NtfyConfig{URL: rec.URL, Topic: "pc-check", Username: "panel", Password: "pw-marker-77"})
	if err := Send(context.Background(), channel, opened(sampleAlert()), loopback); err != nil {
		t.Fatal(err)
	}
	got := rec.only(t)
	if got.Header.Get("Authorization") != "Basic cGFuZWw6cHctbWFya2VyLTc3" || strings.Contains(got.URL, "pw-marker-77") {
		t.Errorf("%q %s", got.Header.Get("Authorization"), got.URL)
	}
}

// TestNtfyEncodesATitleThatIsNotASCII: as RFC 2047 says, which ntfy reads.
func TestNtfyEncodesATitleThatIsNotASCII(t *testing.T) {
	rec := newReceiver(t)
	alert := sampleAlert()
	alert.Message = "Disk /srv je plný na 91 %"
	if err := Send(context.Background(), ntfyChannel(t, NtfyConfig{URL: rec.URL, Topic: "pc-check"}), opened(alert), loopback); err != nil {
		t.Fatal(err)
	}
	header := rec.only(t).Header.Get("Title")
	decoded, err := new(mime.WordDecoder).DecodeHeader(header)
	if err != nil || decoded != "[PocketCloud] Warning: Disk /srv je plný na 91 %" || !isASCII(header) {
		t.Errorf("%q → %q %v", header, decoded, err)
	}
}

// TestNtfyRefusesAConfigurationThatTurnedInvalid: a channel whose
// allow_private was taken back no longer sends over http.
func TestNtfyRefusesAConfigurationThatTurnedInvalid(t *testing.T) {
	rec := newReceiver(t)
	channel := ntfyChannel(t, NtfyConfig{URL: rec.URL, Topic: "pc-check"})
	channel.AllowPrivate = false
	failure := mustFail(t, Send(context.Background(), channel, opened(sampleAlert()), loopback))
	if !failure.Permanent || !strings.HasPrefix(failure.Reason, "The channel's settings are not valid: url: Use https") {
		t.Errorf("%+v", failure)
	}
	if len(rec.got()) != 0 {
		t.Error("the receiver got the message")
	}
}
