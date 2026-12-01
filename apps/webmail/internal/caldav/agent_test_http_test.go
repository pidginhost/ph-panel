package caldav

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type agentTestServer struct {
	URL    string
	client *http.Client
}

func newAgentTestServer(t *testing.T, handler http.Handler) *agentTestServer {
	t.Helper()
	return &agentTestServer{
		URL:    "http://agent-caldav.test",
		client: agentTestClient(handler),
	}
}

func (s *agentTestServer) Client() *http.Client {
	return s.client
}

func (s *agentTestServer) Close() {}

type agentRoundTripFunc func(*http.Request) (*http.Response, error)

func (f agentRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func agentTestClient(handler http.Handler) *http.Client {
	return &http.Client{
		Transport: agentRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Body == nil {
				r.Body = http.NoBody
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			resp := rec.Result()
			if resp.Body == nil {
				resp.Body = http.NoBody
			}
			return resp, nil
		}),
	}
}

func agentFailingClient(f func(*http.Request) error) *http.Client {
	return &http.Client{
		Transport: agentRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			err := f(r)
			if err == nil {
				err = errors.New("agent test transport failed")
			}
			return nil, err
		}),
	}
}
