package notifications

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"
)

const (
	BrevoEndpoint       = "https://api.brevo.com/v3/smtp/email"
	brevoEventsEndpoint = "https://api.brevo.com/v3/smtp/statistics/events"
)

// BrevoProvider sends transactional emails via Brevo's v3 SMTP API.
// One request targets one recipient so delivery evidence belongs to one sale/user.
type BrevoProvider struct {
	endpoint       string
	eventsEndpoint string
	token          string
	from           mail.Address
	client         *http.Client
}

func NewBrevoProvider(endpoint, token, from string) (*BrevoProvider, error) {
	if endpoint != BrevoEndpoint || strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n") {
		return nil, errors.New("brevo endpoint and API key are required")
	}
	sender, err := mail.ParseAddress(from)
	if err != nil || sender.Address == "" {
		return nil, errors.New("brevo sender must be a valid email address")
	}
	return &BrevoProvider{
		endpoint:       endpoint,
		eventsEndpoint: brevoEventsEndpoint,
		token:          token,
		from:           *sender,
		client: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (p *BrevoProvider) Channel() string { return ChannelEmail }

func (p *BrevoProvider) Send(ctx context.Context, message Message) (string, error) {
	if message.Channel != ChannelEmail || message.EventID == "" || strings.TrimSpace(message.Body) == "" {
		return "", errors.New("email identity and content are required")
	}
	recipient, err := mail.ParseAddress(message.Destination)
	if err != nil {
		return "", errors.New("email recipient is invalid")
	}
	senderName := strings.TrimSpace(p.from.Name)
	if senderName == "" {
		senderName = "Kredit"
	}
	payload := map[string]any{
		"sender": map[string]string{
			"name":  senderName,
			"email": p.from.Address,
		},
		"to": []map[string]string{
			{"email": recipient.Address},
		},
		"subject":     emailSubject(message.Template),
		"textContent": message.Body,
		"htmlContent": buildEmailHTML(message),
		"headers": map[string]string{
			"X-Kredit-Event-Id": message.EventID,
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	var result struct {
		MessageID string `json:"messageId"`
	}
	if err = p.request(req, &result); err != nil {
		return "", err
	}
	if strings.TrimSpace(result.MessageID) == "" {
		return "", errors.New("brevo did not return a messageId")
	}
	return result.MessageID, nil
}

func (p *BrevoProvider) DeliveryStatus(ctx context.Context, id string) (DeliveryStatus, error) {
	status := DeliveryStatus{ID: id, Channel: ChannelEmail}
	eventsURL := p.eventsEndpoint + "?messageId=" + url.QueryEscape(id) + "&limit=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, eventsURL, nil)
	if err != nil {
		return status, err
	}
	var result struct {
		Events []struct {
			Event string `json:"event"`
			Email string `json:"email"`
			Date  string `json:"date"`
		} `json:"events"`
	}
	if err = p.request(req, &result); err != nil {
		return status, err
	}
	if len(result.Events) > 0 {
		ev := result.Events[0]
		status.Status = ev.Event
		if ev.Email != "" {
			status.To = []string{ev.Email}
		}
		if ev.Event == "delivered" && ev.Date != "" {
			if parsed, parseErr := time.Parse(time.RFC3339, ev.Date); parseErr == nil {
				status.DeliveredAt = &parsed
			}
		}
	}
	return status, nil
}

func (p *BrevoProvider) request(req *http.Request, result any) error {
	req.Header.Set("api-key", p.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	response, err := p.client.Do(req)
	if err != nil {
		return errors.New("brevo request failed")
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
	if err != nil || len(body) > 64<<10 {
		return errors.New("brevo response could not be read")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		if response.StatusCode >= 400 && response.StatusCode < 500 && response.StatusCode != 408 && response.StatusCode != 429 {
			return permanentDeliveryError{response.StatusCode}
		}
		return fmt.Errorf("brevo temporarily unavailable (status %d)", response.StatusCode)
	}
	if err = json.Unmarshal(body, result); err != nil {
		return errors.New("brevo returned an invalid response")
	}
	return nil
}
