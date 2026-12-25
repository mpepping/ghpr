package githubapi

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// newAuthServer accepts only the token "new" and echoes the request body.
func newAuthServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		if request.Header.Get("Authorization") != "Bearer new" {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = writer.Write(body)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestAuthTransportRenewsRejectedTokenOnce(t *testing.T) {
	t.Parallel()

	server := newAuthServer(t)
	var lookups atomic.Int32
	client := &http.Client{Transport: &authTransport{
		base:  http.DefaultTransport,
		token: "old",
		refresh: func() (string, error) {
			lookups.Add(1)
			return "new", nil
		},
	}}

	var group sync.WaitGroup
	for range 10 {
		group.Go(func() {
			response, err := client.Post(server.URL, "text/plain", strings.NewReader("payload"))
			if err != nil {
				t.Errorf("request error = %v", err)
				return
			}
			defer response.Body.Close()
			body, _ := io.ReadAll(response.Body)
			if response.StatusCode != http.StatusOK || string(body) != "payload" {
				t.Errorf("response = %d %q, want the payload to be sent again", response.StatusCode, body)
			}
		})
	}
	group.Wait()

	if got := lookups.Load(); got != 1 {
		t.Fatalf("token lookups = %d, want 1", got)
	}
}

func TestAuthTransportReturnsRejectionWithoutNewToken(t *testing.T) {
	t.Parallel()

	server := newAuthServer(t)
	for name, refresh := range map[string]func() (string, error){
		"no lookup":     nil,
		"same token":    func() (string, error) { return "old", nil },
		"failed lookup": func() (string, error) { return "", errors.New("logged out") },
	} {
		client := &http.Client{Transport: &authTransport{base: http.DefaultTransport, token: "old", refresh: refresh}}
		response, err := client.Get(server.URL)
		if err != nil {
			t.Fatalf("%s: request error = %v", name, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, response.StatusCode)
		}
	}
}
