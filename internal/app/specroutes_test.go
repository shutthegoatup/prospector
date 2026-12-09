package app

import (
	"net/http"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/api/signer"
)

type patterns map[string]bool

func (p patterns) HandleFunc(pattern string, _ func(http.ResponseWriter, *http.Request)) {
	p[pattern] = true
}

func (patterns) ServeHTTP(http.ResponseWriter, *http.Request) {}

func specPatterns(spec *openapi3.T) map[string]bool {
	out := map[string]bool{}
	for path, item := range spec.Paths.Map() {
		for method := range item.Operations() {
			out[method+" "+path] = true
		}
	}
	return out
}

// TestEveryRouteIsOneTheSpecNames: the checks keyed by a route's pattern (its scope, and
// the spec's check of what it is sent) find every route the generated server registers,
// so none is let through unchecked.
func TestEveryRouteIsOneTheSpecNames(t *testing.T) {
	t.Parallel()
	routed, err := api.Routed()
	if err != nil {
		t.Fatal(err)
	}
	signerSpec, err := signer.Routed()
	if err != nil {
		t.Fatal(err)
	}
	apiRoutes, signerRoutes := patterns{}, patterns{}
	api.HandlerWithOptions(api.NewStrictHandler(nil, nil), api.StdHTTPServerOptions{BaseRouter: apiRoutes})
	signer.HandlerWithOptions(signer.NewStrictHandler(nil, nil), signer.StdHTTPServerOptions{BaseRouter: signerRoutes})
	for name, c := range map[string]struct {
		registered patterns
		spec       *openapi3.T
	}{"the API": {apiRoutes, routed}, "the signer's": {signerRoutes, signerSpec}} {
		known := specPatterns(c.spec)
		if len(c.registered) == 0 || len(c.registered) != len(known) {
			t.Errorf("%s: %d routes registered, %d in the spec", name, len(c.registered), len(known))
		}
		for p := range c.registered {
			if !known[p] {
				t.Errorf("%s registers %q, which the spec doesn't name", name, p)
			}
		}
	}
}
