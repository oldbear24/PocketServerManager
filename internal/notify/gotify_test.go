package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// gotifyChannel is a Gotify channel of a receiver on 127.0.0.1.
func gotifyChannel(t *testing.T, config GotifyConfig) Channel {
	t.Helper()
	return Channel{ID: "chgotify", Name: "Gotify", Kind: KindGotify, Config: configJSON(t, config), AllowPrivate: true}
}

// TestGotifyPostsTheMessageWithItsKeyInAHeader: POST {url}/message, the
// token in X-Gotify-Key only, never ?token=, and the JSON of title,
// message, priority and the link to click.
func TestGotifyPostsTheMessageWithItsKeyInAHeader(t *testing.T) {
	rec := newReceiver(t)
	channel := gotifyChannel(t, GotifyConfig{URL: rec.URL + "/gotify", Token: "AppMarkerToken9"})
	alert := sampleAlert()
	alert.Severity = "critical"
	if err := Send(context.Background(), channel, opened(alert), loopback); err != nil {
		t.Fatal(err)
	}
	got := rec.only(t)
	if got.Method != "POST" || got.URL != "/gotify/message" {
		t.Errorf("%s %s", got.Method, got.URL)
	}
	if got.Header.Get("X-Gotify-Key") != "AppMarkerToken9" || got.Header.Get("Content-Type") != "application/json" {
		t.Errorf("headers %v", got.Header)
	}
	if strings.Contains(got.URL, "AppMarkerToken9") || strings.Contains(got.URL, "token") {
		t.Errorf("the token is in the URL %s", got.URL)
	}
	var payload struct {
		Title    string `json:"title"`
		Message  string `json:"message"`
		Priority int    `json:"priority"`
		Extras   map[string]map[string]map[string]string
	}
	if err := json.Unmarshal(got.Body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Title != "[PocketCloud] Critical: /srv is 91 % full" || payload.Priority != 8 ||
		!strings.HasPrefix(payload.Message, "/srv is 91 % full\n") ||
		payload.Extras["client::notification"]["click"]["url"] != "https://panel.example.org/alerts" {
		t.Errorf("%+v", payload)
	}
}

// TestGotifyPriorities: 8 critical and escalated, 5 warning, 2 info and
// resolved; a test 5, as an ordinary message.
func TestGotifyPriorities(t *testing.T) {
	rec := newReceiver(t)
	channel := gotifyChannel(t, GotifyConfig{URL: rec.URL, Token: "AppMarkerToken9"})
	for _, tc := range []struct {
		event, severity string
		priority        int
	}{
		{EventOpened, "critical", 8},
		{EventOpened, "warning", 5},
		{EventOpened, "info", 2},
		{EventEscalated, "critical", 8},
		{EventResolved, "critical", 2},
		{EventTest, "", 5},
	} {
		message := opened(sampleAlert())
		message.Event = tc.event
		message.Alert.Severity = tc.severity
		message.Link = ""
		if tc.event == EventTest {
			message = Message{Event: EventTest, SentAt: sentAt}
		}
		before := len(rec.got())
		if err := Send(context.Background(), channel, message, loopback); err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.got()[before].Body, &payload); err != nil {
			t.Fatal(err)
		}
		if payload["priority"] != float64(tc.priority) {
			t.Errorf("%s %s: priority %v", tc.event, tc.severity, payload["priority"])
		}
		if _, ok := payload["extras"]; ok {
			t.Errorf("a message without a link has extras: %v", payload)
		}
	}
}

// TestGotifyThatRefusesTheKeyFailsForGood: 401 is no trouble of the network,
// and its reason names the host, not the token.
func TestGotifyThatRefusesTheKeyFailsForGood(t *testing.T) {
	rec := newReceiver(t)
	rec.answering(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "token AppMarkerToken9 is not valid", http.StatusUnauthorized)
	})
	failure := mustFail(t, Send(context.Background(), gotifyChannel(t, GotifyConfig{URL: rec.URL, Token: "AppMarkerToken9"}), opened(sampleAlert()), loopback))
	if !failure.Permanent || failure.Reason != strings.TrimPrefix(rec.URL, "http://")+" answered 401 Unauthorized." {
		t.Errorf("%+v", failure)
	}
}
