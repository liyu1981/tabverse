package accounts

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/liyu1981/tabverse/server/internal/config"
)

// fakeSMTP is a one-connection SMTP server that offers STARTTLS the way Gmail
// does on port 587, and records whether the login arrived over TLS.
type fakeSMTP struct {
	ln          net.Listener
	cert        tls.Certificate
	authOverTLS chan bool
}

func newFakeSMTP(t *testing.T) (*fakeSMTP, *x509.CertPool) {
	t.Helper()
	// httptest's built-in certificate is valid for 127.0.0.1; borrow it.
	ts := httptest.NewTLSServer(nil)
	t.Cleanup(ts.Close)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	f := &fakeSMTP{ln: ln, cert: ts.TLS.Certificates[0], authOverTLS: make(chan bool, 1)}
	roots := x509.NewCertPool()
	roots.AddCert(ts.Certificate())
	go f.serve()
	return f, roots
}

func (f *fakeSMTP) serve() {
	conn, err := f.ln.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	var c net.Conn = conn
	r := bufio.NewReader(c)
	say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
	say("220 fake ready")
	secure := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"):
			if secure {
				say("250-fake\r\n250 AUTH PLAIN")
			} else {
				say("250-fake\r\n250 STARTTLS")
			}
		case cmd == "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{f.cert}})
			if tc.Handshake() != nil {
				return
			}
			c, r, secure = tc, bufio.NewReader(tc), true
			say = func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
		case strings.HasPrefix(cmd, "AUTH"):
			f.authOverTLS <- secure
			if !secure {
				say("530 must issue STARTTLS first")
				continue
			}
			say("235 ok")
		case strings.HasPrefix(cmd, "MAIL"), strings.HasPrefix(cmd, "RCPT"):
			say("250 ok")
		case cmd == "DATA":
			say("354 go")
			for {
				l, err := r.ReadString('\n')
				if err != nil || l == ".\r\n" {
					break
				}
			}
			say("250 queued")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

// Gmail (and most providers on 587) only accept a login after STARTTLS. The
// sender must upgrade the connection when the server offers it, verifying the
// server's certificate against the SMTP host name.
func TestSenderUpgradesSMTPWithSTARTTLS(t *testing.T) {
	f, roots := newFakeSMTP(t)
	old := smtpRootCAs
	smtpRootCAs = roots
	t.Cleanup(func() { smtpRootCAs = old })

	host, port, _ := net.SplitHostPort(f.ln.Addr().String())
	p, _ := strconv.Atoi(port)
	cfg := config.Config{SMTPHost: host, SMTPPort: p, SMTPUser: "me@example.com", SMTPPass: "pw", SMTPFrom: "me@example.com"}
	m := newSender(cfg, nil, "http://127.0.0.1:8223")
	if err := m.SendInvite("you@example.com", "subject", "body"); err != nil {
		t.Fatalf("send: %v", err)
	}
	select {
	case secure := <-f.authOverTLS:
		if !secure {
			t.Fatal("login was sent before STARTTLS")
		}
	default:
		t.Fatal("server never saw a login")
	}
}
