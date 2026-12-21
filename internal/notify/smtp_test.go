package notify

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// smtpMail is a message the test's server took.
type smtpMail struct {
	from string
	to   []string
	data string
	tls  bool
}

// smtpLogin is a login the test's server saw.
type smtpLogin struct {
	mechanism, user, password string
	tls                       bool
}

// smtpServer is an SMTP server of the test's own, on 127.0.0.1.
type smtpServer struct {
	addr string
	// cert is its certificate, for 127.0.0.1.
	cert tls.Certificate
	// startTLS offers STARTTLS; implicit speaks TLS from the start.
	startTLS, implicit bool
	// auth is the AUTH mechanisms it offers; empty offers none.
	auth string
	// hang greets nobody.
	hang bool
	// mailReply refuses MAIL FROM with it.
	mailReply string

	mu       sync.Mutex
	mails    []smtpMail
	logins   []smtpLogin
	commands []string
}

// testCertificate is httptest's certificate, for 127.0.0.1, and the roots
// that trust it.
func testCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	return server.TLS.Certificates[0], roots
}

// start listens, and serves every connection until the test ends.
func (s *smtpServer) start(t *testing.T) *smtpServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var conns sync.WaitGroup
	t.Cleanup(func() {
		close(done)
		_ = listener.Close()
		conns.Wait()
	})
	s.addr = listener.Addr().String()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			go func() {
				defer conns.Done()
				defer func() { _ = conn.Close() }()
				go func() { <-done; _ = conn.Close() }()
				s.serve(conn)
			}()
		}
	}()
	return s
}

func (s *smtpServer) port(t *testing.T) int {
	t.Helper()
	_, port, _ := net.SplitHostPort(s.addr)
	number, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	return number
}

func (s *smtpServer) serve(conn net.Conn) {
	if s.hang {
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	secure := s.implicit
	if s.implicit {
		conn = tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{s.cert}, MinVersion: tls.VersionTLS12})
	}
	text := textproto.NewConn(conn)
	reply := func(line string) { _ = text.PrintfLine("%s", line) }
	reply("220 test.example ESMTP")
	var current smtpMail
	for {
		line, err := text.ReadLine()
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			reply("500 empty")
			continue
		}
		verb := strings.ToUpper(fields[0])
		s.mu.Lock()
		s.commands = append(s.commands, verb)
		s.mu.Unlock()
		switch verb {
		case "EHLO":
			lines := []string{"test.example"}
			if s.startTLS && !secure {
				lines = append(lines, "STARTTLS")
			}
			if s.auth != "" {
				lines = append(lines, "AUTH "+s.auth)
			}
			lines = append(lines, "8BITMIME")
			for i, l := range lines {
				separator := "-"
				if i == len(lines)-1 {
					separator = " "
				}
				reply("250" + separator + l)
			}
		case "STARTTLS":
			reply("220 go ahead")
			secured := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{s.cert}, MinVersion: tls.VersionTLS12})
			if err := secured.Handshake(); err != nil {
				return
			}
			conn, secure = secured, true
			text = textproto.NewConn(conn)
		case "AUTH":
			login := smtpLogin{mechanism: strings.ToUpper(fields[1]), tls: secure}
			switch login.mechanism {
			case "PLAIN":
				decoded, _ := base64.StdEncoding.DecodeString(fields[len(fields)-1])
				parts := strings.Split(string(decoded), "\x00")
				if len(parts) == 3 {
					login.user, login.password = parts[1], parts[2]
				}
			case "LOGIN":
				reply("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				user, _ := text.ReadLine()
				reply("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				password, _ := text.ReadLine()
				decodedUser, _ := base64.StdEncoding.DecodeString(user)
				decodedPassword, _ := base64.StdEncoding.DecodeString(password)
				login.user, login.password = string(decodedUser), string(decodedPassword)
			}
			s.mu.Lock()
			s.logins = append(s.logins, login)
			s.mu.Unlock()
			reply("235 2.7.0 accepted")
		case "MAIL":
			if s.mailReply != "" {
				reply(s.mailReply)
				continue
			}
			current = smtpMail{from: angled(line), tls: secure}
			reply("250 2.1.0 ok")
		case "RCPT":
			current.to = append(current.to, angled(line))
			reply("250 2.1.5 ok")
		case "DATA":
			reply("354 go ahead")
			data, err := text.ReadDotBytes()
			if err != nil {
				return
			}
			current.data = string(data)
			s.mu.Lock()
			s.mails = append(s.mails, current)
			s.mu.Unlock()
			reply("250 2.0.0 queued")
		case "QUIT":
			reply("221 bye")
			return
		case "RSET", "NOOP", "HELO":
			reply("250 ok")
		default:
			reply("502 not here")
		}
	}
}

// angled is the address in a command's angle brackets.
func angled(line string) string {
	start, end := strings.Index(line, "<"), strings.Index(line, ">")
	if start < 0 || end < start {
		return ""
	}
	return line[start+1 : end]
}

func (s *smtpServer) took() ([]smtpMail, []smtpLogin, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]smtpMail(nil), s.mails...), append([]smtpLogin(nil), s.logins...), append([]string(nil), s.commands...)
}

// emailChannel is an e-mail channel through the relay at server.
func emailChannel(t *testing.T, server *smtpServer, mode, user, password string) Channel {
	t.Helper()
	return Channel{
		ID: "chmail", Name: "Admins", Kind: KindEmail, QuietTZ: "Europe/Prague",
		Config: configJSON(t, EmailConfig{To: []string{"admin@example.org", "Ops <ops@example.org>"}}),
		SMTP:   SMTP{Host: "127.0.0.1", Port: server.port(t), TLS: mode, User: user, Password: password, From: "PocketCloud <pc@example.org>"},
	}
}

// readMail parses a message the server took, its body decoded.
func readMail(t *testing.T, data string) (mail.Header, string) {
	t.Helper()
	message, err := mail.ReadMessage(strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(quotedprintable.NewReader(message.Body))
	if err != nil {
		t.Fatal(err)
	}
	return message.Header, string(text)
}

// TestEmailGoesThroughStartTLS: STARTTLS, then the login, then the message
// to every recipient: text/plain, its subject the title, its Message-ID the
// delivery's, Auto-Submitted.
func TestEmailGoesThroughStartTLS(t *testing.T) {
	cert, roots := testCertificate(t)
	server := (&smtpServer{cert: cert, startTLS: true, auth: "PLAIN LOGIN"}).start(t)
	alert := sampleAlert()
	alert.Message = "Disk /srv je plný na 91 %"
	if err := Send(context.Background(), emailChannel(t, server, "starttls", "panel", "pw-marker-1"), opened(alert), Network{roots: roots}); err != nil {
		t.Fatal(err)
	}
	mails, logins, _ := server.took()
	if len(logins) != 1 || logins[0] != (smtpLogin{mechanism: "PLAIN", user: "panel", password: "pw-marker-1", tls: true}) {
		t.Errorf("logins %+v", logins)
	}
	if len(mails) != 1 {
		t.Fatalf("%d mails", len(mails))
	}
	got := mails[0]
	if !got.tls || got.from != "pc@example.org" || strings.Join(got.to, ",") != "admin@example.org,ops@example.org" {
		t.Errorf("%+v", got)
	}
	header, text := readMail(t, got.data)
	subject, err := new(mime.WordDecoder).DecodeHeader(header.Get("Subject"))
	if err != nil || subject != "[PocketCloud] Warning: Disk /srv je plný na 91 %" {
		t.Errorf("subject %q %v", subject, err)
	}
	for name, want := range map[string]string{
		"From":                      `"PocketCloud" <pc@example.org>`,
		"To":                        `<admin@example.org>, "Ops" <ops@example.org>`,
		"Message-Id":                "<dlvr00000000001@pocketcloud>",
		"Auto-Submitted":            "auto-generated",
		"Content-Type":              "text/plain; charset=utf-8",
		"Content-Transfer-Encoding": "quoted-printable",
		"In-Reply-To":               "",
		"Date":                      "Mon, 21 Dec 2026 10:28:30 +0000",
	} {
		if value := header.Get(name); value != want {
			t.Errorf("%s: %q, want %q", name, value, want)
		}
	}
	want := "Disk /srv je plný na 91 %\n\nServer: vps-wedos\nSince: 2026-12-21 08:14 UTC (2026-12-21 09:14 Europe/Prague)\n\nhttps://panel.example.org/alerts\n"
	if text = strings.ReplaceAll(text, "\r\n", "\n"); text != want {
		t.Errorf("the body is %q, not %q", text, want)
	}
}

// TestAResolvedMailAnswersTheOpenedOne: In-Reply-To and References are the
// opened delivery's Message-ID, so that mail programs thread them.
func TestAResolvedMailAnswersTheOpenedOne(t *testing.T) {
	cert, roots := testCertificate(t)
	server := (&smtpServer{cert: cert, implicit: true}).start(t)
	message := Message{Event: EventResolved, Delivery: "dlvr00000000002", Thread: "dlvr00000000001", SentAt: sentAt, Alert: sampleAlert()}
	if err := Send(context.Background(), emailChannel(t, server, "tls", "", ""), message, Network{roots: roots}); err != nil {
		t.Fatal(err)
	}
	mails, _, _ := server.took()
	if len(mails) != 1 || !mails[0].tls {
		t.Fatalf("%+v", mails)
	}
	header, _ := readMail(t, mails[0].data)
	if header.Get("Message-Id") != "<dlvr00000000002@pocketcloud>" || header.Get("In-Reply-To") != "<dlvr00000000001@pocketcloud>" ||
		header.Get("References") != "<dlvr00000000001@pocketcloud>" {
		t.Errorf("%v", header)
	}
}

// TestStartTLSThatIsNotOfferedFails: starttls requires it; the password
// never goes in the clear, and no message either.
func TestStartTLSThatIsNotOfferedFails(t *testing.T) {
	cert, roots := testCertificate(t)
	server := (&smtpServer{cert: cert, auth: "PLAIN LOGIN"}).start(t)
	failure := mustFail(t, Send(context.Background(), emailChannel(t, server, "starttls", "panel", "pw-marker-2"), opened(sampleAlert()), Network{roots: roots}))
	if !failure.Permanent || failure.Reason != "The SMTP server does not offer STARTTLS, which the relay's settings require." {
		t.Errorf("%+v", failure)
	}
	mails, logins, commands := server.took()
	if len(mails) != 0 || len(logins) != 0 || strings.Contains(strings.Join(commands, " "), "MAIL") {
		t.Errorf("mails %v, logins %v, commands %v", mails, logins, commands)
	}
}

// TestACertificateThatIsNotTrustedFails: the system's roots, which do not
// trust the test's server; nothing is sent after the handshake fails.
func TestACertificateThatIsNotTrustedFails(t *testing.T) {
	cert, _ := testCertificate(t)
	server := (&smtpServer{cert: cert, startTLS: true, auth: "PLAIN"}).start(t)
	failure := mustFail(t, Send(context.Background(), emailChannel(t, server, "starttls", "panel", "pw-marker-3"), opened(sampleAlert()), Network{}))
	if failure.Permanent || failure.Reason != "The TLS handshake failed: the certificate is signed by an unknown authority." {
		t.Errorf("%+v", failure)
	}
	if _, logins, _ := server.took(); len(logins) != 0 {
		t.Errorf("logins %+v", logins)
	}
}

// TestPlainSMTP: off is plain; a login over it only to a loopback host,
// and to any other the send fails before it dials.
func TestPlainSMTP(t *testing.T) {
	server := (&smtpServer{auth: "LOGIN"}).start(t)
	if err := Send(context.Background(), emailChannel(t, server, "off", "", ""), opened(sampleAlert()), Network{}); err != nil {
		t.Fatal(err)
	}
	if err := Send(context.Background(), emailChannel(t, server, "off", "panel", "pw-marker-4"), opened(sampleAlert()), Network{}); err != nil {
		t.Fatal(err)
	}
	mails, logins, _ := server.took()
	if len(mails) != 2 || mails[0].tls || len(logins) != 1 || logins[0] != (smtpLogin{mechanism: "LOGIN", user: "panel", password: "pw-marker-4"}) {
		t.Errorf("mails %+v, logins %+v", mails, logins)
	}

	channel := emailChannel(t, server, "off", "panel", "pw-marker-4")
	channel.SMTP.Host = "192.0.2.1"
	start := time.Now()
	failure := mustFail(t, Send(context.Background(), channel, opened(sampleAlert()), Network{}))
	if !failure.Permanent || !strings.HasPrefix(failure.Reason, "The relay's password would go unencrypted") || time.Since(start) > time.Second {
		t.Errorf("%+v after %v", failure, time.Since(start))
	}
}

// TestAHungServerTimesOut: a server that never greets holds the send as
// long as its context, or the conversation's own deadline; a cancelled
// context ends it at once, as the panel stops.
func TestAHungServerTimesOut(t *testing.T) {
	server := (&smtpServer{hang: true}).start(t)
	channel := emailChannel(t, server, "off", "", "")

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	failure := mustFail(t, Send(ctx, channel, opened(sampleAlert()), Network{}))
	if failure.Permanent || failure.Reason != "The connection timed out." || time.Since(start) > 5*time.Second {
		t.Errorf("%+v after %v", failure, time.Since(start))
	}

	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start = time.Now()
	failure = mustFail(t, Send(ctx, channel, opened(sampleAlert()), Network{}))
	if failure.Reason != "The send was cancelled." || time.Since(start) > 5*time.Second {
		t.Errorf("cancelled: %+v after %v", failure, time.Since(start))
	}

	saved := smtpTimeout
	smtpTimeout = 300 * time.Millisecond
	defer func() { smtpTimeout = saved }()
	start = time.Now()
	failure = mustFail(t, Send(context.Background(), channel, opened(sampleAlert()), Network{}))
	if failure.Permanent || failure.Reason != "The connection timed out." || time.Since(start) > 5*time.Second {
		t.Errorf("without a deadline of the context: %+v after %v", failure, time.Since(start))
	}
}

// TestTheRelaysRefusalsAreClassified: a 5xx fails for good, a 4xx is tried
// again; a relay that is not set up fails for good.
func TestTheRelaysRefusalsAreClassified(t *testing.T) {
	for reply, permanent := range map[string]bool{
		"550 5.7.1 relaying denied": true,
		"451 4.7.1 greylisted":      false,
	} {
		server := (&smtpServer{mailReply: reply}).start(t)
		failure := mustFail(t, Send(context.Background(), emailChannel(t, server, "off", "", ""), opened(sampleAlert()), Network{}))
		want := "The SMTP server refused the message: " + reply
		if !permanent {
			want = "The SMTP server deferred the message: " + reply
		}
		if failure.Permanent != permanent || failure.Reason != want {
			t.Errorf("%s: %+v", reply, failure)
		}
	}

	server := (&smtpServer{}).start(t)
	channel := emailChannel(t, server, "off", "", "")
	channel.SMTP.Host = ""
	if failure := mustFail(t, Send(context.Background(), channel, opened(sampleAlert()), Network{})); !failure.Permanent || failure.Reason != "Outgoing mail is not set up in Settings." {
		t.Errorf("no relay: %+v", failure)
	}
	channel = emailChannel(t, server, "off", "panel", "x")
	if failure := mustFail(t, Send(context.Background(), channel, opened(sampleAlert()), Network{})); !failure.Permanent || !strings.Contains(failure.Reason, "offers no login") {
		t.Errorf("a user, no AUTH: %+v", failure)
	}
}

// TestAnSMTPReplyIsRedacted: a server that repeats the password back has it
// cut out of the reason.
func TestAnSMTPReplyIsRedacted(t *testing.T) {
	failure := smtpFailure(context.Background(), "login", &textproto.Error{Code: 535, Msg: "5.7.8 password hunter2-marker is wrong"}, "smtp.example.org", []string{"hunter2-marker"})
	if !failure.Permanent || failure.Reason != "The SMTP server refused the login: 535 5.7.8 password … is wrong" {
		t.Errorf("%+v", failure)
	}
	failure = smtpFailure(context.Background(), "message", &textproto.Error{Code: 451, Msg: "4.3.0 try later"}, "smtp.example.org", nil)
	if failure.Permanent || failure.Reason != "The SMTP server deferred the message: 451 4.3.0 try later" {
		t.Errorf("%+v", failure)
	}
}
