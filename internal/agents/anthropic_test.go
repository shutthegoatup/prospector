package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/shutthegoatup/prospector/internal/store"
)

const claudeTestKey = "sk-ant-test-fedcba9876543210"

// fakeClaude answers Anthropic's messages with an empty turn, keeping each request's headers.
type fakeClaude struct {
	srv     *httptest.Server
	mu      sync.Mutex
	headers []http.Header
}

func newFakeClaude(t *testing.T) *fakeClaude {
	t.Helper()
	f := &fakeClaude{}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.headers = append(f.headers, r.Header.Clone())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"Done."}],` +
			`"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// claudeKeyOf is the API key a request carries, in either header Anthropic takes.
func claudeKeyOf(h http.Header) string {
	if key := h.Get("X-Api-Key"); key != "" {
		return key
	}
	return strings.TrimPrefix(h.Get("Authorization"), "Bearer ")
}

func TestAClaudeAgentNeverUsesTheServersOwnAnthropicCredentials(t *testing.T) {
	claude := newFakeClaude(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-the-operators-own")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "the-operators-token")
	t.Setenv("ANTHROPIC_BASE_URL", "https://elsewhere.example")
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Operator: secret")
	a := &Runner{Client: claude.srv.Client()}
	chat := a.newClaudeChat(&store.Agent{Kind: store.KindAnthropic, BaseURL: claude.srv.URL, Model: DefaultClaude}, claudeTestKey, nil, "system", "hello")
	if _, err := chat.next(context.Background()); err != nil {
		t.Fatalf("a message through the agent's own endpoint: %v", err)
	}
	claude.mu.Lock()
	defer claude.mu.Unlock()
	h := claude.headers[0]
	if claudeKeyOf(h) != claudeTestKey || h.Get("X-Operator") != "" || strings.Contains(fmt.Sprint(h), "operators") {
		t.Fatalf("the server's own Anthropic credentials or headers went with the agent's request: %v", h)
	}
}

func TestClaudeToolsKeepTheirSchemas(t *testing.T) {
	t.Parallel()
	defs := []toolDef{{Type: "function"}}
	defs[0].Function.Name, defs[0].Function.Description = "add_fact", "Add a fact."
	defs[0].Function.Parameters = json.RawMessage(`{"type":"object","properties":{"company":{"type":"string"}},"required":["company"],"additionalProperties":false}`)
	raw, _ := json.Marshal(claudeTools(defs))
	var got []struct {
		Name        string         `json:"name"`
		InputSchema map[string]any `json:"input_schema"`
	}
	json.Unmarshal(raw, &got)
	var want map[string]any
	json.Unmarshal(defs[0].Function.Parameters, &want)
	if len(got) != 1 || got[0].Name != "add_fact" || fmt.Sprint(got[0].InputSchema) != fmt.Sprint(want) {
		t.Fatalf("a tool's schema as Claude gets it: %s", raw)
	}
}
