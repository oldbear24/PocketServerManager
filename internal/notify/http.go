package notify

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// The request of an HTTP channel, and how its answer is classified.

const (
	// maxRequestBody is the most a message's request may carry.
	maxRequestBody = 16 << 10
	// maxRetryAfter is the longest Retry-After honoured.
	maxRetryAfter = time.Hour
)

// post sends one request of an HTTP channel to target and tells how it went:
// nil for a 2xx, else a Failure whose reason holds none of secrets.
func post(ctx context.Context, client *http.Client, target *url.URL, header http.Header, body []byte, secrets []string) *Failure {
	if len(body) > maxRequestBody {
		return &Failure{Reason: "The message is too long to send.", Permanent: true}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		// its text would hold the URL
		return &Failure{Reason: "The channel's address is not valid.", Permanent: true}
	}
	for name, values := range header {
		request.Header[name] = values
	}
	request.Header.Set("User-Agent", "PocketCloud")
	response, err := client.Do(request)
	if err != nil {
		return failureOf(ctx, err, target.Hostname(), secrets)
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxResponseBody))
	return statusFailure(response, target.Host, time.Now())
}

// statusFailure classifies an answer: a 2xx went through; a redirect is
// never followed and fails for good, as does a 4xx other than 408, 425 and
// 429; those and a 5xx are tried again, after the Retry-After the server
// asked for, if any.
func statusFailure(response *http.Response, host string, now time.Time) *Failure {
	code := response.StatusCode
	answered := host + " answered " + statusText(code) + "."
	switch {
	case code >= 200 && code < 300:
		return nil
	case code >= 300 && code < 400:
		return &Failure{Reason: answered + " PocketCloud does not follow redirects.", Permanent: true}
	case code == http.StatusRequestTimeout, code == http.StatusTooEarly, code == http.StatusTooManyRequests, code >= 500:
		return &Failure{Reason: answered, RetryAfter: retryAfter(response.Header.Get("Retry-After"), now)}
	case code >= 400:
		return &Failure{Reason: answered, Permanent: true}
	default:
		return &Failure{Reason: answered}
	}
}

// statusText is a status as "401 Unauthorized", from the standard's names:
// never from the server's own reason phrase, which could say anything.
func statusText(code int) string {
	if text := http.StatusText(code); text != "" {
		return strconv.Itoa(code) + " " + text
	}
	return strconv.Itoa(code)
}

// retryAfter reads a Retry-After header, in seconds or as an HTTP date, up
// to an hour; zero when it asks for nothing usable.
func retryAfter(value string, now time.Time) time.Duration {
	if value == "" {
		return 0
	}
	var wait time.Duration
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds > int64(maxRetryAfter/time.Second) {
			return maxRetryAfter
		}
		wait = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(value); err == nil {
		wait = at.Sub(now)
	}
	return min(max(wait, 0), maxRetryAfter)
}
