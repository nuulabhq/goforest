package mail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// AccessToken returns a valid OAuth access token, without a Bearer prefix.
// The application owns refresh, storage and synchronization.
type AccessToken func(context.Context) (string, error)

// HTTPConfig selects a transactional email API. For SES set Credentials and
// Region. For Mailgun set Domain. Mailjet requires both APIKey and Secret.
// Endpoint optionally replaces the entire delivery URL for a trusted gateway.
type HTTPConfig struct {
	Provider    string
	APIKey      string
	Secret      string
	Domain      string
	Region      string
	TemplateID  string
	Mailbox     string
	Credentials aws.CredentialsProvider
	AccessToken AccessToken
	Endpoint    string
	Client      *http.Client
	Timeout     time.Duration
}

// HTTPDriver sends through a configured HTTP API. It is safe for concurrent
// use provided the configured transport and credential sources are safe.
type HTTPDriver struct {
	cfg    HTTPConfig
	client *http.Client
}

// DeliveryError deliberately excludes the message, provider body and secrets.
// StatusCode is the HTTP or SMTP status if known. An error can indicate partial
// acceptance. Reconcile before retrying, especially after a network timeout.
type DeliveryError struct {
	Provider   string
	StatusCode int
	Stage      string
}

func (e *DeliveryError) Error() string {
	if e.StatusCode > 0 {
		return fmt.Sprintf("mail: %s %s failed (status %d)", e.Provider, e.Stage, e.StatusCode)
	}
	return fmt.Sprintf("mail: %s %s failed", e.Provider, e.Stage)
}

var sesRegion = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]+)+-[0-9]+$`)

func providerEndpoint(c HTTPConfig) (string, error) {
	region := strings.ToLower(c.Region)
	switch c.Provider {
	case "resend":
		return "https://api.resend.com/emails", nil
	case "mailgun":
		if !validHost(c.Domain) || net.ParseIP(c.Domain) != nil || !strings.Contains(c.Domain, ".") {
			return "", errors.New("mail: set a valid Mailgun sending domain")
		}
		var host string
		switch region {
		case "", "us":
			host = "api.mailgun.net"
		case "eu", "au":
			host = "api." + region + ".mailgun.net"
		default:
			return "", errors.New("mail: invalid Mailgun region")
		}
		return "https://" + host + "/v3/" + c.Domain + "/messages", nil
	case "sendgrid":
		switch region {
		case "", "us", "global":
			return "https://api.sendgrid.com/v3/mail/send", nil
		case "eu":
			return "https://api.eu.sendgrid.com/v3/mail/send", nil
		}
	case "postmark":
		return "https://api.postmarkapp.com/email", nil
	case "brevo":
		return "https://api.brevo.com/v3/smtp/email", nil
	case "mailjet":
		if !validCredential(c.Secret) || strings.Contains(c.APIKey, ":") {
			return "", errors.New("mail: Mailjet requires a valid API key and secret key")
		}
		switch region {
		case "", "eu":
			return "https://api.mailjet.com/v3.1/send", nil
		case "us":
			return "https://api.us.mailjet.com/v3.1/send", nil
		}
	case "sparkpost":
		switch region {
		case "", "us":
			return "https://api.sparkpost.com/api/v1/transmissions", nil
		case "eu":
			return "https://api.eu.sparkpost.com/api/v1/transmissions", nil
		}
	case "mailersend":
		return "https://api.mailersend.com/v1/email", nil
	case "smtp2go":
		return "https://api.smtp2go.com/v3/email/send", nil
	case "zeptomail":
		switch region {
		case "", "us":
			return "https://api.zeptomail.com/v1.1/email", nil
		case "eu":
			return "https://api.zeptomail.eu/v1.1/email", nil
		}
	case "mandrill":
		return "https://mandrillapp.com/api/1.4/messages/send.json", nil
	case "loops":
		if !validCredential(c.TemplateID) {
			return "", errors.New("mail: Loops requires a transactional template ID")
		}
		return "https://app.loops.so/api/v1/transactional", nil
	case "ses":
		if c.Credentials == nil || !sesRegion.MatchString(c.Region) {
			return "", errors.New("mail: SES requires AWS credentials and an AWS region")
		}
		suffix := ".amazonaws.com"
		if strings.HasPrefix(c.Region, "cn-") {
			suffix += ".cn"
		}
		return "https://email." + c.Region + suffix + "/v2/email/outbound-emails", nil
	case "gmail-api":
		return "https://gmail.googleapis.com/gmail/v1/users/me/messages/send", nil
	case "microsoft-graph":
		if c.Mailbox == "" {
			return "https://graph.microsoft.com/v1.0/me/sendMail", nil
		}
		if !clean(c.Mailbox) || c.Mailbox == "." || c.Mailbox == ".." || strings.ContainsAny(c.Mailbox, `/\`) {
			return "", errors.New("mail: invalid Graph mailbox")
		}
		return "https://graph.microsoft.com/v1.0/users/" + url.PathEscape(c.Mailbox) + "/sendMail", nil
	default:
		return "", errors.New("mail: unknown HTTP provider")
	}
	return "", fmt.Errorf("mail: invalid %s region", c.Provider)
}

// NewHTTPDriver validates credentials and regional routing without sending mail.
func NewHTTPDriver(c HTTPConfig) (*HTTPDriver, error) {
	c.Provider = strings.ToLower(c.Provider)
	ep, err := providerEndpoint(c)
	if err != nil {
		return nil, err
	}
	if c.AccessToken != nil {
		if (c.Provider != "gmail-api" && c.Provider != "microsoft-graph") || c.APIKey != "" {
			return nil, errors.New("mail: AccessToken replaces the API key for Gmail or Graph only")
		}
	} else if c.Provider != "ses" && !validCredential(c.APIKey) {
		return nil, errors.New("mail: missing or invalid API key")
	}
	if c.Endpoint == "" {
		c.Endpoint = ep
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))) {
		return nil, errors.New("mail: endpoint must use HTTPS or loopback HTTP, without credentials, query or fragment")
	}
	if c.Timeout < 0 {
		return nil, errors.New("mail: invalid HTTP timeout")
	}
	if c.Timeout == 0 {
		c.Timeout = 15 * time.Second
	}
	client := &http.Client{}
	if c.Client != nil {
		*client = *c.Client
	}
	// Never send a message or private auth header to a redirect destination.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Jar = nil
	return &HTTPDriver{cfg: c, client: client}, nil
}

func (d *HTTPDriver) authenticate(ctx context.Context, req *http.Request, payload []byte) error {
	c := d.cfg
	switch c.Provider {
	case "mailgun":
		req.SetBasicAuth("api", c.APIKey)
	case "mailjet":
		req.SetBasicAuth(c.APIKey, c.Secret)
	case "postmark":
		req.Header.Set("X-Postmark-Server-Token", c.APIKey)
	case "brevo":
		req.Header.Set("api-key", c.APIKey)
	case "sparkpost":
		req.Header.Set("Authorization", c.APIKey)
	case "smtp2go":
		req.Header.Set("X-Smtp2go-Api-Key", c.APIKey)
	case "zeptomail":
		req.Header.Set("Authorization", "Zoho-enczapikey "+strings.TrimPrefix(c.APIKey, "Zoho-enczapikey "))
	case "mandrill": // The key is a required JSON field.
	case "ses":
		creds, err := c.Credentials.Retrieve(ctx)
		if err != nil || !creds.HasKeys() {
			return errors.New("mail: AWS credentials unavailable")
		}
		sum := sha256.Sum256(payload)
		return v4.NewSigner().SignHTTP(ctx, creds, req, hex.EncodeToString(sum[:]), "ses", c.Region, time.Now().UTC())
	default:
		key := c.APIKey
		if c.AccessToken != nil {
			var err error
			key, err = c.AccessToken(ctx)
			if err != nil || !validCredential(key) {
				return errors.New("mail: OAuth token unavailable")
			}
		}
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return nil
}

// Send makes one attempt. An accepted request does not guarantee inbox delivery.
func (d *HTTPDriver) Send(ctx context.Context, m Message) error {
	provider := d.cfg.Provider
	ctx, cancel := context.WithTimeout(ctx, d.cfg.Timeout)
	defer cancel()
	fail := func(stage string, code int) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &DeliveryError{Provider: provider, Stage: stage, StatusCode: code}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	e, err := parseMessage(m)
	if err != nil {
		return err
	}
	data, typ, err := d.encode(e)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.Endpoint, bytes.NewReader(data))
	if err != nil {
		return fail("request", 0)
	}
	req.Header.Set("Content-Type", typ)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "forest-mail/1")
	if err = d.authenticate(ctx, req, data); err != nil {
		return fail("authentication", 0)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return fail("transport", 0)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fail("send", resp.StatusCode)
	}
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit {
		return fail("response", resp.StatusCode)
	}
	if !accepted(provider, raw) {
		return fail("acceptance", resp.StatusCode)
	}
	return nil
}

// Several APIs return a 2xx response even when some recipients failed.
func accepted(provider string, data []byte) bool {
	switch provider {
	case "postmark":
		var r struct{ ErrorCode *int }
		return json.Unmarshal(data, &r) == nil && r.ErrorCode != nil && *r.ErrorCode == 0
	case "mailjet":
		var r struct{ Messages []struct{ Status string } }
		return json.Unmarshal(data, &r) == nil && len(r.Messages) == 1 && r.Messages[0].Status == "success"
	case "sparkpost":
		var r struct {
			Results struct {
				Accepted int `json:"total_accepted_recipients"`
				Rejected int `json:"total_rejected_recipients"`
			}
		}
		return json.Unmarshal(data, &r) == nil && r.Results.Accepted > 0 && r.Results.Rejected == 0
	case "smtp2go":
		var r struct {
			Data struct {
				Succeeded, Failed int
				Failures          []json.RawMessage
				Error             string
			}
		}
		return json.Unmarshal(data, &r) == nil && r.Data.Succeeded > 0 && r.Data.Failed == 0 && len(r.Data.Failures) == 0 && r.Data.Error == ""
	case "mandrill":
		var r []struct{ Status string }
		if json.Unmarshal(data, &r) != nil || len(r) == 0 {
			return false
		}
		for _, item := range r {
			switch item.Status {
			case "sent", "queued", "scheduled":
			default:
				return false
			}
		}
	case "mailersend":
		if len(bytes.TrimSpace(data)) == 0 {
			return true
		}
		var r struct{ Warnings []json.RawMessage }
		return json.Unmarshal(data, &r) == nil && len(r.Warnings) == 0
	case "loops":
		var r struct{ Success bool }
		return json.Unmarshal(data, &r) == nil && r.Success
	}
	return true
}

// ResendDriver preserves the original Resend constructor for existing apps.
type ResendDriver struct {
	driver *HTTPDriver
	err    error
}

// NewResendDriver uses the public Resend endpoint unless given a trusted custom URL.
func NewResendDriver(apiKey string, endpoint ...string) *ResendDriver {
	cfg := HTTPConfig{Provider: "resend", APIKey: apiKey}
	if len(endpoint) > 0 {
		cfg.Endpoint = endpoint[0]
	}
	d, err := NewHTTPDriver(cfg)
	return &ResendDriver{driver: d, err: err}
}

func (d *ResendDriver) Send(ctx context.Context, msg Message) error {
	if d.err != nil {
		return d.err
	}
	if d.driver == nil {
		return errors.New("mail: Resend driver is unconfigured")
	}
	return d.driver.Send(ctx, msg)
}
