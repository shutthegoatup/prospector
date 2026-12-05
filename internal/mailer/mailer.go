package mailer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/shutthegoatup/prospector/internal/cleantext"

	"github.com/shutthegoatup/prospector/internal/say"
)

// Server is an SMTP submission service and the address mail leaves from. Every
// provider worth using offers SMTP, so it is the one transport.
type Server struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
}

type Message struct {
	To, Subject, Body string
	// ReplyTo is where an answer should go when that isn't the sender; empty for none.
	ReplyTo string
	// FromName replaces the name the server's From address carries, keeping its address:
	// mail this server sends on someone's behalf says whose it is. Empty keeps the server's.
	FromName string
	// Unsubscribe is the link that stops marketing mail to this address, for mail providers'
	// one-click button; empty for mail that isn't marketing.
	Unsubscribe string
}

// SendFunc is how mail leaves; tests put a recorder in its place.
type SendFunc func(ctx context.Context, via Server, m Message) error

const SendLimit = 30 * time.Second

// mailPorts are the only ones a server anywhere but this machine may be reached on,
// so a mail setting can't be pointed at some other service beside the app.
var mailPorts = map[int]bool{25: true, 465: true, 587: true, 2525: true}

func Loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (m Server) Check() error {
	if strings.TrimSpace(m.Host) == "" || strings.ContainsAny(m.Host, " /@\r\n") {
		return say.Errorf("%q isn't a mail server's name", m.Host)
	}
	if m.Port < 1 || m.Port > 65535 || (!Loopback(m.Host) && !mailPorts[m.Port]) {
		return say.Errorf("mail servers listen on 587, 465, 2525 or 25, not %d", m.Port)
	}
	if strings.ContainsAny(m.From, "\r\n") {
		return say.New("the From address can't span lines")
	}
	if _, err := mail.ParseAddress(m.From); err != nil {
		return say.Errorf("the From address should look like Name <name@example.com>, not %q", m.From)
	}
	return nil
}

// FromEnv reads the app's own server: SMTP_ADDR with MAIL_FROM, or neither.
func FromEnv(env func(string) string) (*Server, error) {
	addr, from := strings.TrimSpace(env("SMTP_ADDR")), strings.TrimSpace(env("MAIL_FROM"))
	if addr == "" && from == "" {
		return nil, nil
	}
	if addr == "" || from == "" {
		return nil, errors.New("SMTP_ADDR and MAIL_FROM go together: set both, or neither")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("SMTP_ADDR should look like smtp.example.com:587, not %q", addr)
	}
	n, _ := strconv.Atoi(port)
	m := &Server{Host: host, Port: n, Username: env("SMTP_USERNAME"), Password: env("SMTP_PASSWORD"), From: from}
	return m, m.Check()
}

var (
	// ErrUnsent is a failure before the message was handed over: it certainly didn't go,
	// and can be tried again.
	ErrUnsent = say.New("not sent")
	// ErrRefusedRecipient is the server refusing the one address: nothing went, and
	// trying again won't change that.
	ErrRefusedRecipient = say.New("the mail server refused the address")
)

func unsent(err error) error { return fmt.Errorf("%w: %w", ErrUnsent, err) }

// Send never sends a password or a message in the clear, except to this machine:
// net/smtp's own SendMail only uses TLS when offered, and waits forever. A failure
// before the message is handed over wraps ErrUnsent, or ErrRefusedRecipient; any other
// leaves it unknown whether the mail went.
func Send(ctx context.Context, via Server, m Message) error {
	if err := via.Check(); err != nil {
		return unsent(err)
	}
	from, _ := mail.ParseAddress(via.From)
	if name := cleantext.OneLine(m.FromName); name != "" {
		from = &mail.Address{Name: name, Address: from.Address}
	}
	to, err := mail.ParseAddress(m.To)
	if err != nil || strings.ContainsAny(m.To, "\r\n") {
		return fmt.Errorf("%w: %q isn't an email address", ErrRefusedRecipient, m.To)
	}
	ctx, cancel := context.WithTimeout(ctx, SendLimit)
	defer cancel()
	addr := net.JoinHostPort(via.Host, strconv.Itoa(via.Port))
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return unsent(fmt.Errorf("reach %s: %w", addr, err))
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	secure := &tls.Config{ServerName: via.Host, MinVersion: tls.VersionTLS12}
	return submit(conn, via, from, to, m, secure, !Loopback(via.Host))
}

// submit holds the conversation with a server already reached. Port 465 is TLS from
// the first byte; any other port must offer STARTTLS when needTLS.
func submit(conn net.Conn, via Server, from, to *mail.Address, m Message, secure *tls.Config, needTLS bool) error {
	addr := net.JoinHostPort(via.Host, strconv.Itoa(via.Port))
	if via.Port == 465 {
		conn = tls.Client(conn, secure)
	}
	c, err := smtp.NewClient(conn, via.Host)
	if err != nil {
		return unsent(fmt.Errorf("%s: %w", addr, err))
	}
	defer c.Close()
	// A server on this machine is spoken to in the clear even when it offers TLS: its
	// certificate is usually self-signed, and nothing leaves the machine.
	if via.Port != 465 && needTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return unsent(say.Errorf("%s doesn't offer TLS, so nothing was sent", addr))
		}
		if err := c.StartTLS(secure); err != nil {
			return unsent(fmt.Errorf("%s: %w", addr, err))
		}
	}
	if via.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", via.Username, via.Password, via.Host)); err != nil {
			return unsent(fmt.Errorf("%s refused the username and password: %w", addr, err))
		}
	}
	if err := c.Mail(from.Address); err != nil {
		return unsent(fmt.Errorf("%s refused mail from %s: %w", addr, from.Address, err))
	}
	if err := c.Rcpt(to.Address); err != nil {
		// Only a 5xx is the address refused for good. A 4xx is "not now" (a rate limit,
		// greylisting), and a line that dropped or timed out said nothing of the address:
		// either way nothing went, and it can be tried again.
		var reply *textproto.Error
		if errors.As(err, &reply) && reply.Code >= 500 {
			return fmt.Errorf("%w: %s refused mail to %s: %w", ErrRefusedRecipient, addr, to.Address, err)
		}
		return unsent(fmt.Errorf("%s didn't take mail to %s: %w", addr, to.Address, err))
	}
	// Refused before any of the message is written, it didn't go.
	w, err := c.Data()
	if err != nil {
		return unsent(err)
	}
	if _, err := w.Write(Compose(from, to, m, time.Now())); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// The server took the message when the data closed. A goodbye that fails after that
	// isn't a failed send, and calling it one would have the same mail sent twice.
	c.Quit()
	return nil
}

func Compose(from, to *mail.Address, m Message, now time.Time) []byte {
	var b bytes.Buffer
	_, domain, _ := strings.Cut(from.Address, "@")
	subject := cleantext.OneLine(m.Subject)
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nSubject: %s\r\n", from.String(), to.String(), mime.QEncoding.Encode("utf-8", subject))
	// Parsed and written back out, so nothing in it can start a header of its own.
	if answer, err := mail.ParseAddress(m.ReplyTo); err == nil {
		fmt.Fprintf(&b, "Reply-To: %s\r\n", (&mail.Address{Address: answer.Address}).String())
	}
	// RFC 8058 one-click: only over HTTPS, and only a link we made, never one with room
	// in it to start a header of its own.
	if u, err := url.Parse(m.Unsubscribe); err == nil && u.Scheme == "https" && printableASCII(m.Unsubscribe) && !strings.ContainsAny(m.Unsubscribe, "<> ,") {
		fmt.Fprintf(&b, "List-Unsubscribe: <%s>\r\nList-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n", m.Unsubscribe)
	}
	fmt.Fprintf(&b, "Date: %s\r\nMessage-ID: <%s@%s>\r\n", now.Format(time.RFC1123Z), rand.Text(), domain)
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	body := quotedprintable.NewWriter(&b)
	body.Write([]byte(strings.ReplaceAll(strings.ReplaceAll(m.Body, "\r\n", "\n"), "\n", "\r\n")))
	body.Close()
	return b.Bytes()
}

// printableASCII is text a header can carry as it is: no control characters, nothing
// outside ASCII.
func printableASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}
