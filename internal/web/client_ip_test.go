package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"kredit/internal/config"
)

// clientIP is the key for the per-replica rate limiter, the cross-replica
// budget on sign-in routes, and the account-recovery throttle. A caller that can
// choose its own key has no limit at all, so the header is believed only when it
// is proved or when the peer is explicitly trusted.
func TestClientIPIgnoresUnsignedHeaderOnceSigningIsConfigured(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.FrontendProxySigningKey = "a-frontend-proxy-signing-key-of-sufficient-length"
	cfg.TrustedProxies = nil
	server := NewServer(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))

	request := httptest.NewRequest("POST", "/api/v1/auth/otp/challenges", nil)
	request.RemoteAddr = "10.1.2.3:44444"
	request.Header.Set("X-Real-IP", "203.0.113.7")

	if got := server.clientIP(request); got != "10.1.2.3" {
		t.Fatalf("an unsigned forwarded address must not become the rate-limit key, got %q", got)
	}
}

func TestClientIPHonoursHeaderOnlyFromATrustedPeer(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.FrontendProxySigningKey = "a-frontend-proxy-signing-key-of-sufficient-length"
	cfg.TrustedProxies = []string{"10.9.0.0/16"}
	server := NewServer(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))

	trusted := httptest.NewRequest("POST", "/api/v1/auth/otp/challenges", nil)
	trusted.RemoteAddr = "10.9.4.5:44444"
	trusted.Header.Set("X-Real-IP", "203.0.113.7")
	if got := server.clientIP(trusted); got != "203.0.113.7" {
		t.Fatalf("a declared ingress must be able to forward the client address, got %q", got)
	}

	// Another container on the same private network is not the ingress.
	untrusted := httptest.NewRequest("POST", "/api/v1/auth/otp/challenges", nil)
	untrusted.RemoteAddr = "10.1.2.3:44444"
	untrusted.Header.Set("X-Real-IP", "203.0.113.7")
	if got := server.clientIP(untrusted); got != "10.1.2.3" {
		t.Fatalf("an undeclared private peer must not set the rate-limit key, got %q", got)
	}
}

// Development runs without a signing key and without a declared ingress, where
// a private peer forwarding an address is the normal local setup.
func TestClientIPAcceptsPrivatePeerWhenNothingIsConfigured(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.FrontendProxySigningKey = ""
	cfg.TrustedProxies = nil
	server := NewServer(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))

	request := httptest.NewRequest("GET", "/api/v1/healthz", nil)
	request.RemoteAddr = "127.0.0.1:44444"
	request.Header.Set("X-Real-IP", "203.0.113.7")
	if got := server.clientIP(request); got != "203.0.113.7" {
		t.Fatalf("local development must keep its forwarded address, got %q", got)
	}
}

func TestClientIPBelievesOnlyACorrectlySignedAddress(t *testing.T) {
	const key = "a-frontend-proxy-signing-key-of-sufficient-length"
	server := NewServer(config.Config{Environment: "development", CollectionProvider: "mock", FrontendProxySigningKey: key}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const target = "/api/v1/auth/otp/challenges?from=web"
	sign := func(at time.Time, method, uri, address string) (string, string) {
		stamp := strconv.FormatInt(at.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(key))
		_, _ = io.WriteString(mac, stamp+"\n"+method+"\n"+uri+"\n"+address)
		return stamp, hex.EncodeToString(mac.Sum(nil))
	}
	const peer, client = "10.1.2.3", "203.0.113.7"
	for name, test := range map[string]struct {
		age                          time.Duration
		method, uri, signed, address string
		signature, remote, want      string
	}{
		"valid":            {want: client},
		"valid IPv6":       {signed: "2001:db8::7", address: "2001:db8::7", want: "2001:db8::7"},
		"slightly early":   {age: -20 * time.Second, want: client},
		"expired":          {age: 90 * time.Second, want: peer},
		"from the future":  {age: -60 * time.Second, want: peer},
		"another method":   {method: "GET", want: peer},
		"another address":  {address: "198.51.100.9", want: peer},
		"another route":    {uri: "/api/v1/auth/otp/verify", want: peer},
		"another query":    {uri: "/api/v1/auth/otp/challenges?from=app", want: peer},
		"not hexadecimal":  {signature: "zz", want: peer},
		"no signature":     {signature: "-", want: peer},
		"not an address":   {signed: "someone", address: "someone", want: peer},
		"IPv6 peer, wrong": {signature: "00", remote: "[2001:db8::1]:443", want: "2001:db8::1"},
	} {
		t.Run(name, func(t *testing.T) {
			or := func(value, fallback string) string {
				if value == "" {
					return fallback
				}
				return value
			}
			stamp, signature := sign(time.Now().Add(-test.age), or(test.method, "POST"), or(test.uri, target), or(test.signed, client))
			request := httptest.NewRequest("POST", target, nil)
			request.RemoteAddr = or(test.remote, peer+":44444")
			request.Header.Set("X-Kredit-Client-IP", or(test.address, client))
			request.Header.Set("X-Kredit-Client-Timestamp", stamp)
			if test.signature != "-" {
				request.Header.Set("X-Kredit-Client-Signature", or(test.signature, signature))
			}
			if got := server.clientIP(request); got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestRateLimitMemoryIsBoundedAndKeepsHeavyCallers(t *testing.T) {
	server := NewServer(config.Config{Environment: "development", CollectionProvider: "mock"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Now()
	server.rate["heavy"] = rateWindow{started: now, count: 5000}
	for i := range maxRateWindows {
		server.rate[strconv.Itoa(i)] = rateWindow{started: now, count: 1}
	}
	server.dropRateWindows(now)
	if len(server.rate) > maxRateWindows*3/4 || server.rate["heavy"].count != 5000 {
		t.Fatalf("callers remembered=%d heavy=%d", len(server.rate), server.rate["heavy"].count)
	}
	if rateLimitClient("2001:db8:1:2::1") != rateLimitClient("2001:db8:1:2:ffff::9") || rateLimitClient("2001:db8:1:2::1") == rateLimitClient("2001:db8:1:3::1") {
		t.Fatal("one IPv6 customer network must share one limit")
	}
}
