package alerts

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

type Mailer interface {
	SendRestockAlert(ctx context.Context, toEmail, productName, productURL, unsubscribeURL string) error
}

type SMTPConfig struct {
	Host          string
	Port          int
	Username      string
	Password      string
	From          string
	PublicSiteURL string
}

type SMTPMailer struct {
	cfg     SMTPConfig
	timeout time.Duration
}

func NewSMTPMailer(cfg SMTPConfig) *SMTPMailer {
	if strings.TrimSpace(cfg.Host) == "" {
		return nil
	}
	if cfg.Port <= 0 {
		cfg.Port = 587
	}
	if strings.TrimSpace(cfg.From) == "" {
		cfg.From = cfg.Username
	}
	return &SMTPMailer{cfg: cfg, timeout: 15 * time.Second}
}

func (m *SMTPMailer) PublicSiteURL() string {
	if m == nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(m.cfg.PublicSiteURL), "/")
}

func sanitizeHeaderValue(value string) string {
	replacer := strings.NewReplacer("\r", " ", "\n", " ")
	return strings.TrimSpace(replacer.Replace(value))
}

func buildRestockMessage(from, to, productName, productURL, unsubscribeURL string) []byte {
	safeFrom := sanitizeHeaderValue(from)
	safeTo := sanitizeHeaderValue(to)
	safeName := sanitizeHeaderValue(productName)
	safeURL := sanitizeHeaderValue(productURL)
	safeUnsub := sanitizeHeaderValue(unsubscribeURL)

	subject := "Back in stock: " + safeName
	var body strings.Builder
	body.WriteString("Hello,\r\n\r\n")
	body.WriteString(safeName)
	body.WriteString(" is now back in stock at Bliss Atelier Perfumes.\r\n")
	if safeURL != "" {
		body.WriteString("\r\nShop now: ")
		body.WriteString(safeURL)
		body.WriteString("\r\n")
	}
	if safeUnsub != "" {
		body.WriteString("\r\nCancel restock alerts for this fragrance: ")
		body.WriteString(safeUnsub)
		body.WriteString("\r\n")
	}
	body.WriteString("\r\nWarm regards,\r\nBliss Atelier Perfumes\r\n")

	var msg strings.Builder
	msg.WriteString("From: " + safeFrom + "\r\n")
	msg.WriteString("To: " + safeTo + "\r\n")
	msg.WriteString("Subject: " + subject + "\r\n")
	if safeUnsub != "" {
		msg.WriteString("List-Unsubscribe: <" + safeUnsub + ">\r\n")
		msg.WriteString("List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n")
	}
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	msg.WriteString("\r\n")
	msg.WriteString(body.String())
	return []byte(msg.String())
}

func (m *SMTPMailer) SendRestockAlert(ctx context.Context, toEmail, productName, productURL, unsubscribeURL string) error {
	if m == nil || strings.TrimSpace(m.cfg.Host) == "" {
		return errors.New("smtp mailer not configured")
	}
	normalizedTo, err := NormalizeEmail(toEmail)
	if err != nil {
		return err
	}
	fromAddr, err := NormalizeEmail(m.cfg.From)
	if err != nil {
		return errors.New("invalid SMTP sender address")
	}

	sendCtx := ctx
	if sendCtx == nil {
		sendCtx = context.Background()
	}
	var cancel context.CancelFunc
	if _, hasDeadline := sendCtx.Deadline(); !hasDeadline {
		timeout := m.timeout
		if timeout <= 0 {
			timeout = 15 * time.Second
		}
		sendCtx, cancel = context.WithTimeout(sendCtx, timeout)
		defer cancel()
	}

	addr := net.JoinHostPort(m.cfg.Host, strconv.Itoa(m.cfg.Port))
	dialer := &net.Dialer{Timeout: 10 * time.Second}

	var conn net.Conn
	if m.cfg.Port == 465 {
		tlsDialer := &tls.Dialer{
			NetDialer: dialer,
			Config:    &tls.Config{ServerName: m.cfg.Host, MinVersion: tls.VersionTLS12},
		}
		conn, err = tlsDialer.DialContext(sendCtx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(sendCtx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("smtp dial failed: %w", err)
	}
	if deadline, ok := sendCtx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	stopWatch := context.AfterFunc(sendCtx, func() {
		_ = conn.SetDeadline(time.Now())
		_ = conn.Close()
	})
	defer stopWatch()

	client, err := smtp.NewClient(conn, m.cfg.Host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("smtp client init failed: %w", err)
	}
	defer func() { _ = client.Close() }()

	if m.cfg.Port != 465 {
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			return errors.New("smtp server does not advertise STARTTLS")
		}
		if err := client.StartTLS(&tls.Config{ServerName: m.cfg.Host, MinVersion: tls.VersionTLS12}); err != nil {
			return fmt.Errorf("smtp starttls failed: %w", err)
		}
	}

	if m.cfg.Username != "" && m.cfg.Password != "" {
		auth := smtp.PlainAuth("", m.cfg.Username, m.cfg.Password, m.cfg.Host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("smtp auth failed: %w", err)
		}
	}

	if err := client.Mail(fromAddr); err != nil {
		return fmt.Errorf("smtp mail from failed: %w", err)
	}
	if err := client.Rcpt(normalizedTo); err != nil {
		return fmt.Errorf("smtp rcpt to failed: %w", err)
	}

	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("smtp data open failed: %w", err)
	}
	payload := buildRestockMessage(fromAddr, normalizedTo, productName, productURL, unsubscribeURL)
	if _, err := writer.Write(payload); err != nil {
		_ = writer.Close()
		return fmt.Errorf("smtp data write failed: %w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("smtp data close failed: %w", err)
	}
	_ = client.Quit()
	return nil
}
