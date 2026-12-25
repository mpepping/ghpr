package githubapi

import (
	"net/http"
	"sync"
)

// authTransport authenticates requests. When GitHub rejects the token it looks
// the token up once more and, if that yields a different one, retries.
type authTransport struct {
	base    http.RoundTripper
	refresh func() (string, error)

	mu    sync.Mutex
	token string
}

func (t *authTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	token := t.currentToken()
	response, err := t.base.RoundTrip(authorized(request, token))
	if err != nil || response.StatusCode != http.StatusUnauthorized {
		return response, err
	}

	// Without GetBody the consumed body cannot be sent a second time.
	hasBody := request.Body != nil && request.Body != http.NoBody
	if hasBody && request.GetBody == nil {
		return response, nil
	}
	renewed, ok := t.renew(token)
	if !ok {
		return response, nil
	}
	retry := authorized(request, renewed)
	if hasBody {
		body, bodyErr := request.GetBody()
		if bodyErr != nil {
			return response, nil
		}
		retry.Body = body
	}
	drain(response)
	return t.base.RoundTrip(retry)
}

func (t *authTransport) currentToken() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.token
}

// renew returns a token other than rejected, and whether there is one. The
// lock is held during the lookup so that concurrent failures share one lookup.
func (t *authTransport) renew(rejected string) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.token != rejected {
		return t.token, true
	}
	if t.refresh == nil {
		return "", false
	}
	token, err := t.refresh()
	if err != nil || token == "" || token == rejected {
		return "", false
	}
	t.token = token
	return token, true
}

func authorized(request *http.Request, token string) *http.Request {
	clone := request.Clone(request.Context())
	clone.Header.Set("Authorization", "Bearer "+token)
	return clone
}
