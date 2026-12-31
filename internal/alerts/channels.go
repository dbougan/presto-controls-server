package alerts

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/smtp"
	"os"
	"strings"
	"time"

	"presto-shared/wire"
)

// EmailConfig configures the SMTP channel.
type EmailConfig struct {
	Enabled      bool     `json:"enabled"`
	MinSeverity  string   `json:"min_severity"` // default warning
	Host         string   `json:"host"`         // smtp.example.com
	Port         int      `json:"port"`         // 587 (STARTTLS) or 465 (TLS)
	Username     string   `json:"username"`
	PasswordFile string   `json:"password_file"` // 0600 file, not in the config
	From         string   `json:"from"`
	To           []string `json:"to"`
}

// WebhookConfig configures a webhook channel; format "discord" posts
// {"content": ...}, "json" posts the alert fields.
type WebhookConfig struct {
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	MinSeverity string `json:"min_severity"`
	URLFile     string `json:"url_file"` // the URL is a secret (Discord tokens), keep it in a file
	Format      string `json:"format"`
}

// Config is the "alerts" section of the server config.
type Config struct {
	Email    *EmailConfig    `json:"email,omitempty"`
	Webhooks []WebhookConfig `json:"webhooks,omitempty"`

	OfflineAfterMin int `json:"offline_after_min,omitempty"`
}

// Thresholds returns the configured thresholds over the defaults.
func (c Config) Thresholds() Thresholds {
	t := DefaultThresholds()
	if c.OfflineAfterMin > 0 {
		t.OfflineAfter = time.Duration(c.OfflineAfterMin) * time.Minute
	}
	return t
}

func sevOr(s string) string {
	if _, ok := rank[s]; ok {
		return s
	}
	return wire.SeverityWarning
}

func readSecret(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// Channels builds the enabled channels.
func (c Config) Channels() ([]Channel, error) {
	var out []Channel
	if e := c.Email; e != nil && e.Enabled {
		if e.Host == "" || e.From == "" || len(e.To) == 0 {
			return nil, errors.New("alerts.email needs host, from and to")
		}
		pw := ""
		if e.PasswordFile != "" {
			var err error
			if pw, err = readSecret(e.PasswordFile); err != nil {
				return nil, err
			}
		}
		port := e.Port
		if port == 0 {
			port = 587
		}
		out = append(out, &emailChannel{cfg: *e, port: port, password: pw})
	}
	for _, w := range c.Webhooks {
		if !w.Enabled {
			continue
		}
		url, err := readSecret(w.URLFile)
		if err != nil {
			return nil, fmt.Errorf("webhook %s: %w", w.Name, err)
		}
		out = append(out, &webhookChannel{cfg: w, url: url, client: &http.Client{Timeout: 20 * time.Second}})
	}
	return out, nil
}

// ---------------------------------------------------------------- email

type emailChannel struct {
	cfg      EmailConfig
	port     int
	password string
}

func (c *emailChannel) Name() string        { return "email" }
func (c *emailChannel) MinSeverity() string { return sevOr(c.cfg.MinSeverity) }

func (c *emailChannel) Send(ctx context.Context, a Alert) error {
	subject := "Presto " + Line(a)
	body := fmt.Sprintf("%s\r\n\r\nTime: %s\r\nSeverity: %s\r\n", Line(a),
		a.Time.Local().Format("2006-01-02 15:04 MST"), a.Severity)
	msg := "From: " + c.cfg.From + "\r\n" +
		"To: " + strings.Join(c.cfg.To, ", ") + "\r\n" +
		"Subject: " + subject + "\r\n" +
		"Date: " + a.Time.Format(time.RFC1123Z) + "\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body

	addr := net.JoinHostPort(c.cfg.Host, fmt.Sprint(c.port))
	d := net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	var err error
	tlsCfg := &tls.Config{ServerName: c.cfg.Host, MinVersion: tls.VersionTLS12}
	if c.port == 465 {
		conn, err = tls.DialWithDialer(&d, "tcp", addr, tlsCfg)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	cl, err := smtp.NewClient(conn, c.cfg.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer cl.Close()
	if c.port != 465 {
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			return errors.New("SMTP server offers no STARTTLS; refusing to send in clear")
		}
		if err := cl.StartTLS(tlsCfg); err != nil {
			return err
		}
	}
	if c.cfg.Username != "" {
		if err := cl.Auth(smtp.PlainAuth("", c.cfg.Username, c.password, c.cfg.Host)); err != nil {
			return err
		}
	}
	if err := cl.Mail(c.cfg.From); err != nil {
		return err
	}
	for _, to := range c.cfg.To {
		if err := cl.Rcpt(to); err != nil {
			return err
		}
	}
	w, err := cl.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte(msg)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return cl.Quit()
}

// ---------------------------------------------------------------- webhook

type webhookChannel struct {
	cfg    WebhookConfig
	url    string
	client *http.Client
}

func (c *webhookChannel) Name() string        { return "webhook:" + c.cfg.Name }
func (c *webhookChannel) MinSeverity() string { return sevOr(c.cfg.MinSeverity) }

func (c *webhookChannel) Send(ctx context.Context, a Alert) error {
	var payload any
	switch c.cfg.Format {
	case "discord":
		payload = map[string]any{"content": Line(a), "allowed_mentions": map[string]any{"parse": []string{}}}
	default:
		payload = map[string]any{"device": a.DeviceName, "kind": a.Kind, "severity": a.Severity,
			"text": a.Text, "resolved": a.Resolved, "time": a.Time.UTC().Format(time.RFC3339), "line": Line(a)}
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, "POST", c.url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("webhook answered %s", resp.Status)
	}
	return nil
}
