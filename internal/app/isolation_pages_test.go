package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/mailer"
	"github.com/shutthegoatup/prospector/internal/store"
)

// sourceFiles are the package's own, without tests or generated templates.
func sourceFiles(t *testing.T) (names []string) {
	t.Helper()
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if n := f.Name(); strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") && !strings.HasSuffix(n, "_templ.go") {
			names = append(names, n)
		}
	}
	return names
}

// specRefused is how a body the spec doesn't allow is refused, before any handler sees it.
var specRefused = regexp.MustCompile(`^(?:bad request body: )?request body has an error`)

var pathParam = regexp.MustCompile(`\{(?:[a-z_]+)\}`)

// bodySchemas are the JSON bodies the changes take, by method and path as orgRoutes gives them.
var bodySchemas = sync.OnceValue(func() map[string]*openapi3.Schema {
	spec, err := api.Spec()
	if err != nil {
		panic(err)
	}
	out := map[string]*openapi3.Schema{}
	for path, item := range spec.Paths.Map() {
		path = strings.Replace(pathParam.ReplaceAllString(path, "{id}"), "/o/{id}/", "/o/{org}/", 1)
		for method, op := range item.Operations() {
			if op.RequestBody == nil || op.RequestBody.Value == nil {
				continue
			}
			if media := op.RequestBody.Value.Content.Get("application/json"); media != nil && media.Schema != nil {
				out[method+" "+path] = media.Schema.Value
			}
		}
	}
	return out
})

// fitBody holds a body to what its operation's schema lets through, so it reaches the
// handler: only the fields the schema names, every one it requires, each of its type, and
// one with choices one of them. A list of objects is left out unless it must be sent,
// then sent empty.
func fitBody(body map[string]any, schema *openapi3.Schema, word string) {
	if schema == nil || len(schema.Properties) == 0 {
		return
	}
	for _, name := range schema.Required {
		if _, sent := body[name]; !sent {
			body[name] = word
		}
	}
	for name, v := range body {
		prop := schema.Properties[name]
		if prop == nil || prop.Value == nil {
			delete(body, name)
			continue
		}
		p := prop.Value
		switch _, isBool := v.(bool); {
		case len(p.Enum) > 0:
			if !slices.Contains(p.Enum, v) {
				body[name] = p.Enum[0]
			}
		case p.Type.Includes("boolean") && !isBool:
			body[name] = true
		case p.Type.Includes("integer") || p.Type.Includes("number"):
			if _, isNumber := v.(int); !isNumber {
				body[name] = 1
			}
		case p.Type.Includes("string"):
			if _, isText := v.(string); !isText {
				body[name] = word
			}
		case p.Type.Includes("object") && len(p.Properties) > 0:
			inner, _ := v.(map[string]any)
			if inner == nil {
				inner = map[string]any{}
			}
			fitBody(inner, p, word)
			body[name] = inner
		case p.Type.Includes("array") && p.Items != nil && p.Items.Value != nil && p.Items.Value.Type.Includes("object"):
			if slices.Contains(schema.Required, name) {
				body[name] = []any{}
			} else {
				delete(body, name)
			}
		case p.Type.Includes("array"):
			var choices []any
			if p.Items != nil && p.Items.Value != nil {
				choices = p.Items.Value.Enum
			}
			list, isList := v.([]string)
			switch {
			case len(choices) > 0 && (!isList || len(list) == 0 || !slices.Contains(choices, any(list[0]))):
				first, _ := choices[0].(string)
				body[name] = []string{first}
			case !isList:
				body[name] = []string{word}
			}
		}
	}
}

// orgRoutes reads every read and every change of an organisation's out of the API's
// spec, so an operation added later is tried without anyone remembering to list it. The
// pages themselves are one shell that shows nothing until it reads the API. A change
// is its method and path.
func orgRoutes(t *testing.T) (gets, posts []string) {
	t.Helper()
	spec, err := api.Spec()
	if err != nil {
		t.Fatal(err)
	}
	for path, item := range spec.Paths.Map() {
		if !strings.HasPrefix(path, "/o/{org}/") {
			continue
		}
		path = strings.Replace(pathParam.ReplaceAllString(path, "{id}"), "/o/{id}/", "/o/{org}/", 1)
		// Operations for keys alone aren't a page's or a form's; another organisation's key
		// is refused before them (TestAnAgentsReadsAnswerAsTheyAlwaysHave and the writes').
		if item.Get != nil && sessionAllowed(item.Get) {
			gets = append(gets, path)
		}
		for method, op := range map[string]*openapi3.Operation{"POST": item.Post, "PUT": item.Put, "PATCH": item.Patch, "DELETE": item.Delete} {
			if op != nil && sessionAllowed(op) {
				posts = append(posts, method+" "+path)
			}
		}
	}
	slices.Sort(posts)
	return gets, posts
}

// bodyFields is every field a JSON body can carry anywhere in the package, and
// whether it is read as a number, as text or as a yes-or-no. A name read both as a
// number and as text is in both.
func bodyFields(t *testing.T) (numbers, texts, flags, lists map[string]bool) {
	t.Helper()
	numbers, texts, flags, lists = map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	fset := token.NewFileSet()
	for _, name := range append(sourceFiles(t), "../../api/api.gen.go") {
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			f, ok := n.(*ast.Field)
			if !ok || f.Tag == nil {
				return true
			}
			tag := regexp.MustCompile(`json:"([a-z_]+)`).FindStringSubmatch(f.Tag.Value)
			if tag == nil {
				return true
			}
			kind := f.Type
			if star, ok := kind.(*ast.StarExpr); ok {
				kind = star.X
			}
			if list, ok := kind.(*ast.ArrayType); ok {
				if of, ok := list.Elt.(*ast.Ident); ok && of.Name == "string" {
					lists[tag[1]] = true
				}
			}
			if id, ok := kind.(*ast.Ident); ok {
				switch id.Name {
				case "int64", "int", "float64":
					numbers[tag[1]] = true
				case "string":
					texts[tag[1]] = true
				case "bool":
					flags[tag[1]] = true
				default:
					// The API's own kinds of text, such as a role or a step.
					if id.Obj != nil {
						if spec, ok := id.Obj.Decl.(*ast.TypeSpec); ok {
							if under, ok := spec.Type.(*ast.Ident); ok && under.Name == "string" {
								texts[tag[1]] = true
							}
						}
					}
				}
			}
			return true
		})
	}
	return numbers, texts, flags, lists
}

// formWords are tryWords and the choices a form checks before it looks anything up.
var formWords = append([]string{"new", "pursued", "renewal", "month", "year", "openai", "anthropic", "read", "owner", "sales", "hunter", "https://intruder.example"}, tryWords...)

// stopsShort are the changes that never answer yes to these bodies, and why: each is
// refused for what it was sent before or after it looked for a row, which the test
// can't tell apart.
var stopsShort = map[string]string{
	"PATCH /o/{org}/api/v1/contacts/1/deal":                 "takes only a deal's own fields, and every field is sent",
	"PATCH /o/{org}/api/v1/settings":                        "every text field is sent, and a site address is one",
	"POST /o/{org}/api/v1/access/evaluations":               "takes a list of checks, sent empty here; access_test.go asks about another organisation",
	"POST /o/{org}/api/v1/agents":                           "the same word is never both a kind of agent and its address",
	"POST /o/{org}/api/v1/agreements/1/recipients":          "names a contact or a member, and both are sent",
	"POST /o/{org}/api/v1/agreements/1/send":                "needs a mail server to send through",
	"POST /o/{org}/api/v1/agreements/1/recipients/1/resend": "needs a mail server to send through",
	"POST /o/{org}/api/v1/campaigns":                        "the same word is never both a kind and an audience",
	"POST /o/{org}/api/v1/campaigns/1/resume":               "needs a mail server to send through",
	"POST /o/{org}/api/v1/campaigns/1/send":                 "needs a mail server to send through",
	"POST /o/{org}/api/v1/enquiries/1/replies":              "needs a mail server to send through",
	"POST /o/{org}/api/v1/mail-server/bounce-hook":          "needs this server's public https address for Postmark to post to",
	"POST /o/{org}/api/v1/onboardings/1/invites":            "needs a mail server to send through",
	"POST /o/{org}/api/v1/mail-server/test":                 "needs a mail server to send through",
	"POST /o/{org}/api/v1/me/password":                      "needs the current password",
	"POST /o/{org}/api/v1/subscriptions":                    "a price's period is a word no other field takes",
	"PUT /o/{org}/api/v1/agreements/1/document":             "takes a PDF, not JSON",
	"POST /o/{org}/api/v1/seats/subscription":               "needs a server that charges for seats, through Stripe; seats_test.go plays it through",
	"POST /o/{org}/api/v1/seats/card":                       "needs a server that charges for seats, through Stripe; seats_test.go plays it through",
	"POST /o/{org}/api/v1/seats/billing":                    "needs a server that charges for seats, through Stripe; seats_test.go plays it through",
}

// problemDetail is what an API refusal says, or the answer as it came when it isn't one.
func problemDetail(said string) string {
	var p struct{ Detail string }
	if json.Unmarshal([]byte(said), &p) == nil && p.Detail != "" {
		return p.Detail
	}
	return said
}

// looked matches a refusal that says the form went looking for a row and found none
// of this organisation's.
var looked = regexp.MustCompile(`^no \S+ |not found|isn't in this organisation|isn't listed|isn't going`)

func signInAs(t *testing.T, srv *httptest.Server, email, password string) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	res, err := signInWith(client, srv.URL, email, password)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("signing in as %s: %v %v", email, res, err)
	}
	res.Body.Close()
	return client
}

// The store's methods are tried in isolation_test.go. Some pages and forms ask the
// database themselves, so every one of them is tried here the same way: by the owner
// of a second organisation, with the first one's ids and what would find its rows.
func TestNoPageOrFormReachesIntoAnotherOrganisation(t *testing.T) {
	t.Parallel()
	gets, posts := orgRoutes(t)
	if len(gets) < 10 || len(posts) < 19 {
		t.Fatalf("found only %d reads and %d changes in the API spec: has the way it is read changed?", len(gets), len(posts))
	}
	var shown atomic.Int64
	t.Run("shares", func(t *testing.T) {
		for i := range isolationShares {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				shown.Add(int64(tryRoutesAsAnotherOrganisation(t, share(gets, i), share(posts, i))))
			})
		}
	})
	// The first organisation's own owner does see its rows on those pages, so not
	// seeing them as another means something.
	if shown.Load() < 20 {
		t.Fatalf("only %d of %d pages show the first organisation its own rows", shown.Load(), len(gets))
	}
}

// isolationShares is how many databases the isolation tests split their work across,
// each seeded alike, so the shares run at once.
const isolationShares = 4

// share is every isolationShares-th of all, from the i-th.
func share[T any](all []T, i int) []T {
	var out []T
	for j := i; j < len(all); j += isolationShares {
		out = append(out, all[j])
	}
	return out
}

// tryRoutesAsAnotherOrganisation tries the routes on a database of its own, and
// answers how many of the pages showed the first organisation its own rows.
func tryRoutesAsAnotherOrganisation(t *testing.T, gets, posts []string) int {
	s := tempStore(t)
	first := seedFirst(t, s)
	// A run still going, since stopping one only looks among those.
	if err := s.DB.Model(&store.AgentRun{}).Where("org_id = ?", first.ID).Update("status", store.RunWorking).Error; err != nil {
		t.Fatal(err)
	}
	before := holdings(t, s, first.ID)
	second := mustOrg(t, s, "beta")
	owner := must(s.CreateUser(t.Context(), "owner@beta.example", "Owner Two", "another long password"))
	if err := s.AddMember(t.Context(), second.ID, owner.ID, "owner", "", "Owner One"); err != nil {
		t.Fatal(err)
	}
	nowhere := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("no network in this test") })}
	app := New(s, Config{Outbound: nowhere, Later: func(func()) {},
		// Whatever domain is asked about shows the first organisation's token, so a check
		// that found its domain would verify it.
		TXT:  func(context.Context, string) ([]string, error) { return []string{theirs + " token"}, nil },
		Send: func(context.Context, mailer.Server, mailer.Message) error { return errors.New("no mail in this test") }})
	app.runs.Client = nowhere
	srv := httptest.NewServer(app.Routes())
	t.Cleanup(srv.Close)
	intruder := signInAs(t, srv, "owner@beta.example", "another long password")
	theirOwner := signInAs(t, srv, "owner@alpha.example", "a long enough password")

	unchanged := func(after string) {
		t.Helper()
		now := holdings(t, s, first.ID)
		for table, was := range before {
			if now[table] != was {
				t.Fatalf("%s, by another organisation's owner, changed the first one's %s:\nbefore %s\nafter  %s", after, table, was, now[table])
			}
		}
	}

	shown := 0
	for _, route := range gets {
		path := strings.ReplaceAll(route, "{id}", "1")
		path = strings.TrimSuffix(path, "{$}")
		for _, query := range []string{"", "?q=" + findable, "?f=review", "?f=details", "?closed=1", "?spam=1", "?stage=qualified",
			"?step=linkedin", "?segment=" + theirs, "?state=waiting", "?kind=other", "?page=2",
			"?filter=review", "?filter=details", "?filter=rejected", "?closed=true", "?spam=true", "?stage=research", "?task=1", "?company=1",
			"?url=https://www.linkedin.com/in/" + findable + "&name=" + findable} {
			if _, body := call(t, intruder, "GET", srv.URL+strings.Replace(path, "{org}", "beta", 1)+query, "", nil); strings.Contains(body, theirs) {
				t.Errorf("GET %s%s as another organisation's owner shows the first one's rows", route, query)
			}
		}
		// Their own address under the other organisation's name is refused whole.
		if code, body := call(t, intruder, "GET", srv.URL+strings.Replace(path, "{org}", "alpha", 1), "", nil); code != http.StatusNotFound || strings.Contains(body, theirs) {
			t.Errorf("GET %s in the first organisation, by someone who isn't in it: %d", route, code)
		}
		if _, body := call(t, theirOwner, "GET", srv.URL+strings.Replace(path, "{org}", "alpha", 1), "", nil); strings.Contains(body, theirs) {
			shown++
		}
	}
	unchanged("reading the pages")

	numbers, texts, flags, lists := bodyFields(t)
	for _, route := range posts {
		method, route, _ := strings.Cut(route, " ")
		schema := bodySchemas()[method+" "+route]
		route = strings.ReplaceAll(route, "{id}", "1")
		heard, answers := false, map[string]bool{}
		for _, word := range formWords {
			for _, preferNumbers := range []bool{true, false} {
				for _, yes := range []bool{true, false} {
					body := map[string]any{}
					for name := range flags {
						body[name] = yes
					}
					for name := range texts {
						if !numbers[name] || !preferNumbers {
							body[name] = word
						}
					}
					for name := range numbers {
						if !texts[name] || preferNumbers {
							body[name] = 1
						}
					}
					for name := range lists {
						if _, taken := body[name]; !taken {
							body[name] = []string{word}
						}
					}
					body["date"], body["next_date"], body["close_date"] = "2020-01-02", "2020-01-02", "2020-01-02"
					fitBody(body, schema, word)
					code, said := call(t, intruder, method, srv.URL+strings.Replace(route, "{org}", "beta", 1), "application/json", body)
					if specRefused.MatchString(problemDetail(said)) {
						t.Errorf("%s %s: the spec refused the body, so it never reached the form: %s", method, route, problemDetail(said))
					}
					if strings.Contains(said, theirs) {
						t.Errorf("%s %s as another organisation's owner answered with the first one's rows: %.200s", method, route, said)
					}
					answers[fmt.Sprintf("%d %.80s", code, strings.TrimSpace(problemDetail(said)))] = true
					// A yes, or a no that names the row it looked for, shows the form got as far as looking.
					if code < 300 || looked.MatchString(problemDetail(said)) {
						heard = true
					}
				}
			}
		}
		if !heard && stopsShort[method+" "+route] == "" {
			t.Errorf("%s %s was never answered with a yes, or a no naming the row it looked for, so nothing was learnt about it: "+
				"give formWords what it checks for, or name it in stopsShort with why. It answered: %v", method, route, slices.Sorted(maps.Keys(answers)))
		}
		if heard && stopsShort[method+" "+route] != "" {
			t.Errorf("%s %s is in stopsShort and did answer: take it out", method, route)
		}
		unchanged(method + " " + route)
		if code, _ := call(t, intruder, method, srv.URL+strings.Replace(route, "{org}", "alpha", 1), "application/json", map[string]any{"id": 1}); code != http.StatusNotFound {
			t.Errorf("%s %s in the first organisation, by someone who isn't in it: %d", method, route, code)
		}
	}
	unchanged("every form")

	for _, route := range posts {
		method, route, _ := strings.Cut(route, " ")
		schema := bodySchemas()[method+" "+route]
		route = strings.ReplaceAll(route, "{id}", "1")
		// Once more with the first organisation's own values, as its rows hold them, for
		// a form that finds a row by its text. The answer may say them back, so only what
		// changed is looked at.
		named := map[string]any{}
		for name := range texts {
			named[name] = theirs + " " + name
		}
		fitBody(named, schema, theirs)
		_, said := call(t, intruder, method, srv.URL+strings.Replace(route, "{org}", "beta", 1), "application/json", named)
		if specRefused.MatchString(problemDetail(said)) {
			t.Errorf("%s %s with the first organisation's own values: the spec refused the body, so it never reached the form: %s", method, route, problemDetail(said))
		}
		// What it says back of what it was sent isn't a leak; anything else of theirs is.
		for _, sent := range named {
			// A look-for list says back each line's name as the field it reads it into.
			if sent, isText := sent.(string); isText {
				said = strings.ReplaceAll(strings.ReplaceAll(said, sent, ""), store.AssetKey(sent), "")
			}
		}
		// A part of one, quoted back by a form that reads several from one field.
		said = strings.ReplaceAll(strings.ReplaceAll(said, `"`+theirs+`"`, ""), `\"`+theirs+`\"`, "")
		if strings.Contains(said, theirs) {
			t.Errorf("%s %s with the first organisation's own values answered with more of them: %.200s", method, route, said)
		}
		unchanged(method + " " + route + " with the first organisation's own values")
	}
	// None of that signed the visitor out, which would have made every answer after it a refusal.
	if code, body := call(t, intruder, "GET", srv.URL+"/o/beta/api/v1/nav", "", nil); code != http.StatusOK || !strings.Contains(body, `"slug":"beta"`) {
		t.Fatalf("the second organisation's owner is no longer signed in: %d", code)
	}
	return shown
}
