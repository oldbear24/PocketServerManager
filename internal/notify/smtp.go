package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// E-mail goes through the panel's own relay (settings.smtp_*), spoken here
// on net/smtp: PocketBase's mailer has no timeout, and a relay that hangs
// would hold a dispatcher's pass. The relay is the admin's, as PHP sites
// use it too, so it is not guarded as the HTTP channels are and may be on
// this machine.

var (
	// smtpDialTimeout bounds the connection to the relay.
	smtpDialTimeout = 10 * time.Second
	// smtpTimeout bounds the whole conversation, the dial included, unless
	// the send's context ends sooner.
	smtpTimeout = 30 * time.Second
)

// sendEmail sends a message to an e-mail channel's recipients through the
// relay: implicit TLS ("tls"), STARTTLS that the server must offer
// ("starttls"), or plain ("off"), over which the relay's password is sent
// only to a loopback host.
func sendEmail(ctx context.Context, channel Channel, message Message, network Network) *Failure {
	config, failure := checkedConfig[EmailConfig](validateEmail(channel.Config))
	if failure != nil {
		return failure
	}
	relay := channel.SMTP
	secrets := []string{relay.Password}
	from, err := mail.ParseAddress(relay.From)
	if relay.Host == "" || relay.From == "" || err != nil {
		return &Failure{Reason: "Outgoing mail is not set up in Settings.", Permanent: true}
	}
	mode := relay.TLS
	if mode == "" {
		mode = "starttls"
	}
	switch mode {
	case "tls", "starttls":
	case "off":
		if relay.User != "" && !loopbackHost(relay.Host) {
			return &Failure{Reason: "The relay's password would go unencrypted: set its TLS to starttls or tls.", Permanent: true}
		}
	default:
		return &Failure{Reason: "The relay's TLS setting is not known.", Permanent: true}
	}
	port := relay.Port
	if port <= 0 || port > 65535 {
		port = 587
	}
	recipients := make([]*mail.Address, 0, len(config.To))
	for _, entry := range config.To {
		address, err := mail.ParseAddress(entry)
		if err != nil {
			return &Failure{Reason: "The channel's recipients are not valid.", Permanent: true}
		}
		recipients = append(recipients, address)
	}

	deadline := time.Now().Add(smtpTimeout)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	dialer := &net.Dialer{Timeout: smtpDialTimeout}
	raw, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(relay.Host, strconv.Itoa(port)))
	if err != nil {
		return failureOf(ctx, err, relay.Host, secrets)
	}
	defer func() { _ = raw.Close() }()
	// the deadline holds the conversation; the context's end, such as the
	// panel's stop, ends it at once
	_ = raw.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = raw.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	tlsConfig := &tls.Config{ServerName: relay.Host, MinVersion: tls.VersionTLS12, RootCAs: network.roots}
	conn := raw
	if mode == "tls" {
		secure := tls.Client(raw, tlsConfig)
		if err := secure.HandshakeContext(ctx); err != nil {
			return failureOf(ctx, err, relay.Host, secrets)
		}
		conn = secure
	}
	step := func(what string, err error) *Failure { return smtpFailure(ctx, what, err, relay.Host, secrets) }
	client, err := smtp.NewClient(conn, relay.Host)
	if err != nil {
		return step("connection", err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Hello(helloName()); err != nil {
		return step("connection", err)
	}
	if mode == "starttls" {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return &Failure{Reason: "The SMTP server does not offer STARTTLS, which the relay's settings require.", Permanent: true}
		}
		if err := client.StartTLS(tlsConfig); err != nil {
			return step("connection", err)
		}
	}
	if relay.User != "" {
		auth, failure := pickAuth(client, relay)
		if failure != nil {
			return failure
		}
		if err := client.Auth(auth); err != nil {
			return step("login", err)
		}
	}
	if err := client.Mail(from.Address); err != nil {
		return step("message", err)
	}
	for _, recipient := range recipients {
		if err := client.Rcpt(recipient.Address); err != nil {
			return step("message", err)
		}
	}
	writer, err := client.Data()
	if err != nil {
		return step("message", err)
	}
	if _, err := writer.Write(mailText(channel, message, from, recipients)); err != nil {
		return step("message", err)
	}
	if err := writer.Close(); err != nil {
		return step("message", err)
	}
	// the relay took the message: what QUIT answers changes nothing
	_ = client.Quit()
	return nil
}

// loopbackHost tells whether a relay's host is this machine, as a literal
// address or localhost.
func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	address, err := netip.ParseAddr(host)
	return err == nil && address.Unmap().IsLoopback()
}

// helloName is the name EHLO gives: the machine's, if it is one a relay
// takes.
func helloName() string {
	name, err := os.Hostname()
	if err != nil || !hostPattern.MatchString(strings.ToLower(name)) || len(name) > 253 {
		return "localhost"
	}
	return name
}

// pickAuth picks how to log in to the relay: PLAIN, or LOGIN, which some
// relays offer alone.
func pickAuth(client *smtp.Client, relay SMTP) (smtp.Auth, *Failure) {
	ok, mechanisms := client.Extension("AUTH")
	if !ok {
		return nil, &Failure{Reason: "The SMTP server offers no login, yet the relay has a user.", Permanent: true}
	}
	offered := strings.Fields(strings.ToUpper(mechanisms))
	for _, mechanism := range offered {
		if mechanism == "PLAIN" {
			return &plainAuth{user: relay.User, password: relay.Password}, nil
		}
	}
	for _, mechanism := range offered {
		if mechanism == "LOGIN" {
			return &loginAuth{user: relay.User, password: relay.Password}, nil
		}
	}
	return nil, &Failure{Reason: "The SMTP server offers no login that PocketCloud speaks (PLAIN or LOGIN).", Permanent: true}
}

// plainAuth is AUTH PLAIN. net/smtp's own refuses a connection without TLS
// to any host but a few names; sendEmail has decided that already.
type plainAuth struct{ user, password string }

func (a *plainAuth) Start(*smtp.ServerInfo) (string, []byte, error) {
	return "PLAIN", []byte("\x00" + a.user + "\x00" + a.password), nil
}

func (a *plainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("unexpected server challenge")
	}
	return nil, nil
}

// loginAuth is AUTH LOGIN: the user, then the password, each asked for.
type loginAuth struct{ user, password string }

func (a *loginAuth) Start(*smtp.ServerInfo) (string, []byte, error) {
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(challenge []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	if bytes.Contains(bytes.ToLower(challenge), []byte("pass")) {
		return []byte(a.password), nil
	}
	return []byte(a.user), nil
}

// smtpFailure classifies an error of the SMTP conversation: what the server
// answered with a 4xx is tried again, with a 5xx it fails for good; an
// error of the network as an HTTP channel's.
func smtpFailure(ctx context.Context, step string, err error, host string, secrets []string) *Failure {
	var reply *textproto.Error
	if !errors.As(err, &reply) {
		return failureOf(ctx, err, host, secrets)
	}
	said := serverText(strconv.Itoa(reply.Code)+" "+reply.Msg, secrets)
	permanent := reply.Code >= 500
	var reason string
	switch {
	case step == "login" && permanent:
		reason = "The SMTP server refused the login: " + said
	case step == "login":
		reason = "The SMTP server could not take the login now: " + said
	case step == "connection" && permanent:
		reason = "The SMTP server refused the connection: " + said
	case permanent:
		reason = "The SMTP server refused the message: " + said
	default:
		reason = "The SMTP server deferred the message: " + said
	}
	return &Failure{Reason: redactReason(reason, secrets), Permanent: permanent}
}

// messageIDPart is what a Message-ID's local part may hold as it is.
var messageIDPart = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// messageID is a delivery's Message-ID: <delivery id@pocketcloud>.
func messageID(delivery string) string {
	if !messageIDPart.MatchString(delivery) {
		delivery = "invalid"
	}
	return "<" + delivery + "@pocketcloud>"
}

// mailText is the message as the relay gets it: text/plain in UTF-8,
// quoted-printable, the subject Q-encoded, its Message-ID the delivery's
// and, for a message of a thread such as the end of an alert, In-Reply-To
// and References the opened one's; Auto-Submitted, so that no vacation
// reply answers it.
func mailText(channel Channel, message Message, from *mail.Address, recipients []*mail.Address) []byte {
	var text bytes.Buffer
	header := func(name, value string) { text.WriteString(name + ": " + value + "\r\n") }
	to := make([]string, len(recipients))
	for i, recipient := range recipients {
		to[i] = recipient.String()
	}
	header("From", from.String())
	header("To", strings.Join(to, ", "))
	header("Subject", mime.QEncoding.Encode("utf-8", title(message)))
	header("Date", message.SentAt.Format(time.RFC1123Z))
	header("Message-ID", messageID(deliveryID(message)))
	if message.Thread != "" && message.Thread != message.Delivery {
		header("In-Reply-To", messageID(message.Thread))
		header("References", messageID(message.Thread))
	}
	header("Auto-Submitted", "auto-generated")
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	text.WriteString("\r\n")
	encoder := quotedprintable.NewWriter(&text)
	_, _ = encoder.Write([]byte(body(channel, message)))
	_ = encoder.Close()
	return text.Bytes()
}
