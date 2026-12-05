package agents

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTheAgentsClientRefusesThisMachine(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	_, err := (&Runner{}).listModels(context.Background(), srv.URL+"/v1", "sk-test")
	if err == nil || !strings.Contains(err.Error(), "isn't a public address") {
		t.Fatalf("the agent's client reached a loopback address: %v", err)
	}
	if _, err := (&Runner{}).listTools(context.Background(), srv.URL+"/mcp", ""); err == nil {
		t.Fatal("the agent's client reached a loopback tool server")
	}
}

func TestRefusalsReadBothErrorShapes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, body := range []string{`{"error":{"code":"429","message":"slow down"}}`, `{"error":{"code":429,"message":"slow down"}}`} {
		rec := httptest.NewRecorder()
		rec.Header().Set("Retry-After", "120")
		rec.WriteHeader(http.StatusTooManyRequests)
		rec.WriteString(body)
		var e *endpointError
		if err := refusal(rec.Result(), now); !errors.As(err, &e) || e.Message != "slow down" || !e.RetryAfter.Equal(now.Add(2*time.Minute)) {
			t.Fatalf("%s: %+v", body, e)
		}
	}
}
