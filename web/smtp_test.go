package web_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/mail"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/griffdawg123/meal-planner/web"
)

func clearSMTPEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		web.SMTPHostEnv,
		web.SMTPPortEnv,
		web.SMTPFromEnv,
		web.SMTPUsernameEnv,
		web.SMTPPasswordEnv,
		web.SMTPPasswordFileEnv,
		web.SMTPTLSModeEnv,
	} {
		t.Setenv(key, "")
	}
}

func TestSMTPConfigFromEnv_Unconfigured(t *testing.T) {
	clearSMTPEnv(t)

	_, err := web.SMTPConfigFromEnv()
	if !errors.Is(err, web.ErrSMTPNotConfigured) {
		t.Fatalf("SMTPConfigFromEnv() err = %v, want %v", err, web.ErrSMTPNotConfigured)
	}
}

func TestSMTPConfigFromEnv_DefaultsAndDirectPassword(t *testing.T) {
	clearSMTPEnv(t)
	t.Setenv(web.SMTPHostEnv, "smtp.example.com")
	t.Setenv(web.SMTPFromEnv, "Meal Planner <noreply@example.com>")
	t.Setenv(web.SMTPUsernameEnv, "mailer")
	t.Setenv(web.SMTPPasswordEnv, "  secret-pass\n")

	cfg, err := web.SMTPConfigFromEnv()
	if err != nil {
		t.Fatalf("SMTPConfigFromEnv() err = %v", err)
	}
	if cfg.Host != "smtp.example.com" {
		t.Errorf("Host = %q, want smtp.example.com", cfg.Host)
	}
	if cfg.Port != web.DefaultSMTPPort {
		t.Errorf("Port = %d, want %d", cfg.Port, web.DefaultSMTPPort)
	}
	if cfg.From != "Meal Planner <noreply@example.com>" {
		t.Errorf("From = %q", cfg.From)
	}
	if cfg.Username != "mailer" {
		t.Errorf("Username = %q, want mailer", cfg.Username)
	}
	if cfg.Password != "secret-pass" {
		t.Errorf("Password = %q, want secret-pass", cfg.Password)
	}
	if cfg.TLSMode != web.SMTPTLSStartTLS {
		t.Errorf("TLSMode = %q, want %q", cfg.TLSMode, web.SMTPTLSStartTLS)
	}
}

func TestSMTPConfigFromEnv_PasswordFile(t *testing.T) {
	clearSMTPEnv(t)
	pwFile := filepath.Join(t.TempDir(), "smtp-password")
	if err := os.WriteFile(pwFile, []byte("file-secret-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv(web.SMTPHostEnv, "smtp.example.com")
	t.Setenv(web.SMTPPortEnv, "465")
	t.Setenv(web.SMTPFromEnv, "noreply@example.com")
	t.Setenv(web.SMTPUsernameEnv, "mailer")
	t.Setenv(web.SMTPPasswordFileEnv, pwFile)
	t.Setenv(web.SMTPTLSModeEnv, "tls")

	cfg, err := web.SMTPConfigFromEnv()
	if err != nil {
		t.Fatalf("SMTPConfigFromEnv() err = %v", err)
	}
	if cfg.Port != 465 {
		t.Errorf("Port = %d, want 465", cfg.Port)
	}
	if cfg.Password != "file-secret-123" {
		t.Errorf("Password = %q, want file-secret-123", cfg.Password)
	}
	if cfg.TLSMode != web.SMTPTLSImplicit {
		t.Errorf("TLSMode = %q, want %q", cfg.TLSMode, web.SMTPTLSImplicit)
	}
}

func TestSMTPConfigFromEnv_AmbiguousPassword(t *testing.T) {
	clearSMTPEnv(t)
	pwFile := filepath.Join(t.TempDir(), "smtp-password")
	if err := os.WriteFile(pwFile, []byte("file-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv(web.SMTPHostEnv, "smtp.example.com")
	t.Setenv(web.SMTPFromEnv, "noreply@example.com")
	t.Setenv(web.SMTPUsernameEnv, "mailer")
	t.Setenv(web.SMTPPasswordEnv, "env-secret")
	t.Setenv(web.SMTPPasswordFileEnv, pwFile)

	_, err := web.SMTPConfigFromEnv()
	if !errors.Is(err, web.ErrSMTPPasswordAmbiguous) {
		t.Fatalf("SMTPConfigFromEnv() err = %v, want %v", err, web.ErrSMTPPasswordAmbiguous)
	}
}

func TestSMTPConfigFromEnv_PasswordFileErrors(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		clearSMTPEnv(t)
		t.Setenv(web.SMTPHostEnv, "smtp.example.com")
		t.Setenv(web.SMTPFromEnv, "noreply@example.com")
		t.Setenv(web.SMTPUsernameEnv, "mailer")
		t.Setenv(web.SMTPPasswordFileEnv, filepath.Join(t.TempDir(), "does-not-exist"))

		if _, err := web.SMTPConfigFromEnv(); err == nil {
			t.Fatal("expected error for missing password file")
		}
	})

	t.Run("empty file", func(t *testing.T) {
		clearSMTPEnv(t)
		pwFile := filepath.Join(t.TempDir(), "empty")
		if err := os.WriteFile(pwFile, []byte("   \n\t "), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(web.SMTPHostEnv, "smtp.example.com")
		t.Setenv(web.SMTPFromEnv, "noreply@example.com")
		t.Setenv(web.SMTPUsernameEnv, "mailer")
		t.Setenv(web.SMTPPasswordFileEnv, pwFile)

		if _, err := web.SMTPConfigFromEnv(); err == nil {
			t.Fatal("expected error for empty password file")
		}
	})
}

func TestSMTPConfigFromEnv_ValidationErrors(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "from without host",
			env:  map[string]string{web.SMTPFromEnv: "noreply@example.com"},
		},
		{
			name: "host without from",
			env:  map[string]string{web.SMTPHostEnv: "smtp.example.com"},
		},
		{
			name: "invalid from",
			env: map[string]string{
				web.SMTPHostEnv: "smtp.example.com",
				web.SMTPFromEnv: "not-an-email",
			},
		},
		{
			name: "crlf in from",
			env: map[string]string{
				web.SMTPHostEnv: "smtp.example.com",
				web.SMTPFromEnv: "noreply@example.com\r\nBcc: evil@example.com",
			},
		},
		{
			name: "username without password",
			env: map[string]string{
				web.SMTPHostEnv:     "smtp.example.com",
				web.SMTPFromEnv:     "noreply@example.com",
				web.SMTPUsernameEnv: "mailer",
			},
		},
		{
			name: "password without username",
			env: map[string]string{
				web.SMTPHostEnv:     "smtp.example.com",
				web.SMTPFromEnv:     "noreply@example.com",
				web.SMTPPasswordEnv: "secret",
			},
		},
		{
			name: "port zero",
			env: map[string]string{
				web.SMTPHostEnv: "smtp.example.com",
				web.SMTPFromEnv: "noreply@example.com",
				web.SMTPPortEnv: "0",
			},
		},
		{
			name: "port too large",
			env: map[string]string{
				web.SMTPHostEnv: "smtp.example.com",
				web.SMTPFromEnv: "noreply@example.com",
				web.SMTPPortEnv: "65536",
			},
		},
		{
			name: "port non-numeric",
			env: map[string]string{
				web.SMTPHostEnv: "smtp.example.com",
				web.SMTPFromEnv: "noreply@example.com",
				web.SMTPPortEnv: "smtp",
			},
		},
		{
			name: "invalid tls mode",
			env: map[string]string{
				web.SMTPHostEnv:    "smtp.example.com",
				web.SMTPFromEnv:    "noreply@example.com",
				web.SMTPTLSModeEnv: "sslv3",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clearSMTPEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, err := web.SMTPConfigFromEnv()
			if err == nil {
				t.Fatalf("SMTPConfigFromEnv() succeeded, want error")
			}
			if errors.Is(err, web.ErrSMTPNotConfigured) {
				t.Fatalf("SMTPConfigFromEnv() returned ErrSMTPNotConfigured, want validation error")
			}
		})
	}
}

type mockSMTPServer struct {
	ln           net.Listener
	tlsConfig    *tls.Config
	implicitTLS  bool
	allowStartTL bool
	requireAuth  bool
	wantUser     string
	wantPass     string
	stall        bool

	mu       sync.Mutex
	mailFrom string
	rcptTo   string
	data     string
	authed   bool
	usedTLS  bool
	conns    int
}

func startMockSMTPServer(t *testing.T, srv *mockSMTPServer) (host string, port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	if srv.implicitTLS {
		ln = tls.NewListener(ln, srv.tlsConfig)
	}
	srv.ln = ln
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.handle(conn)
		}
	}()

	h, pStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}
	p, err := strconv.Atoi(pStr)
	if err != nil {
		t.Fatalf("Atoi port: %v", err)
	}
	return h, p
}

func (s *mockSMTPServer) handle(conn net.Conn) {
	defer conn.Close()
	s.mu.Lock()
	s.conns++
	if s.implicitTLS {
		s.usedTLS = true
	}
	s.mu.Unlock()

	if s.stall {
		// Hold the connection open until the client closes it.
		buf := make([]byte, 1)
		_, _ = conn.Read(buf)
		return
	}

	writeLine := func(line string) error {
		_, err := fmt.Fprintf(conn, "%s\r\n", line)
		return err
	}

	if err := writeLine("220 mock.smtp.local ESMTP"); err != nil {
		return
	}

	r := bufio.NewReader(conn)
	inTLS := s.implicitTLS

	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(line)

		switch {
		case strings.HasPrefix(upper, "EHLO "):
			caps := []string{"250-mock.smtp.local"}
			if s.allowStartTL && !inTLS {
				caps = append(caps, "250-STARTTLS")
			}
			if s.requireAuth {
				caps = append(caps, "250-AUTH PLAIN")
			}
			caps[len(caps)-1] = strings.Replace(caps[len(caps)-1], "250-", "250 ", 1)
			for _, c := range caps {
				if err := writeLine(c); err != nil {
					return
				}
			}

		case upper == "STARTTLS":
			if !s.allowStartTL {
				_ = writeLine("502 STARTTLS not supported")
				continue
			}
			if err := writeLine("220 Ready to start TLS"); err != nil {
				return
			}
			tlsConn := tls.Server(conn, s.tlsConfig)
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			conn = tlsConn
			r = bufio.NewReader(conn)
			inTLS = true
			s.mu.Lock()
			s.usedTLS = true
			s.mu.Unlock()

		case strings.HasPrefix(upper, "AUTH PLAIN "):
			raw := strings.TrimSpace(line[len("AUTH PLAIN "):])
			decoded, err := base64.StdEncoding.DecodeString(raw)
			if err != nil {
				_ = writeLine("535 5.7.8 invalid base64")
				continue
			}
			parts := strings.Split(string(decoded), "\x00")
			if len(parts) == 3 && parts[1] == s.wantUser && parts[2] == s.wantPass {
				s.mu.Lock()
				s.authed = true
				s.mu.Unlock()
				_ = writeLine("235 2.7.0 Authentication successful")
			} else {
				// Echo the rejected password back to ensure the sender redacts it from errors.
				_ = writeLine("535 5.7.8 authentication failed for password " + s.wantPass)
			}

		case strings.HasPrefix(upper, "MAIL FROM:"):
			s.mu.Lock()
			s.mailFrom = strings.Trim(strings.TrimSpace(line[len("MAIL FROM:"):]), "<>")
			s.mu.Unlock()
			_ = writeLine("250 OK")

		case strings.HasPrefix(upper, "RCPT TO:"):
			s.mu.Lock()
			s.rcptTo = strings.Trim(strings.TrimSpace(line[len("RCPT TO:"):]), "<>")
			s.mu.Unlock()
			_ = writeLine("250 OK")

		case upper == "DATA":
			if err := writeLine("354 End data with <CR><LF>.<CR><LF>"); err != nil {
				return
			}
			var body strings.Builder
			for {
				dataLine, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if dataLine == ".\r\n" || dataLine == ".\n" {
					break
				}
				body.WriteString(dataLine)
			}
			s.mu.Lock()
			s.data = body.String()
			s.mu.Unlock()
			_ = writeLine("250 OK queued")

		case upper == "QUIT":
			_ = writeLine("221 Bye")
			return

		default:
			_ = writeLine("250 OK")
		}
	}
}

func generateTestTLSConfig(t *testing.T) (serverCfg *tls.Config, clientCfg *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)

	serverCfg = &tls.Config{
		MinVersion: tls.VersionTLS12,
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{der},
			PrivateKey:  key,
		}},
	}
	clientCfg = &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    pool,
		ServerName: "127.0.0.1",
	}
	return serverCfg, clientCfg
}

func TestSMTPMagicLinkSender_PlaintextDelivery(t *testing.T) {
	srv := &mockSMTPServer{}
	host, port := startMockSMTPServer(t, srv)

	sender, err := web.NewSMTPMagicLinkSender(web.SMTPConfig{
		Host:    host,
		Port:    port,
		From:    "Meal Planner <noreply@example.com>",
		TLSMode: web.SMTPTLSNone,
	})
	if err != nil {
		t.Fatalf("NewSMTPMagicLinkSender: %v", err)
	}

	verifyURL := "https://meals.example.com/auth/verify?token=secret-token-xyz"
	if err := sender.SendMagicLink(context.Background(), "alice@example.com", verifyURL); err != nil {
		t.Fatalf("SendMagicLink: %v", err)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if srv.mailFrom != "noreply@example.com" {
		t.Errorf("MAIL FROM = %q, want noreply@example.com", srv.mailFrom)
	}
	if srv.rcptTo != "alice@example.com" {
		t.Errorf("RCPT TO = %q, want alice@example.com", srv.rcptTo)
	}

	msg, err := mail.ReadMessage(strings.NewReader(srv.data))
	if err != nil {
		t.Fatalf("mail.ReadMessage: %v\nraw:\n%s", err, srv.data)
	}
	if got := msg.Header.Get("From"); !strings.Contains(got, "noreply@example.com") {
		t.Errorf("From header = %q", got)
	}
	if got := msg.Header.Get("To"); !strings.Contains(got, "alice@example.com") {
		t.Errorf("To header = %q", got)
	}
	if got := msg.Header.Get("Subject"); got == "" {
		t.Errorf("Subject header is empty")
	}
	if got := msg.Header.Get("Date"); got == "" {
		t.Errorf("Date header is empty")
	}
	if got := msg.Header.Get("MIME-Version"); got != "1.0" {
		t.Errorf("MIME-Version = %q, want 1.0", got)
	}
	if got := msg.Header.Get("Content-Type"); got != "text/plain; charset=UTF-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if !strings.Contains(srv.data, verifyURL) {
		t.Errorf("message body does not contain verifyURL")
	}
}

func TestSMTPMagicLinkSender_StartTLS(t *testing.T) {
	serverTLS, clientTLS := generateTestTLSConfig(t)

	t.Run("upgrades and delivers", func(t *testing.T) {
		srv := &mockSMTPServer{
			tlsConfig:    serverTLS,
			allowStartTL: true,
		}
		host, port := startMockSMTPServer(t, srv)

		sender, err := web.NewSMTPMagicLinkSender(web.SMTPConfig{
			Host:      host,
			Port:      port,
			From:      "noreply@example.com",
			TLSMode:   web.SMTPTLSStartTLS,
			TLSConfig: clientTLS,
		})
		if err != nil {
			t.Fatalf("NewSMTPMagicLinkSender: %v", err)
		}

		verifyURL := "https://meals.example.com/auth/verify?token=starttls-token"
		if err := sender.SendMagicLink(context.Background(), "bob@example.com", verifyURL); err != nil {
			t.Fatalf("SendMagicLink: %v", err)
		}

		srv.mu.Lock()
		defer srv.mu.Unlock()
		if !srv.usedTLS {
			t.Error("expected STARTTLS upgrade")
		}
		if !strings.Contains(srv.data, verifyURL) {
			t.Error("message body missing verifyURL")
		}
	})

	t.Run("fails when server does not advertise STARTTLS", func(t *testing.T) {
		srv := &mockSMTPServer{allowStartTL: false}
		host, port := startMockSMTPServer(t, srv)

		sender, err := web.NewSMTPMagicLinkSender(web.SMTPConfig{
			Host:      host,
			Port:      port,
			From:      "noreply@example.com",
			TLSMode:   web.SMTPTLSStartTLS,
			TLSConfig: clientTLS,
		})
		if err != nil {
			t.Fatalf("NewSMTPMagicLinkSender: %v", err)
		}

		err = sender.SendMagicLink(context.Background(), "bob@example.com", "https://meals.example.com/auth/verify?token=abc")
		if err == nil {
			t.Fatal("expected error when server does not advertise STARTTLS")
		}
		if strings.Contains(err.Error(), "token=abc") {
			t.Errorf("error leaked verifyURL: %v", err)
		}
	})
}

func TestSMTPMagicLinkSender_ImplicitTLS(t *testing.T) {
	serverTLS, clientTLS := generateTestTLSConfig(t)
	srv := &mockSMTPServer{
		tlsConfig:   serverTLS,
		implicitTLS: true,
	}
	host, port := startMockSMTPServer(t, srv)

	sender, err := web.NewSMTPMagicLinkSender(web.SMTPConfig{
		Host:      host,
		Port:      port,
		From:      "noreply@example.com",
		TLSMode:   web.SMTPTLSImplicit,
		TLSConfig: clientTLS,
	})
	if err != nil {
		t.Fatalf("NewSMTPMagicLinkSender: %v", err)
	}

	verifyURL := "https://meals.example.com/auth/verify?token=implicit-tls"
	if err := sender.SendMagicLink(context.Background(), "carol@example.com", verifyURL); err != nil {
		t.Fatalf("SendMagicLink: %v", err)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if !srv.usedTLS {
		t.Error("expected implicit TLS connection")
	}
	if !strings.Contains(srv.data, verifyURL) {
		t.Error("message body missing verifyURL")
	}
}

func TestSMTPMagicLinkSender_AuthPlain(t *testing.T) {
	serverTLS, clientTLS := generateTestTLSConfig(t)

	t.Run("succeeds with valid credentials", func(t *testing.T) {
		srv := &mockSMTPServer{
			tlsConfig:    serverTLS,
			allowStartTL: true,
			requireAuth:  true,
			wantUser:     "mailer",
			wantPass:     "super-secret-password",
		}
		host, port := startMockSMTPServer(t, srv)

		sender, err := web.NewSMTPMagicLinkSender(web.SMTPConfig{
			Host:      host,
			Port:      port,
			From:      "noreply@example.com",
			Username:  "mailer",
			Password:  "super-secret-password",
			TLSMode:   web.SMTPTLSStartTLS,
			TLSConfig: clientTLS,
		})
		if err != nil {
			t.Fatalf("NewSMTPMagicLinkSender: %v", err)
		}

		if err := sender.SendMagicLink(context.Background(), "dave@example.com", "https://meals.example.com/auth/verify?token=ok"); err != nil {
			t.Fatalf("SendMagicLink: %v", err)
		}
		srv.mu.Lock()
		defer srv.mu.Unlock()
		if !srv.authed {
			t.Error("expected AUTH PLAIN to succeed")
		}
	})

	t.Run("auth rejection does not leak password", func(t *testing.T) {
		secretPass := "my-very-secret-password"
		srv := &mockSMTPServer{
			tlsConfig:    serverTLS,
			allowStartTL: true,
			requireAuth:  true,
			wantUser:     "mailer",
			wantPass:     secretPass,
		}
		host, port := startMockSMTPServer(t, srv)

		sender, err := web.NewSMTPMagicLinkSender(web.SMTPConfig{
			Host:      host,
			Port:      port,
			From:      "noreply@example.com",
			Username:  "wrong-user",
			Password:  secretPass,
			TLSMode:   web.SMTPTLSStartTLS,
			TLSConfig: clientTLS,
		})
		if err != nil {
			t.Fatalf("NewSMTPMagicLinkSender: %v", err)
		}

		err = sender.SendMagicLink(context.Background(), "dave@example.com", "https://meals.example.com/auth/verify?token=secret-tok")
		if err == nil {
			t.Fatal("expected auth error")
		}
		if strings.Contains(err.Error(), secretPass) {
			t.Errorf("error leaked password: %v", err)
		}
		if strings.Contains(err.Error(), "secret-tok") {
			t.Errorf("error leaked verifyURL: %v", err)
		}
	})
}

func TestSMTPMagicLinkSender_TimeoutAndCancellation(t *testing.T) {
	srv := &mockSMTPServer{stall: true}
	host, port := startMockSMTPServer(t, srv)

	sender, err := web.NewSMTPMagicLinkSender(web.SMTPConfig{
		Host:    host,
		Port:    port,
		From:    "noreply@example.com",
		TLSMode: web.SMTPTLSNone,
		Timeout: 150 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSMTPMagicLinkSender: %v", err)
	}

	start := time.Now()
	err = sender.SendMagicLink(context.Background(), "eve@example.com", "https://meals.example.com/auth/verify?token=stall")
	if err == nil {
		t.Fatal("expected timeout error on stalled server")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("SendMagicLink took too long: %v", time.Since(start))
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	start = time.Now()
	err = sender.SendMagicLink(ctx, "eve@example.com", "https://meals.example.com/auth/verify?token=cancel")
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("canceled SendMagicLink took too long: %v", time.Since(start))
	}
}

func TestSMTPMagicLinkSender_HeaderInjectionRejected(t *testing.T) {
	srv := &mockSMTPServer{}
	host, port := startMockSMTPServer(t, srv)

	if _, err := web.NewSMTPMagicLinkSender(web.SMTPConfig{
		Host:    host,
		Port:    port,
		From:    "noreply@example.com\r\nBcc: attacker@example.com",
		TLSMode: web.SMTPTLSNone,
	}); err == nil {
		t.Fatal("expected error for CR/LF in From")
	}

	sender, err := web.NewSMTPMagicLinkSender(web.SMTPConfig{
		Host:    host,
		Port:    port,
		From:    "noreply@example.com",
		TLSMode: web.SMTPTLSNone,
	})
	if err != nil {
		t.Fatalf("NewSMTPMagicLinkSender: %v", err)
	}

	for _, badEmail := range []string{
		"alice@example.com\r\nBcc: attacker@example.com",
		"alice@example.com\nSubject: evil",
		"alice@example.com\r",
	} {
		if err := sender.SendMagicLink(context.Background(), badEmail, "https://meals.example.com/auth/verify?token=t"); err == nil {
			t.Errorf("SendMagicLink(%q) succeeded, want error", badEmail)
		}
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if srv.conns != 0 {
		t.Errorf("mock server received %d connections, want 0", srv.conns)
	}
}
