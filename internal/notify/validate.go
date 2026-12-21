package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	validation "github.com/pocketbase/ozzo-validation/v4"
)

// What a channel's configuration may hold, checked as an admin saves it and
// again, without a lookup, before each send.

const (
	// maxURL is the longest URL of a channel.
	maxURL = 2048
	// maxRecipients is the most addresses of an e-mail channel.
	maxRecipients = 10
	// maxToken is the longest token, password or secret.
	maxToken = 256
	// minSecret is the shortest webhook secret; the panel makes 48
	// characters.
	minSecret = 16
	// maxSummary is the longest summary, as notification_channels.summary
	// holds it.
	maxSummary = 512
	// lookupTimeout bounds the one lookup of a channel's host name as it
	// is saved.
	lookupTimeout = 3 * time.Second
)

var (
	// topicPattern is an ntfy topic.
	topicPattern = regexp.MustCompile(`^[-_A-Za-z0-9]{1,64}$`)
	// hostPattern is a host name: labels of letters, digits, hyphens and
	// underscores (Docker's service names have them), with or without the
	// root's dot.
	hostPattern = regexp.MustCompile(`^([a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?\.)*[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?\.?$`)
	// numericLabel is a last label of digits only: no host name, but how
	// odd spellings of an address, such as 2130706433 or 0x7f.1, end.
	numericLabel = regexp.MustCompile(`(^|\.)(0x[0-9a-f]*|[0-9]+)\.?$`)
)

// problem is a field's problem, as a validation error and as the reason of
// a send that its configuration stopped.
type problem struct {
	code    string
	message string
}

func (p *problem) err() validation.Error { return validation.NewError(p.code, p.message) }

// urlRules are a URL's rules beyond those of every channel's.
type urlRules struct {
	// path and query: a webhook's URL may have both; a server's base a
	// path only, to which the channel adds its own.
	query bool
}

// checkURL checks a channel's URL: at most 2048 characters; https, or http
// only with allowPrivate; a host and no user information, no fragment; port
// 80, 443 or 1024 to 65535; an IP literal that allowed refuses is refused.
// It gives back the URL normalised, its scheme and host in lower case.
func checkURL(raw string, rules urlRules, allowPrivate bool, network Network) (*url.URL, *problem) {
	raw = strings.TrimSpace(raw)
	switch {
	case raw == "":
		return nil, &problem{"validation_required", "Cannot be blank."}
	case len(raw) > maxURL:
		return nil, &problem{"validation_url_too_long", "Must be at most 2048 characters."}
	case strings.ContainsFunc(raw, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return nil, &problem{"validation_invalid_url", "Must be a URL, such as https://ntfy.example.org."}
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Opaque != "" {
		return nil, &problem{"validation_invalid_url", "Must be a URL, such as https://ntfy.example.org."}
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	switch {
	case parsed.Scheme == "https":
	case parsed.Scheme == "http" && allowPrivate:
	case parsed.Scheme == "http":
		return nil, &problem{"validation_https_required", "Use https; http is only for a service on your own network, once private addresses are allowed."}
	default:
		return nil, &problem{"validation_invalid_url", "Must be a URL, such as https://ntfy.example.org."}
	}
	switch {
	case parsed.User != nil:
		return nil, &problem{"validation_url_userinfo", "Must hold no user nor password; they have fields of their own."}
	case parsed.Fragment != "" || strings.Contains(raw, "#"):
		return nil, &problem{"validation_url_fragment", "Must have no fragment (#…)."}
	case parsed.Hostname() == "":
		return nil, &problem{"validation_url_host", "Must name a server, such as https://ntfy.example.org."}
	case !rules.query && (parsed.RawQuery != "" || parsed.ForceQuery):
		return nil, &problem{"validation_url_query", "The server's address has no query."}
	}
	if port := parsed.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || !allowedPort(number) {
			return nil, &problem{"validation_url_port", "The port must be 80, 443 or from 1024 to 65535."}
		}
	}
	parsed.Host = strings.ToLower(parsed.Host)
	host := parsed.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		if refused := refuse(ip, allowPrivate, network.AllowLoopback); refused != nil {
			return nil, &problem{"validation_address_refused", refusedSentence(refused, host)}
		}
		return parsed, nil
	}
	if len(host) > 253 || !hostPattern.MatchString(host) || numericLabel.MatchString(host) {
		return nil, &problem{"validation_url_host", "Must name a server by a host name or an IP address."}
	}
	return parsed, nil
}

// lookUp resolves a URL's host name once, for an early, clear answer when it
// resolves to an address the channel may not reach. A name that does not
// resolve, now, is no problem: the send says so, and the check at dial time
// is the one that counts.
func lookUp(ctx context.Context, target *url.URL, allowPrivate bool, network Network) *problem {
	host := target.Hostname()
	if _, err := netip.ParseAddr(host); err == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	resolver := network.resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	addresses, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil
	}
	for _, address := range addresses {
		if refused := refuse(address, allowPrivate, network.AllowLoopback); refused != nil {
			return &problem{"validation_address_refused", refusedSentence(refused, host)}
		}
	}
	return nil
}

// base is a server's URL as the channel adds its own path to it: without the
// path's final slash.
func base(target *url.URL) string {
	return target.Scheme + "://" + target.Host + strings.TrimRight(target.EscapedPath(), "/")
}

// origin is a URL's scheme and host, with its port: a channel's summary,
// which holds no path, query, topic nor token.
func origin(target *url.URL) string {
	return target.Scheme + "://" + target.Host
}

// decodeConfig reads a configuration strictly: an object of the kind's
// fields and nothing else.
func decodeConfig(config []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(config))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if decoder.More() {
		return errors.New("more than one value")
	}
	return nil
}

// checkSecret checks a token, password or secret: at most 256 characters,
// none of them whitespace or control characters.
func checkSecret(value string) *problem {
	switch {
	case len(value) > maxToken:
		return &problem{"validation_too_long", "Must be at most 256 characters."}
	case strings.ContainsFunc(value, func(r rune) bool { return r <= ' ' || r == 0x7f }):
		return &problem{"validation_whitespace", "Must hold no spaces nor line breaks."}
	}
	return nil
}

// checkPassword checks a password, which Basic encodes: at most 256
// characters, spaces allowed, no control characters.
func checkPassword(value string) *problem {
	switch {
	case len(value) > maxToken:
		return &problem{"validation_too_long", "Must be at most 256 characters."}
	case strings.ContainsFunc(value, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return &problem{"validation_line_break", "Must hold no line breaks."}
	}
	return nil
}

// validated is a configuration checked: normalised, to be sealed, with its
// summary and the problems of its fields.
type validated struct {
	config  any
	summary string
	errs    validation.Errors
}

func (v *validated) set(field string, p *problem) {
	if p != nil {
		if _, taken := v.errs[field]; !taken {
			v.errs[field] = p.err()
		}
	}
}

func validateEmail(raw []byte) *validated {
	var config EmailConfig
	result := &validated{errs: validation.Errors{}}
	if err := decodeConfig(raw, &config); err != nil {
		result.set("config", &problem{"validation_invalid_config", "Must be an object of the e-mail channel's fields."})
		return result
	}
	if len(config.To) == 0 {
		result.set("to", &problem{"validation_required", "Add at least one address."})
	}
	if len(config.To) > maxRecipients {
		result.set("to", &problem{"validation_too_many", "At most 10 addresses."})
	}
	seen := map[string]bool{}
	var to, summary []string
	for _, entry := range config.To {
		entry = strings.TrimSpace(entry)
		if strings.ContainsAny(entry, "\r\n") || len(entry) > 320 {
			result.set("to", &problem{"validation_invalid_email", "Each must be an e-mail address, such as admin@example.org."})
			continue
		}
		address, err := mail.ParseAddress(entry)
		if err != nil {
			result.set("to", &problem{"validation_invalid_email", "Each must be an e-mail address, such as admin@example.org."})
			continue
		}
		key := strings.ToLower(address.Address)
		if seen[key] {
			continue
		}
		seen[key] = true
		if address.Name == "" {
			to = append(to, address.Address)
		} else {
			to = append(to, address.String())
		}
		summary = append(summary, address.Address)
	}
	result.config = EmailConfig{To: to}
	result.summary = truncate(strings.Join(summary, ", "), maxSummary)
	return result
}

func validateNtfy(ctx context.Context, raw []byte, allowPrivate bool, network Network, resolve bool) *validated {
	var config NtfyConfig
	result := &validated{errs: validation.Errors{}}
	if err := decodeConfig(raw, &config); err != nil {
		result.set("config", &problem{"validation_invalid_config", "Must be an object of the ntfy channel's fields."})
		return result
	}
	target, p := checkURL(config.URL, urlRules{}, allowPrivate, network)
	if p == nil && resolve {
		p = lookUp(ctx, target, allowPrivate, network)
	}
	result.set("url", p)
	config.Topic = strings.TrimSpace(config.Topic)
	if !topicPattern.MatchString(config.Topic) {
		result.set("topic", &problem{"validation_invalid_topic", "Must be 1 to 64 letters, digits, - or _."})
	}
	result.set("token", checkSecret(config.Token))
	result.set("password", checkPassword(config.Password))
	config.Username = strings.TrimSpace(config.Username)
	switch {
	case len(config.Username) > maxToken || strings.ContainsFunc(config.Username, func(r rune) bool { return r < ' ' || r == ':' || r == 0x7f }):
		result.set("username", &problem{"validation_invalid_username", "Must hold no colon nor line breaks, at most 256 characters."})
	case config.Token != "" && (config.Username != "" || config.Password != ""):
		result.set("token", &problem{"validation_token_or_password", "Use a token or a user and password, not both."})
	case config.Username != "" && config.Password == "":
		result.set("password", &problem{"validation_required", "The user needs its password."})
	case config.Username == "" && config.Password != "":
		result.set("username", &problem{"validation_required", "The password needs its user."})
	}
	if target != nil {
		config.URL = base(target)
		result.summary = origin(target)
	}
	result.config = config
	return result
}

func validateGotify(ctx context.Context, raw []byte, allowPrivate bool, network Network, resolve bool) *validated {
	var config GotifyConfig
	result := &validated{errs: validation.Errors{}}
	if err := decodeConfig(raw, &config); err != nil {
		result.set("config", &problem{"validation_invalid_config", "Must be an object of the Gotify channel's fields."})
		return result
	}
	target, p := checkURL(config.URL, urlRules{}, allowPrivate, network)
	if p == nil && resolve {
		p = lookUp(ctx, target, allowPrivate, network)
	}
	result.set("url", p)
	if config.Token == "" {
		result.set("token", &problem{"validation_required", "Cannot be blank."})
	}
	result.set("token", checkSecret(config.Token))
	if target != nil {
		config.URL = base(target)
		result.summary = origin(target)
	}
	result.config = config
	return result
}

func validateWebhook(ctx context.Context, raw []byte, allowPrivate bool, network Network, resolve bool) *validated {
	var config WebhookConfig
	result := &validated{errs: validation.Errors{}}
	if err := decodeConfig(raw, &config); err != nil {
		result.set("config", &problem{"validation_invalid_config", "Must be an object of the webhook channel's fields."})
		return result
	}
	target, p := checkURL(config.URL, urlRules{query: true}, allowPrivate, network)
	if p == nil && resolve {
		p = lookUp(ctx, target, allowPrivate, network)
	}
	result.set("url", p)
	if len(config.Secret) < minSecret {
		result.set("secret", &problem{"validation_secret_too_short", "Must be at least 16 characters."})
	}
	result.set("secret", checkSecret(config.Secret))
	if target != nil {
		config.URL = target.String()
		result.summary = origin(target)
	}
	result.config = config
	return result
}

// validateKind checks a configuration of kind, resolving its host name once
// when resolve is set.
func validateKind(ctx context.Context, kind Kind, raw []byte, allowPrivate bool, network Network, resolve bool) *validated {
	switch kind {
	case KindEmail:
		return validateEmail(raw)
	case KindNtfy:
		return validateNtfy(ctx, raw, allowPrivate, network, resolve)
	case KindGotify:
		return validateGotify(ctx, raw, allowPrivate, network, resolve)
	case KindWebhook:
		return validateWebhook(ctx, raw, allowPrivate, network, resolve)
	}
	return &validated{errs: validation.Errors{"kind": validation.NewError("validation_unknown_kind", "There is no such kind of channel.")}}
}
