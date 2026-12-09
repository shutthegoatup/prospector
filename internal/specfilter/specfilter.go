// Package specfilter checks requests against an OpenAPI spec with kin-openapi's
// openapi3filter, by the route http.ServeMux matched.
package specfilter

import (
	"mime"
	"net/http"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
)

// Requests returns middleware that checks each request against the operation whose
// pattern, METHOD and spec path, matched it, and hands any it refuses to refuse.
// Requests ServeMux routed by a pattern the spec doesn't name pass unchecked.
func Requests(spec *openapi3.T, refuse func(http.ResponseWriter, *http.Request, error)) func(http.Handler) http.Handler {
	routes := map[string]*routers.Route{}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			routes[method+" "+path] = &routers.Route{Spec: spec, Path: path, PathItem: item, Method: method, Operation: op}
		}
	}
	// Who may call is the server's to decide, and a missing query default stays missing.
	options := openapi3filter.Options{
		AuthenticationFunc:      openapi3filter.NoopAuthenticationFunc,
		SkipSettingDefaults:     true,
		SchemaValidationOptions: []openapi3.SchemaValidationOption{openapi3.WithJSONSchema2020Cache(&openapi3.JSONSchema2020Cache{})},
	}
	// kin reads a body whole to check it, so only JSON is checked: an uploaded file isn't.
	asFile := options
	asFile.ExcludeRequestBody = true
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route := routes[r.Pattern]
			if route == nil {
				next.ServeHTTP(w, r)
				return
			}
			params := map[string]string{}
			for _, p := range route.Operation.Parameters {
				if p.Value != nil && p.Value.In == openapi3.ParameterInPath {
					params[p.Value.Name] = r.PathValue(p.Value.Name)
				}
			}
			for _, p := range route.PathItem.Parameters {
				if p.Value != nil && p.Value.In == openapi3.ParameterInPath {
					params[p.Value.Name] = r.PathValue(p.Value.Name)
				}
			}
			opts, checked := &options, r
			if body := route.Operation.RequestBody; body != nil && body.Value != nil {
				switch {
				case !takesJSON(body.Value):
					opts = &asFile
				case len(body.Value.Content) == 1 && mediaType(r) != "application/json":
					// The server reads a JSON operation's body as JSON whatever it is labelled,
					// as agents' clients have long relied on.
					checked = r.Clone(r.Context())
					checked.Header.Set("Content-Type", "application/json")
				}
			}
			err := openapi3filter.ValidateRequest(r.Context(), &openapi3filter.RequestValidationInput{
				Request: checked, PathParams: params, Route: route, Options: opts,
			})
			// kin hands the body it read back to the request it was given.
			r.Body = checked.Body
			if err != nil {
				refuse(w, r, Refusal{err})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Refusal is what openapi3filter found wrong, said on one line: kin follows the line
// with the schema and the value it was given, which a client has no need of back.
type Refusal struct{ err error }

func (r Refusal) Error() string {
	line, _, _ := strings.Cut(r.err.Error(), "\n")
	return line
}

func (r Refusal) Unwrap() error { return r.err }

func mediaType(r *http.Request) string {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return mt
}

func takesJSON(body *openapi3.RequestBody) bool {
	for mediaType := range body.Content {
		if strings.HasSuffix(mediaType, "json") {
			return true
		}
	}
	return false
}
