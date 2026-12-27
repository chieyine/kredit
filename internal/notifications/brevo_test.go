package notifications

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNewBrevoProviderValidation(t *testing.T) {
	if _, err := NewBrevoProvider("https://example.com", "xkeysib-test", "hello@kredit.ng"); err == nil {
		t.Fatal("expected invalid endpoint error")
	}
	if _, err := NewBrevoProvider(BrevoEndpoint, "", "hello@kredit.ng"); err == nil {
		t.Fatal("expected missing token error")
	}
	if _, err := NewBrevoProvider(BrevoEndpoint, "xkeysib-test", "not-an-email"); err == nil {
		t.Fatal("expected invalid sender error")
	}
	if p, err := NewBrevoProvider(BrevoEndpoint, "xkeysib-test", "hello@kredit.ng"); err != nil || p.Channel() != ChannelEmail {
		t.Fatalf("expected valid brevo provider, got %v", err)
	}
}

func TestBrevoSendAndDeliveryStatus(t *testing.T) {
	var seenAPIKey string
	var seenBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAPIKey = r.Header.Get("api-key")
		switch r.Method {
		case http.MethodPost:
			if err := json.NewDecoder(r.Body).Decode(&seenBody); err != nil {
				t.Fatal(err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"messageId":"<msg-123@kredit.ng>"}`))
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"events":[{"event":"delivered","email":"buyer@example.com","date":"2026-12-27T08:00:00Z"}]}`))
		}
	}))
	defer server.Close()

	provider, err := NewBrevoProvider(BrevoEndpoint, "xkeysib-live-token", "Kredit <hello@kredit.ng>")
	if err != nil {
		t.Fatal(err)
	}
	provider.endpoint = server.URL
	provider.eventsEndpoint = server.URL

	id, err := provider.Send(context.Background(), Message{
		EventID:            "evt-1",
		Channel:            ChannelEmail,
		Destination:        "buyer@example.com",
		Template:           "OTP",
		Body:               "Your code is 123456",
		AuthenticationCode: "123456",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != "<msg-123@kredit.ng>" {
		t.Fatalf("unexpected messageId: %q", id)
	}
	if seenAPIKey != "xkeysib-live-token" {
		t.Fatalf("unexpected api-key header: %q", seenAPIKey)
	}
	if seenBody["subject"] != "Your Kredit sign-in code" {
		t.Fatalf("unexpected subject: %v", seenBody["subject"])
	}

	status, err := provider.DeliveryStatus(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != "delivered" || status.DeliveredAt == nil {
		t.Fatalf("unexpected delivery status: %+v", status)
	}
}
