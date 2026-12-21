package notify

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	validation "github.com/pocketbase/ozzo-validation/v4"
)

// validate runs ValidateConfig on a network whose names resolve to address
// only, so that no test asks a real DNS server.
func validate(t *testing.T, kind Kind, config any, allowPrivate bool, address string) ([]byte, string, validation.Errors) {
	t.Helper()
	network := Network{resolver: newFakeDNS(t, address).resolver()}
	raw, ok := config.([]byte)
	if !ok {
		raw = configJSON(t, config)
	}
	normalized, summary, err := ValidateConfig(context.Background(), kind, raw, allowPrivate, network)
	if err == nil {
		return normalized, summary, nil
	}
	var errs validation.Errors
	if !errors.As(err, &errs) {
		t.Fatalf("the error is a %T: %v", err, err)
	}
	if normalized != nil || summary != "" {
		t.Errorf("a configuration that is not valid gave %s, %q", normalized, summary)
	}
	return nil, "", errs
}

// fieldError is the message of a field's error, empty for none.
func fieldError(errs validation.Errors, field string) string {
	if err, ok := errs[field]; ok {
		return err.Error()
	}
	return ""
}

// TestURLRules: https, or http with allow_private; a host, no user
// information, no fragment; the web's ports and 1024 to 65535; at most
// 2048 characters; an address that the guard refuses is refused as an IP
// literal and as a name that resolves to it.
func TestURLRules(t *testing.T) {
	for _, tc := range []struct {
		url     string
		private bool
		address string // what names resolve to
		want    string // part of the url's error; empty for none
	}{
		{"https://ntfy.example.org", false, "93.184.215.14", ""},
		{"https://NTFY.Example.org:8443/base/", false, "93.184.215.14", ""},
		{"http://ntfy.example.org", false, "93.184.215.14", "Use https"},
		{"http://ntfy.example.org", true, "93.184.215.14", ""},
		{"ftp://ntfy.example.org", true, "93.184.215.14", "Must be a URL"},
		{"ntfy.example.org", true, "93.184.215.14", "Must be a URL"},
		{"mailto:admin@example.org", true, "93.184.215.14", "Must be a URL"},
		{"https://", true, "93.184.215.14", "Must name a server"},
		{"https://user:pass@ntfy.example.org", true, "93.184.215.14", "no user nor password"},
		{"https://ntfy.example.org/#top", true, "93.184.215.14", "no fragment"},
		{"https://ntfy.example.org:25", true, "93.184.215.14", "The port must be"},
		{"https://ntfy.example.org:1023", true, "93.184.215.14", "The port must be"},
		{"https://ntfy.example.org:0", true, "93.184.215.14", "The port must be"},
		{"https://ntfy.example.org:99999", true, "93.184.215.14", "The port must be"},
		{"https://ntfy.example.org:1024", true, "93.184.215.14", ""},
		{"https://ntfy.example.org/?a=b", true, "93.184.215.14", "has no query"},
		{"https://ntfy.example.org/" + strings.Repeat("a", 2048), true, "93.184.215.14", "at most 2048"},
		{"http://127.0.0.1:8080", true, "93.184.215.14", "127.0.0.1 is an address PocketCloud never sends notifications to."},
		{"http://[::1]:8080", true, "93.184.215.14", "::1 is an address PocketCloud never sends notifications to."},
		{"http://[::ffff:127.0.0.1]:8080", true, "93.184.215.14", "never sends"},
		{"http://169.254.169.254/latest", true, "93.184.215.14", "169.254.169.254 is an address PocketCloud never sends notifications to."},
		{"http://0.0.0.0:8080", true, "93.184.215.14", "never sends"},
		{"https://10.0.0.5", false, "93.184.215.14", "10.0.0.5 is a private address; allow private addresses for this channel to reach it."},
		{"http://10.0.0.5:8080", true, "93.184.215.14", ""},
		{"http://192.0.2.2:8081", true, "93.184.215.14", ""},
		{"https://1.1.1.1", false, "93.184.215.14", ""},
		// odd spellings of an address are no host names
		{"http://2130706433:8080", true, "93.184.215.14", "Must name a server by a host name"},
		{"http://0x7f.1:8080", true, "93.184.215.14", "Must name a server by a host name"},
		{"http://127.1:8080", true, "93.184.215.14", "Must name a server by a host name"},
		// a name is resolved once, as the channel is saved
		{"https://ntfy.example", false, "127.0.0.1", "ntfy.example resolves to 127.0.0.1, an address PocketCloud never sends notifications to."},
		{"https://ntfy.example", true, "169.254.169.254", "resolves to 169.254.169.254"},
		{"https://ntfy.example", false, "10.0.0.5", "ntfy.example resolves to a private address (10.0.0.5); allow private addresses for this channel to reach it."},
		{"https://ntfy.example", true, "10.0.0.5", ""},
		{"https://ntfy.example", false, "93.184.215.14", ""},
	} {
		config := NtfyConfig{URL: tc.url, Topic: "pc-check"}
		_, _, errs := validate(t, KindNtfy, config, tc.private, tc.address)
		got := fieldError(errs, "url")
		switch {
		case tc.want == "" && got != "":
			t.Errorf("%s (private %v): %s", tc.url, tc.private, got)
		case tc.want != "" && !strings.Contains(got, tc.want):
			t.Errorf("%s (private %v): %q, want %q", tc.url, tc.private, got, tc.want)
		}
	}
}

// TestANameThatDoesNotResolveIsNoProblem: the save is no place to tell a
// DNS outage from a typo; the test send says which.
func TestANameThatDoesNotResolveIsNoProblem(t *testing.T) {
	network := Network{resolver: newFakeDNS(t, "93.184.215.14").resolver()}
	config := configJSON(t, GotifyConfig{URL: "https://gotify.invalid", Token: "AbCdEf0123"})
	if _, _, err := ValidateConfig(context.Background(), KindGotify, config, false, network); err != nil {
		t.Fatal(err)
	}
}

// TestValidateNtfy: a topic, a token or a user and password, never both;
// the URL as the server's base; the summary only scheme, host and port.
func TestValidateNtfy(t *testing.T) {
	normalized, summary, errs := validate(t, KindNtfy, NtfyConfig{URL: "https://NTFY.example.org:8443/base/", Topic: " secret-topic ", Token: "tk_abcdefghijkl"}, false, "93.184.215.14")
	if errs != nil {
		t.Fatal(errs)
	}
	if summary != "https://ntfy.example.org:8443" {
		t.Errorf("summary %q", summary)
	}
	var config NtfyConfig
	if err := json.Unmarshal(normalized, &config); err != nil {
		t.Fatal(err)
	}
	if config != (NtfyConfig{URL: "https://ntfy.example.org:8443/base", Topic: "secret-topic", Token: "tk_abcdefghijkl"}) {
		t.Errorf("normalized %+v", config)
	}

	for _, tc := range []struct {
		config NtfyConfig
		field  string
		want   string
	}{
		{NtfyConfig{URL: "https://ntfy.example.org"}, "topic", "1 to 64"},
		{NtfyConfig{URL: "https://ntfy.example.org", Topic: "a/b"}, "topic", "1 to 64"},
		{NtfyConfig{URL: "https://ntfy.example.org", Topic: strings.Repeat("a", 65)}, "topic", "1 to 64"},
		{NtfyConfig{URL: "https://ntfy.example.org", Topic: "t", Token: "tk", Username: "u", Password: "p"}, "token", "not both"},
		{NtfyConfig{URL: "https://ntfy.example.org", Topic: "t", Username: "u"}, "password", "needs its password"},
		{NtfyConfig{URL: "https://ntfy.example.org", Topic: "t", Password: "p"}, "username", "needs its user"},
		{NtfyConfig{URL: "https://ntfy.example.org", Topic: "t", Username: "a:b", Password: "p"}, "username", "no colon"},
		{NtfyConfig{URL: "https://ntfy.example.org", Topic: "t", Token: "tk with space"}, "token", "no spaces"},
		{NtfyConfig{URL: "https://ntfy.example.org", Topic: "t", Token: strings.Repeat("t", 257)}, "token", "at most 256"},
		{NtfyConfig{Topic: "t"}, "url", "Cannot be blank"},
	} {
		_, _, errs := validate(t, KindNtfy, tc.config, false, "93.184.215.14")
		if got := fieldError(errs, tc.field); !strings.Contains(got, tc.want) {
			t.Errorf("%+v: %s is %q (%v)", tc.config, tc.field, got, errs)
		}
	}
	if _, _, errs := validate(t, KindNtfy, NtfyConfig{URL: "https://ntfy.example.org", Topic: "t", Username: "user", Password: "pass\nword"}, false, "93.184.215.14"); fieldError(errs, "password") == "" {
		t.Error("a password with a line break")
	}
	if _, _, errs := validate(t, KindNtfy, NtfyConfig{URL: "https://ntfy.example.org", Topic: "t", Username: "user", Password: "p4ss w0rd"}, false, "93.184.215.14"); errs != nil {
		t.Errorf("a user and a password with a space: %v", errs)
	}
}

// TestValidateGotify: a token is required; the URL is the server's base.
func TestValidateGotify(t *testing.T) {
	normalized, summary, errs := validate(t, KindGotify, GotifyConfig{URL: "http://192.168.1.10:8082/", Token: "AbCdEf0123"}, true, "93.184.215.14")
	if errs != nil {
		t.Fatal(errs)
	}
	if summary != "http://192.168.1.10:8082" || string(normalized) != `{"url":"http://192.168.1.10:8082","token":"AbCdEf0123"}` {
		t.Errorf("%q %s", summary, normalized)
	}
	if _, _, errs := validate(t, KindGotify, GotifyConfig{URL: "https://gotify.example.org"}, false, "93.184.215.14"); fieldError(errs, "token") != "Cannot be blank." {
		t.Errorf("no token: %v", errs)
	}
	if _, _, errs := validate(t, KindGotify, GotifyConfig{URL: "https://gotify.example.org", Token: "a\tb"}, false, "93.184.215.14"); fieldError(errs, "token") == "" {
		t.Error("a token with a tab")
	}
}

// TestValidateWebhook: the URL keeps its path and query, which the summary
// never shows; the secret is the panel's, long.
func TestValidateWebhook(t *testing.T) {
	secret := strings.Repeat("ab", 24)
	normalized, summary, errs := validate(t, KindWebhook, WebhookConfig{URL: "https://Hooks.example.org/T0K3N/path?key=s3cr3t&x=1", Secret: secret}, false, "93.184.215.14")
	if errs != nil {
		t.Fatal(errs)
	}
	if summary != "https://hooks.example.org" {
		t.Errorf("summary %q", summary)
	}
	var config WebhookConfig
	if err := json.Unmarshal(normalized, &config); err != nil {
		t.Fatal(err)
	}
	if config.URL != "https://hooks.example.org/T0K3N/path?key=s3cr3t&x=1" || config.Secret != secret {
		t.Errorf("normalized %+v", config)
	}
	if _, _, errs := validate(t, KindWebhook, WebhookConfig{URL: "https://hooks.example.org"}, false, "93.184.215.14"); !strings.Contains(fieldError(errs, "secret"), "at least 16") {
		t.Errorf("no secret: %v", errs)
	}
}

// TestValidateEmail: 1 to 10 addresses that net/mail reads, without line
// breaks, each once; the summary is the recipients.
func TestValidateEmail(t *testing.T) {
	normalized, summary, errs := validate(t, KindEmail, EmailConfig{To: []string{" admin@example.org ", "Ops Team <ops@example.org>", "ADMIN@example.org"}}, false, "93.184.215.14")
	if errs != nil {
		t.Fatal(errs)
	}
	if string(normalized) != `{"to":["admin@example.org","\"Ops Team\" <ops@example.org>"]}` || summary != "admin@example.org, ops@example.org" {
		t.Errorf("%s %q", normalized, summary)
	}
	many := make([]string, 11)
	for i := range many {
		many[i] = "a" + string(rune('a'+i)) + "@example.org"
	}
	for _, tc := range []struct {
		to   []string
		want string
	}{
		{nil, "at least one"},
		{[]string{"not an address"}, "e-mail address"},
		{[]string{"admin@example.org\r\nBcc: x@example.org"}, "e-mail address"},
		{[]string{"a@example.org, b@example.org"}, "e-mail address"},
		{many, "At most 10"},
	} {
		if _, _, errs := validate(t, KindEmail, EmailConfig{To: tc.to}, false, "93.184.215.14"); !strings.Contains(fieldError(errs, "to"), tc.want) {
			t.Errorf("%q: %v", tc.to, errs)
		}
	}
}

// TestAConfigurationOfOtherFieldsIsRefused: a field of another kind, or no
// object, is a typo or a mix-up, not something to ignore.
func TestAConfigurationOfOtherFieldsIsRefused(t *testing.T) {
	for _, raw := range []string{`{"url":"https://ntfy.example.org","topic":"t","secret":"x"}`, `[]`, `"x"`, `{}{}`, ``} {
		_, _, errs := validate(t, KindNtfy, []byte(raw), false, "93.184.215.14")
		if fieldError(errs, "config") == "" {
			t.Errorf("%s: %v", raw, errs)
		}
	}
	if _, _, errs := validate(t, Kind("pager"), []byte(`{}`), false, "93.184.215.14"); fieldError(errs, "kind") == "" {
		t.Errorf("an unknown kind: %v", errs)
	}
}

// TestTheSummaryHoldsNoSecret: neither path, query, topic nor token.
func TestTheSummaryHoldsNoSecret(t *testing.T) {
	for kind, config := range map[Kind]any{
		KindNtfy:    NtfyConfig{URL: "https://ntfy.example.org/PATHSECRET", Topic: "TOPICSECRET", Username: "user", Password: "PASSWORDSECRET"},
		KindGotify:  GotifyConfig{URL: "https://gotify.example.org/PATHSECRET", Token: "TOKENSECRET"},
		KindWebhook: WebhookConfig{URL: "https://hooks.example.org/PATHSECRET?QUERYSECRET=1", Secret: "SECRETSECRETSECRET"},
	} {
		_, summary, errs := validate(t, kind, config, false, "93.184.215.14")
		if errs != nil || summary == "" || strings.Contains(summary, "SECRET") {
			t.Errorf("%s: %q %v", kind, summary, errs)
		}
	}
}
