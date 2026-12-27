package web

import (
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"kredit/internal/config"
	platformlogging "kredit/internal/platform/logging"
)

func TestResolveSecureLink(t *testing.T) {
	cfg := config.Config{Environment: "development", TokenHashKey: "secure-link-test"}
	runtime := NewRuntime(cfg)
	server := NewServerWithRuntime(cfg, platformlogging.New(), runtime)
	path := "/workspace/purchases/orders/request-1"
	expires := time.Now().Add(time.Minute).Truncate(time.Second)
	link, err := url.Parse(runtime.Notifications.SecureLink(path, expires))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/secure-link?"+link.RawQuery, nil)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestResolveSecureLinkRejectsExternalRedirect(t *testing.T) {
	cfg := config.Config{Environment: "development", TokenHashKey: "secure-link-test"}
	runtime := NewRuntime(cfg)
	server := NewServerWithRuntime(cfg, platformlogging.New(), runtime)
	expires := time.Now().Add(time.Minute).Truncate(time.Second)
	for _, path := range []string{"//attacker.example", "https://attacker.example/steal", "javascript:alert(1)"} {
		signatureURL, _ := url.Parse(runtime.Notifications.SecureLink(path, expires))
		request := httptest.NewRequest(http.MethodGet, "/api/v1/secure-link?path="+hex.EncodeToString([]byte(path))+"&exp="+signatureURL.Query().Get("exp")+"&sig="+signatureURL.Query().Get("sig"), nil)
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, request)
		if response.Code != http.StatusGone {
			t.Fatalf("path=%q status=%d body=%s", path, response.Code, response.Body.String())
		}
	}
	// Expired link and tampered signature must also be rejected.
	path := "/workspace/purchases/orders/request-1"
	expiredURL, _ := url.Parse(runtime.Notifications.SecureLink(path, time.Now().Add(-time.Minute)))
	reqExp := httptest.NewRequest(http.MethodGet, "/api/v1/secure-link?"+expiredURL.RawQuery, nil)
	resExp := httptest.NewRecorder()
	server.Handler().ServeHTTP(resExp, reqExp)
	if resExp.Code != http.StatusGone {
		t.Fatalf("expired status=%d body=%s", resExp.Code, resExp.Body.String())
	}
	validURL, _ := url.Parse(runtime.Notifications.SecureLink(path, expires))
	q := validURL.Query()
	q.Set("sig", "deadbeef"+q.Get("sig"))
	reqTampered := httptest.NewRequest(http.MethodGet, "/api/v1/secure-link?"+q.Encode(), nil)
	resTampered := httptest.NewRecorder()
	server.Handler().ServeHTTP(resTampered, reqTampered)
	if resTampered.Code != http.StatusGone {
		t.Fatalf("tampered status=%d body=%s", resTampered.Code, resTampered.Body.String())
	}
}
