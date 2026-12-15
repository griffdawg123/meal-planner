package web

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"strconv"
	"strings"
	"time"
)

// SMTP environment variable names for configuring magic-link email delivery.
const (
	SMTPHostEnv         = "SMTP_HOST"
	SMTPPortEnv         = "SMTP_PORT"
	SMTPFromEnv         = "SMTP_FROM"
	SMTPUsernameEnv     = "SMTP_USERNAME"
	SMTPPasswordEnv     = "SMTP_PASSWORD"
	SMTPPasswordFileEnv = "SMTP_PASSWORD_FILE"
	SMTPTLSModeEnv      = "SMTP_TLS_MODE"

	// DefaultSMTPPort is the default SMTP submission port.
	DefaultSMTPPort = 587
	// DefaultSMTPTimeout is the default deadline for a single SMTP send operation.
	DefaultSMTPTimeout = 10 * time.Second
)

// SMTPTLSMode selects how SMTP connections are secured.
type SMTPTLSMode string

const (
	// SMTPTLSStartTLS connects in plaintext and requires upgrading via STARTTLS.
	SMTPTLSStartTLS SMTPTLSMode = "starttls"
	// SMTPTLSImplicit connects directly over TLS (typically port 465).
	SMTPTLSImplicit SMTPTLSMode = "tls"
	// SMTPTLSNone connects without TLS (for local development relays).
	SMTPTLSNone SMTPTLSMode = "none"
)

// ErrSMTPNotConfigured identifies that no SMTP_* environment variables were set.
var ErrSMTPNotConfigured = errors.New("smtp is not configured")

// ErrSMTPPasswordAmbiguous identifies that the SMTP password was configured in both
// SMTP_PASSWORD and SMTP_PASSWORD_FILE.
var ErrSMTPPasswordAmbiguous = errors.New("smtp password is set in both " + SMTPPasswordEnv + " and " + SMTPPasswordFileEnv)

// SMTPConfig holds the validated settings for SMTPMagicLinkSender.
type SMTPConfig struct {
	Host      string
	Port      int
	From      string
	Username  string
	Password  string
	TLSMode   SMTPTLSMode
	Timeout   time.Duration
	TLSConfig *tls.Config
}

// SMTPConfigFromEnv loads and validates SMTP configuration from environment variables.
// When no SMTP_* variables are set, it returns ErrSMTPNotConfigured.
func SMTPConfigFromEnv() (SMTPConfig, error) {
	rawHost := os.Getenv(SMTPHostEnv)
	rawPort := os.Getenv(SMTPPortEnv)
	rawFrom := os.Getenv(SMTPFromEnv)
	rawUsername := os.Getenv(SMTPUsernameEnv)
	rawPassword := os.Getenv(SMTPPasswordEnv)
	rawPasswordFile := os.Getenv(SMTPPasswordFileEnv)
	rawTLSMode := os.Getenv(SMTPTLSModeEnv)

	if rawHost == "" && rawPort == "" && rawFrom == "" && rawUsername == "" &&
		rawPassword == "" && rawPasswordFile == "" && rawTLSMode == "" {
		return SMTPConfig{}, ErrSMTPNotConfigured
	}

	host := strings.TrimSpace(rawHost)
	if host == "" {
		return SMTPConfig{}, fmt.Errorf("%s is required when other SMTP_* variables are set", SMTPHostEnv)
	}

	port := DefaultSMTPPort
	if p := strings.TrimSpace(rawPort); p != "" {
		parsed, err := strconv.Atoi(p)
		if err != nil || parsed < 1 || parsed > 65535 {
			return SMTPConfig{}, fmt.Errorf("%s must be an integer between 1 and 65535", SMTPPortEnv)
		}
		port = parsed
	}

	if containsCRLF(rawFrom) {
		return SMTPConfig{}, fmt.Errorf("%s must not contain CR or LF characters", SMTPFromEnv)
	}
	from := strings.TrimSpace(rawFrom)
	if from == "" {
		return SMTPConfig{}, fmt.Errorf("%s is required when %s is set", SMTPFromEnv, SMTPHostEnv)
	}
	if _, err := mail.ParseAddress(from); err != nil {
		return SMTPConfig{}, fmt.Errorf("%s is not a valid email address: %w", SMTPFromEnv, err)
	}

	tlsMode := SMTPTLSStartTLS
	if m := strings.ToLower(strings.TrimSpace(rawTLSMode)); m != "" {
		switch SMTPTLSMode(m) {
		case SMTPTLSStartTLS, SMTPTLSImplicit, SMTPTLSNone:
			tlsMode = SMTPTLSMode(m)
		default:
			return SMTPConfig{}, fmt.Errorf("%s must be one of %q, %q, or %q", SMTPTLSModeEnv, SMTPTLSStartTLS, SMTPTLSImplicit, SMTPTLSNone)
		}
	}

	password, err := smtpPasswordFromEnv(rawPassword, rawPasswordFile)
	if err != nil {
		return SMTPConfig{}, err
	}

	username := strings.TrimSpace(rawUsername)
	if (username != "") != (password != "") {
		return SMTPConfig{}, fmt.Errorf("%s and %s/%s must both be set or both be unset", SMTPUsernameEnv, SMTPPasswordEnv, SMTPPasswordFileEnv)
	}

	return SMTPConfig{
		Host:     host,
		Port:     port,
		From:     from,
		Username: username,
		Password: password,
		TLSMode:  tlsMode,
		Timeout:  DefaultSMTPTimeout,
	}, nil
}

func smtpPasswordFromEnv(rawPassword, rawPasswordFile string) (string, error) {
	password := strings.TrimSpace(rawPassword)
	switch {
	case password != "" && rawPasswordFile != "":
		return "", ErrSMTPPasswordAmbiguous
	case password != "":
		return password, nil
	case rawPasswordFile == "":
		return "", nil
	}

	data, err := os.ReadFile(rawPasswordFile)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", SMTPPasswordFileEnv, err)
	}
	password = strings.TrimSpace(string(data))
	if password == "" {
		return "", fmt.Errorf("%s names an empty file", SMTPPasswordFileEnv)
	}
	return password, nil
}

// SMTPMagicLinkSender delivers magic-link sign-in URLs over SMTP.
type SMTPMagicLinkSender struct {
	cfg SMTPConfig
}

// NewSMTPMagicLinkSender validates cfg and returns an SMTPMagicLinkSender.
func NewSMTPMagicLinkSender(cfg SMTPConfig) (*SMTPMagicLinkSender, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultSMTPTimeout
	}
	return &SMTPMagicLinkSender{cfg: cfg}, nil
}

func (c SMTPConfig) validate() error {
	if strings.TrimSpace(c.Host) == "" {
		return errors.New("smtp host is required")
	}
	if c.Port < 1 || c.Port > 65535 {
		return errors.New("smtp port must be between 1 and 65535")
	}
	if containsCRLF(c.From) {
		return errors.New("smtp from address must not contain CR or LF characters")
	}
	if strings.TrimSpace(c.From) == "" {
		return errors.New("smtp from address is required")
	}
	if _, err := mail.ParseAddress(strings.TrimSpace(c.From)); err != nil {
		return fmt.Errorf("smtp from address is invalid: %w", err)
	}
	switch c.TLSMode {
	case SMTPTLSStartTLS, SMTPTLSImplicit, SMTPTLSNone:
	default:
		return fmt.Errorf("smtp tls mode %q is invalid", c.TLSMode)
	}
	if (strings.TrimSpace(c.Username) != "") != (strings.TrimSpace(c.Password) != "") {
		return errors.New("smtp username and password must both be set or both be unset")
	}
	return nil
}

// SendMagicLink sends a plain-text RFC 5322 email containing verifyURL to email.
func (s *SMTPMagicLinkSender) SendMagicLink(ctx context.Context, email, verifyURL string) error {
	if containsCRLF(s.cfg.From) {
		return errors.New("smtp: from address must not contain CR or LF characters")
	}
	fromAddr, err := mail.ParseAddress(strings.TrimSpace(s.cfg.From))
	if err != nil {
		return fmt.Errorf("smtp: invalid from address: %w", err)
	}

	if containsCRLF(email) {
		return errors.New("smtp: recipient address must not contain CR or LF characters")
	}
	rcptAddr, err := mail.ParseAddress(strings.TrimSpace(email))
	if err != nil {
		return fmt.Errorf("smtp: invalid recipient address: %w", err)
	}

	if strings.TrimSpace(verifyURL) == "" {
		return errors.New("smtp: verify URL is required")
	}

	timeout := s.cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultSMTPTimeout
	}
	sendCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if err := sendCtx.Err(); err != nil {
		return fmt.Errorf("smtp: %w", err)
	}

	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	tlsCfg := s.tlsConfig()

	var conn net.Conn
	if s.cfg.TLSMode == SMTPTLSImplicit {
		dialer := &tls.Dialer{
			NetDialer: &net.Dialer{Timeout: timeout},
			Config:    tlsCfg,
		}
		conn, err = dialer.DialContext(sendCtx, "tcp", addr)
	} else {
		dialer := &net.Dialer{Timeout: timeout}
		conn, err = dialer.DialContext(sendCtx, "tcp", addr)
	}
	if err != nil {
		return sanitizeSMTPError(sendCtx, "dial", err, s.cfg.Password, verifyURL)
	}

	if deadline, ok := sendCtx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-sendCtx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	client, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		_ = conn.Close()
		return sanitizeSMTPError(sendCtx, "connect", err, s.cfg.Password, verifyURL)
	}
	defer client.Close()

	if s.cfg.TLSMode == SMTPTLSStartTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("smtp: server does not advertise STARTTLS")
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			return sanitizeSMTPError(sendCtx, "starttls", err, s.cfg.Password, verifyURL)
		}
	}

	if s.cfg.Username != "" {
		auth := smtp.PlainAuth("", s.cfg.Username, s.cfg.Password, s.cfg.Host)
		if err := client.Auth(auth); err != nil {
			return sanitizeSMTPError(sendCtx, "auth", err, s.cfg.Password, verifyURL)
		}
	}

	if err := client.Mail(fromAddr.Address); err != nil {
		return sanitizeSMTPError(sendCtx, "mail from", err, s.cfg.Password, verifyURL)
	}
	if err := client.Rcpt(rcptAddr.Address); err != nil {
		return sanitizeSMTPError(sendCtx, "rcpt to", err, s.cfg.Password, verifyURL)
	}

	w, err := client.Data()
	if err != nil {
		return sanitizeSMTPError(sendCtx, "data", err, s.cfg.Password, verifyURL)
	}
	msg := formatMagicLinkMessage(fromAddr, rcptAddr, verifyURL, time.Now().UTC())
	if _, err := w.Write([]byte(msg)); err != nil {
		_ = w.Close()
		return sanitizeSMTPError(sendCtx, "write", err, s.cfg.Password, verifyURL)
	}
	if err := w.Close(); err != nil {
		return sanitizeSMTPError(sendCtx, "close data", err, s.cfg.Password, verifyURL)
	}

	_ = client.Quit()
	return nil
}

func (s *SMTPMagicLinkSender) tlsConfig() *tls.Config {
	var cfg *tls.Config
	if s.cfg.TLSConfig != nil {
		cfg = s.cfg.TLSConfig.Clone()
	} else {
		cfg = &tls.Config{}
	}
	if cfg.ServerName == "" {
		cfg.ServerName = s.cfg.Host
	}
	if cfg.MinVersion == 0 {
		cfg.MinVersion = tls.VersionTLS12
	}
	return cfg
}

func formatMagicLinkMessage(from, to *mail.Address, verifyURL string, now time.Time) string {
	var b strings.Builder
	b.WriteString("From: ")
	b.WriteString(from.String())
	b.WriteString("\r\n")
	b.WriteString("To: ")
	b.WriteString(to.String())
	b.WriteString("\r\n")
	b.WriteString("Subject: Sign in to Meal Planner\r\n")
	b.WriteString("Date: ")
	b.WriteString(now.Format(time.RFC1123Z))
	b.WriteString("\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("\r\n")
	b.WriteString("Use this single-use, short-lived link to sign in to Meal Planner:\r\n")
	b.WriteString("\r\n")
	b.WriteString(verifyURL)
	b.WriteString("\r\n")
	b.WriteString("\r\n")
	b.WriteString("If you did not request this sign-in link, you can ignore this email.\r\n")
	return b.String()
}

func containsCRLF(s string) bool {
	return strings.ContainsAny(s, "\r\n")
}

func sanitizeSMTPError(ctx context.Context, op string, err error, password, verifyURL string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("smtp %s: %w", op, ctxErr)
	}
	msg := err.Error()
	if password != "" {
		msg = strings.ReplaceAll(msg, password, "[redacted]")
		b64 := base64.StdEncoding.EncodeToString([]byte(password))
		if b64 != "" {
			msg = strings.ReplaceAll(msg, b64, "[redacted]")
		}
	}
	if verifyURL != "" {
		msg = strings.ReplaceAll(msg, verifyURL, "[redacted]")
	}
	return fmt.Errorf("smtp %s: %s", op, msg)
}
