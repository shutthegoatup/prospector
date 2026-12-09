package specfilter_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/shutthegoatup/prospector/internal/specfilter"
)

const spec = `
openapi: 3.1.1
info: { title: t, version: "1" }
components:
  securitySchemes:
    bearer: { type: http, scheme: bearer }
security: [{ bearer: [] }]
paths:
  /things/{id}:
    parameters:
      - { name: id, in: path, required: true, schema: { type: integer, format: int64 } }
    put:
      parameters:
        - { name: filter, in: query, schema: { type: string, enum: [open, closed], default: open } }
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [name]
              properties:
                name: { type: string }
                note: { type: [string, "null"] }
                kind: { type: string, enum: [a, b] }
                due: { type: string, format: date-time }
      responses: { "204": { description: done } }
  /things/{id}/file:
    put:
      parameters:
        - { name: id, in: path, required: true, schema: { type: integer, format: int64 } }
      requestBody:
        required: true
        content: { application/pdf: { schema: { type: string, format: binary } } }
      responses: { "204": { description: done } }
`

func server(t *testing.T) *httptest.Server {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromData([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(t.Context()); err != nil {
		t.Fatal(err)
	}
	check := specfilter.Requests(doc, func(w http.ResponseWriter, _ *http.Request, err error) {
		http.Error(w, err.Error(), http.StatusBadRequest)
	})
	mux := http.NewServeMux()
	done := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("filter") == "open" {
			http.Error(w, "a default was written into the query", http.StatusTeapot)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("PUT /things/{id}", check(done))
	mux.Handle("PUT /things/{id}/file", check(done))
	mux.Handle("GET /elsewhere", check(done))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestARequestIsCheckedAgainstItsOperation: what the 3.1 spec allows passes, null
// included where its type lists it, and what it doesn't is refused.
func TestARequestIsCheckedAgainstItsOperation(t *testing.T) {
	srv := server(t)
	for _, c := range []struct {
		path, contentType, body string
		status                  int
	}{
		{"/things/1", "application/json", `{"name":"x"}`, http.StatusNoContent},
		{"/things/1", "application/json", `{"name":"x","note":null,"kind":"a","due":"2026-12-09T10:00:00Z"}`, http.StatusNoContent},
		{"/things/1?filter=closed", "application/json", `{"name":"x"}`, http.StatusNoContent},
		{"/things/1", "application/json", `{"name":null}`, http.StatusBadRequest},
		{"/things/1", "application/json", `{}`, http.StatusBadRequest},
		{"/things/1", "application/json", ``, http.StatusBadRequest},
		{"/things/1", "application/json", `{"name":"x","kind":"c"}`, http.StatusBadRequest},
		{"/things/1", "application/json", `{"name":"x","due":"tomorrow"}`, http.StatusBadRequest},
		{"/things/1", "", `{"name":"x"}`, http.StatusNoContent},
		{"/things/1", "application/x-json", `{"name":"x"}`, http.StatusNoContent},
		{"/things/1", "text/plain", `{"name":1}`, http.StatusBadRequest},
		{"/things/1?filter=all", "application/json", `{"name":"x"}`, http.StatusBadRequest},
		{"/things/x", "application/json", `{"name":"x"}`, http.StatusBadRequest},
		{"/things/1/file", "application/pdf", `%PDF-1.7 not checked`, http.StatusNoContent},
		{"/things/x/file", "application/pdf", `%PDF-1.7`, http.StatusBadRequest},
	} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, srv.URL+c.path, strings.NewReader(c.body))
		req.Header.Set("Content-Type", c.contentType)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var said strings.Builder
		_, _ = io.Copy(&said, res.Body)
		res.Body.Close()
		t.Logf("%s %s → %d %s", c.path, c.body, res.StatusCode, strings.TrimSpace(said.String()))
		if strings.Contains(strings.TrimSpace(said.String()), "\n") {
			t.Errorf("%s %s: said more than one line: %s", c.path, c.body, said.String())
		}
		if res.StatusCode != c.status {
			t.Errorf("%s %s: %d, wanted %d", c.path, c.body, res.StatusCode, c.status)
		}
	}
	res, err := http.Get(srv.URL + "/elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Errorf("a route the spec doesn't name: %d", res.StatusCode)
	}
}
