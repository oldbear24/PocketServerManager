package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// webhookSecret is the tests' webhook secret, as the panel makes one.
const webhookSecret = "5ecret5ecret5ecret5ecret5ecret5ecret5ecret5ecret"

// webhookChannel is a webhook channel of a receiver on 127.0.0.1.
func webhookChannel(t *testing.T, url string) Channel {
	t.Helper()
	return Channel{ID: "chhook", Name: "Hook", Kind: KindWebhook, Config: configJSON(t, WebhookConfig{URL: url, Secret: webhookSecret}), AllowPrivate: true}
}

// verify checks a request's signature as a receiver would: HMAC-SHA256 of
// the timestamp header, ".", and the body, by the secret.
func verify(t *testing.T, got received) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write([]byte(got.Header.Get("X-PocketCloud-Timestamp") + "." + string(got.Body)))
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(got.Header.Get("X-PocketCloud-Signature")), []byte(want)) {
		t.Errorf("the signature %q is not %q", got.Header.Get("X-PocketCloud-Signature"), want)
	}
}

// TestAWebhookGetsTheSignedPayload: the payload version 1, its headers,
// and a signature that the secret verifies; the URL with its path and
// query as set.
func TestAWebhookGetsTheSignedPayload(t *testing.T) {
	rec := newReceiver(t)
	alert := sampleAlert()
	alert.Status = "resolved"
	alert.ResolvedAt = time.Date(2026, 12, 21, 10, 28, 0, 0, time.UTC)
	message := Message{Event: EventResolved, Delivery: "dlvr00000000002", Thread: "dlvr00000000001", SentAt: sentAt, Alert: alert, Link: "https://panel.example.org/alerts"}
	if err := Send(context.Background(), webhookChannel(t, rec.URL+"/hooks/T0K3N?key=q5ecret"), message, loopback); err != nil {
		t.Fatal(err)
	}
	got := rec.only(t)
	verify(t, got)
	if got.URL != "/hooks/T0K3N?key=q5ecret" {
		t.Errorf("URL %s", got.URL)
	}
	for name, want := range map[string]string{
		"Content-Type":            "application/json",
		"X-PocketCloud-Event":     "resolved",
		"X-PocketCloud-Delivery":  "dlvr00000000002",
		"X-PocketCloud-Timestamp": strconv.FormatInt(sentAt.Unix(), 10),
	} {
		if value := got.Header.Get(name); value != want {
			t.Errorf("%s: %q, want %q", name, value, want)
		}
	}
	const want = `{"version":1,"event":"resolved","delivery":"dlvr00000000002","sent_at":"2026-12-21T10:28:30Z",` +
		`"alert":{"id":"alrt000000000a1","rule":"host_disk_full","kind":"host_disk_full","target":"host1:/srv",` +
		`"host":"host1","host_name":"vps-wedos","severity":"warning","status":"resolved","message":"/srv is 91 % full",` +
		`"data":{"mount":"/srv","percent":91,"threshold":85},"first_seen":"2026-12-21T08:14:05Z","last_seen":"2026-12-21T10:28:00Z",` +
		`"resolved_at":"2026-12-21T10:28:00Z","acknowledged_at":null,"url":"https://panel.example.org/alerts"}}`
	if string(got.Body) != want {
		t.Errorf("the body is\n%s\nnot\n%s", got.Body, want)
	}
	if Signature(webhookSecret, got.Header.Get("X-PocketCloud-Timestamp"), got.Body) != got.Header.Get("X-PocketCloud-Signature") {
		t.Error("Signature differs from the header")
	}
}

// TestAWebhookTestHasNoAlert: alert null, and a delivery id of its own, so
// that a receiver that de-duplicates takes each test.
func TestAWebhookTestHasNoAlert(t *testing.T) {
	rec := newReceiver(t)
	channel := webhookChannel(t, rec.URL)
	for range 2 {
		if err := Send(context.Background(), channel, Message{Event: EventTest}, loopback); err != nil {
			t.Fatal(err)
		}
	}
	got := rec.got()
	var payload map[string]any
	if err := json.Unmarshal(got[0].Body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["event"] != "test" || payload["alert"] != nil || payload["version"] != float64(1) {
		t.Errorf("%v", payload)
	}
	first, second := got[0].Header.Get("X-PocketCloud-Delivery"), got[1].Header.Get("X-PocketCloud-Delivery")
	if !strings.HasPrefix(first, "test-") || first == second || payload["delivery"] != first {
		t.Errorf("deliveries %q %q", first, second)
	}
	verify(t, got[0])
}

// TestARedirectIsNotFollowed: a 302 fails for good, and its target gets
// nothing.
func TestARedirectIsNotFollowed(t *testing.T) {
	target := newReceiver(t)
	rec := newReceiver(t)
	rec.answering(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/elsewhere", http.StatusFound)
	})
	failure := mustFail(t, Send(context.Background(), webhookChannel(t, rec.URL+"/redirect"), opened(sampleAlert()), loopback))
	host := strings.TrimPrefix(rec.URL, "http://")
	if !failure.Permanent || failure.Reason != host+" answered 302 Found. PocketCloud does not follow redirects." {
		t.Errorf("%+v", failure)
	}
	if len(target.got()) != 0 {
		t.Error("the redirect was followed")
	}
}

// TestHowAnAnswerFails: a 5xx, 408, 425 and 429 are tried again, after the
// Retry-After asked for, up to an hour; another 4xx fails for good.
func TestHowAnAnswerFails(t *testing.T) {
	rec := newReceiver(t)
	host := strings.TrimPrefix(rec.URL, "http://")
	channel := webhookChannel(t, rec.URL)
	for _, tc := range []struct {
		status     int
		retryAfter string
		permanent  bool
		wait       time.Duration
	}{
		{http.StatusInternalServerError, "", false, 0},
		{http.StatusBadGateway, "", false, 0},
		{http.StatusServiceUnavailable, "30", false, 30 * time.Second},
		{http.StatusTooManyRequests, "120", false, 2 * time.Minute},
		{http.StatusTooManyRequests, "7200", false, time.Hour},
		{http.StatusTooManyRequests, "-5", false, 0},
		{http.StatusTooManyRequests, "soon", false, 0},
		{http.StatusTooManyRequests, time.Now().Add(10 * time.Minute).UTC().Format(http.TimeFormat), false, 10 * time.Minute},
		{http.StatusServiceUnavailable, time.Now().Add(3 * time.Hour).UTC().Format(http.TimeFormat), false, time.Hour},
		{http.StatusServiceUnavailable, time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat), false, 0},
		{http.StatusRequestTimeout, "", false, 0},
		{http.StatusTooEarly, "", false, 0},
		{http.StatusNotFound, "", true, 0},
		{http.StatusBadRequest, "60", true, 0},
		{http.StatusForbidden, "", true, 0},
	} {
		rec.answering(func(w http.ResponseWriter, _ *http.Request) {
			if tc.retryAfter != "" {
				w.Header().Set("Retry-After", tc.retryAfter)
			}
			w.WriteHeader(tc.status)
		})
		failure := mustFail(t, Send(context.Background(), channel, opened(sampleAlert()), loopback))
		want := host + " answered " + strconv.Itoa(tc.status) + " " + http.StatusText(tc.status) + "."
		if failure.Permanent != tc.permanent || failure.Reason != want {
			t.Errorf("%d: %+v", tc.status, failure)
		}
		// an HTTP date is reckoned from the clock: a second may pass
		if failure.RetryAfter > tc.wait || failure.RetryAfter < max(tc.wait-2*time.Second, 0) {
			t.Errorf("%d %q: retry after %v, want %v", tc.status, tc.retryAfter, failure.RetryAfter, tc.wait)
		}
	}
}

// TestAFailureNeverShowsTheWebhooksSecrets: neither the path, the query,
// nor the secret, which an answer or an error of the network could carry.
func TestAFailureNeverShowsTheWebhooksSecrets(t *testing.T) {
	rec := newReceiver(t)
	rec.answering(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no "+r.URL.String(), http.StatusInternalServerError)
	})
	secretURL := "/hooks/PATHMARKER?token=QUERYMARKER"
	failure := mustFail(t, Send(context.Background(), webhookChannel(t, rec.URL+secretURL), opened(sampleAlert()), loopback))
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := closed.Addr().String()
	_ = closed.Close()
	refused := mustFail(t, Send(context.Background(), webhookChannel(t, "http://"+address+secretURL), opened(sampleAlert()), loopback))
	if refused.Reason != "The connection was refused." || refused.Permanent {
		t.Errorf("a closed port: %+v", refused)
	}
	for _, reason := range []string{failure.Reason, refused.Reason} {
		for _, secret := range []string{"PATHMARKER", "QUERYMARKER", webhookSecret, "hooks"} {
			if strings.Contains(reason, secret) {
				t.Errorf("%q holds %s", reason, secret)
			}
		}
	}
}

// TestALongMessageStaysWithinTheRequestsLimit: a message of 2048 characters
// that JSON could escape, and data of 4 KiB, still make a request.
func TestALongMessageStaysWithinTheRequestsLimit(t *testing.T) {
	rec := newReceiver(t)
	alert := sampleAlert()
	alert.Message = strings.Repeat("<\x01", 1024)
	alert.Data = map[string]any{"text": strings.Repeat("\x02", 4000)}
	if err := Send(context.Background(), webhookChannel(t, rec.URL), opened(alert), loopback); err != nil {
		t.Fatal(err)
	}
	got := rec.only(t)
	if len(got.Body) > maxRequestBody {
		t.Errorf("the body has %d bytes", len(got.Body))
	}
	verify(t, got)
}

// TestTheSendEndsWithItsContext: a receiver that does not answer holds the
// send only as long as its context, and a cancelled one says so.
func TestTheSendEndsWithItsContext(t *testing.T) {
	release := make(chan struct{})
	rec := newReceiver(t)
	rec.answering(func(http.ResponseWriter, *http.Request) { <-release })
	defer close(release)
	channel := webhookChannel(t, rec.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	failure := mustFail(t, Send(ctx, channel, opened(sampleAlert()), loopback))
	if failure.Reason != "The connection timed out." || failure.Permanent || time.Since(start) > 5*time.Second {
		t.Errorf("%+v after %v", failure, time.Since(start))
	}

	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	failure = mustFail(t, Send(ctx, channel, opened(sampleAlert()), loopback))
	if failure.Reason != "The send was cancelled." {
		t.Errorf("%+v", failure)
	}
}
