package api

import (
	_ "embed"
	"encoding/json"
	"sync"

	"github.com/getkin/kin-openapi/openapi3"
)

//go:generate go tool oapi-codegen -config oapi-codegen.yaml openapi.yaml
//go:generate go tool oapi-codegen -config signer/oapi-codegen.yaml signer/openapi.yaml

// Source is openapi.yaml as written. The generated GetSpec renames operations to Go's
// taste; what is published keeps the spec's own names.
//
//go:embed openapi.yaml
var Source []byte

// Spec is the published spec, parsed and checked once, and shared: read it, never change it.
var Spec = sync.OnceValues(func() (*openapi3.T, error) {
	spec, err := openapi3.NewLoader().LoadFromData(Source)
	if err != nil {
		return nil, err
	}
	return spec, spec.Validate(openapi3.NewLoader().Context)
})

// SpecJSON is the published spec as JSON.
var SpecJSON = sync.OnceValues(func() ([]byte, error) {
	spec, err := Spec()
	if err != nil {
		return nil, err
	}
	return json.Marshal(spec)
})

// Routed is GetSpec's spec, named as the generated server names its operations, parsed
// once and shared: read it, never change it.
var Routed = sync.OnceValues(GetSpec)
