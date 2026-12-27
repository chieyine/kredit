package billing

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type answer func(*http.Request) (*http.Response, error)

func (f answer) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOnlyTheConnectorsOwnAnswerMeansNoSuchDebit(t *testing.T) {
	for _, test := range []struct {
		status  int
		content string
		missing bool
	}{
		{404, "application/json", true}, {404, "application/problem+json", true},
		{404, "Application/JSON; charset=utf-8", true}, {404, "application/jsonp", false},
		{404, "text/html", false}, {404, "", false}, {410, "application/json", false}, {502, "application/json", false},
	} {
		c, err := NewConnector("fees", "https://fees.test", "token", false)
		if err != nil {
			t.Fatal(err)
		}
		c.client.Transport = answer(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil || r.Header.Get("Content-Type") != "" {
				t.Error("a lookup carried a request body")
			}
			return &http.Response{StatusCode: test.status, Header: http.Header{"Content-Type": {test.content}}, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})
		_, err = c.ReadFeeDebit(context.Background(), FeeDebitRequest{Reference: "fee-debit-1", Amount: 1})
		if err == nil || errors.Is(err, ErrDebitNotFound) != test.missing {
			t.Errorf("%d %q: %v", test.status, test.content, err)
		}
	}
}
