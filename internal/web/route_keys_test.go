package web

import (
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every route that changes something needs a key, so that a retry after a lost
// answer cannot repeat it. A new route without one must be added here on
// purpose.
func TestEveryChangingRouteRequiresAKeyOrIsListedHere(t *testing.T) {
	source, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	without := []string{
		// Signing in and out: codes and sessions carry their own limits.
		"POST /api/v1/auth/otp/challenges", "POST /api/v1/auth/otp/verify", "POST /api/v1/auth/logout",
		"POST /api/v1/mfa/totp/enroll", "POST /api/v1/mfa/totp/verify", "POST /api/v1/buyer-invitations/{token}/otp",
		// Calculations that save nothing.
		"POST /api/v1/organizations/{organizationID}/credit-terms/preview",
		"POST /api/v1/ops/business-policies/preview", "POST /api/v1/ops/commands/preview",
	}
	routes := regexp.MustCompile(`HandleFunc\("((POST|PUT|PATCH|DELETE) ([^"]+))"`).FindAllStringSubmatch(string(source), -1)
	if len(routes) < 100 {
		t.Fatalf("only %d changing routes were found", len(routes))
	}
	for _, route := range routes {
		path := regexp.MustCompile(`\{\w+\}`).ReplaceAllString(route[3], "x")
		if isWebhookPath(path) {
			continue
		}
		if required := requiresIdempotencyKey(httptest.NewRequest(route[2], path, nil)); required == slices.Contains(without, route[1]) {
			t.Errorf("%s: key required=%v", strings.TrimSpace(route[1]), required)
		}
	}
}
