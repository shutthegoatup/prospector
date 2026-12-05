package apidoc

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/shutthegoatup/prospector/api"
)

const docViewFile = "../../web/src/site/apidoc.json"

// Every operation and schema in the spec reaches the reference, which the front end's
// tests check it draws.
func TestTheReferenceHasEveryOperationAndSchema(t *testing.T) {
	t.Parallel()
	spec, err := api.Spec()
	if err != nil {
		t.Fatal(err)
	}
	doc := Of(spec)
	paths := map[string]string{}
	for _, g := range doc.Groups {
		for _, o := range g.Ops {
			paths[o.ID] = o.Path
		}
	}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			if paths[op.OperationID] != path {
				t.Errorf("the reference lacks %s %s (%s)", method, path, op.OperationID)
			}
		}
	}
	schemas := map[string]bool{}
	for _, s := range doc.Schemas {
		schemas[s.Name] = true
	}
	for name := range spec.Components.Schemas {
		if !schemas[name] {
			t.Errorf("the reference lacks the %s schema", name)
		}
	}
}

// The /api reference is built from the spec as it is. Run with PROSPECTOR_WRITE_APIDOC=1
// to write it after changing api/openapi.yaml, then build web/.
func TestTheAPIReferenceIsBuiltFromTheSpec(t *testing.T) {
	t.Parallel()
	spec, err := api.Spec()
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.MarshalIndent(View(Of(spec)), "", " ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if os.Getenv("PROSPECTOR_WRITE_APIDOC") != "" {
		if err := os.WriteFile(docViewFile, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(docViewFile)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s is out of step with the spec: run PROSPECTOR_WRITE_APIDOC=1 go test -run TestTheAPIReferenceIsBuiltFromTheSpec, then npm run build", docViewFile)
	}
}

func TestTheServersAddressGoesIntoTheReference(t *testing.T) {
	t.Parallel()
	page := []byte(`<code>curl ` + Base + `/o/your-org/api/v1/today</code>`)
	if got := string(WithBase(page, `https://crm.example/"><b>`)); got != `<code>curl https://crm.example/&#34;&gt;&lt;b&gt;/o/your-org/api/v1/today</code>` {
		t.Errorf("%s", got)
	}
}
