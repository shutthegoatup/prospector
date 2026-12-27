package request

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/shutthegoatup/dues/overdue"
	"github.com/shutthegoatup/mayi"
	"github.com/shutthegoatup/mayi/problem"

	"github.com/shutthegoatup/prospector/api"

	"github.com/shutthegoatup/prospector/internal/say"
)

// Problem is an API error as RFC 9457 lays one out.
type Problem struct {
	Type   api.ProblemType `json:"type"`
	Title  string          `json:"title"`
	Status int             `json:"status"`
	Detail string          `json:"detail,omitempty"`
}

// ProblemTitles are the titles of the problems a client acts on, one for each type as
// RFC 9457 asks.
var ProblemTitles = map[api.ProblemType]*say.Text{
	api.ProblemTypeSignedOut:          say.New("Signed out"),
	api.ProblemTypeSessionLimited:     say.New("Signed in for another organisation"),
	api.ProblemTypeWrongLogin:         say.New("Wrong email or password"),
	api.ProblemTypeThrottled:          say.New("Slow down"),
	api.ProblemTypeLinkUsed:           say.New("Link no longer works"),
	api.ProblemTypeMustChangePassword: say.New("Choose your own password"),
	api.ProblemTypeSsoRequired:        say.New("Single sign-on required"),
	api.ProblemTypeClaimed:            say.New("Someone is working this company"),
	api.ProblemTypeAlreadyMarked:      say.New("Already marked"),
	api.ProblemTypeSignerOut:          say.New("Open the link again"),
	api.ProblemTypeCodeNeeded:         say.New("Enter the emailed code first"),
}

func WriteProblem(w http.ResponseWriter, r *http.Request, status int, detail say.Sayer) {
	WriteTyped(w, r, status, api.ProblemTypeUntyped, detail)
}

// WriteTyped answers with a Problem in r's language, which RFC 9457 lets its title and
// detail be.
func WriteTyped(w http.ResponseWriter, r *http.Request, status int, kind api.ProblemType, detail say.Sayer) {
	lang := speaking(w, r)
	title := http.StatusText(status)
	if t, ok := ProblemTitles[kind]; ok {
		title = t.In(lang)
	} else {
		kind = api.ProblemTypeUntyped
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(Problem{Type: kind, Title: title, Status: status, Detail: detail.In(lang)}); err != nil {
		log.Print(err)
	}
}

// Refused is an error about something the caller may not do, whatever it sends.
type Refused struct{ *say.Text }

// Typed is a refusal a client acts on by its type rather than by reading it.
type Typed struct {
	Status int
	Kind   api.ProblemType
	*say.Text
	// Retry is the seconds to wait, for a throttled one.
	Retry int
}

// Throttled is a refusal to try again for seconds.
func Throttled(seconds int) Typed {
	return Typed{Status: http.StatusTooManyRequests, Kind: api.ProblemTypeThrottled, Text: say.Errorf("too many attempts: try again in %d seconds", seconds), Retry: seconds}
}

// Elsewhere is a failure of another server's, such as a sign-in provider that couldn't
// be reached, worded by the handler for whoever asked: theirs to know, and not ours.
type Elsewhere struct{ Err error }

func (e Elsewhere) Error() string { return e.Err.Error() }
func (e Elsewhere) Unwrap() error { return e.Err }

// WantsPage is a person's browser opening a page or submitting a form, as opposed to
// the page script, the CLI or an agent, which read an error as plain text.
func WantsPage(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/html") && !HasKey(r)
}

// ForAPI is a call to the API, which is answered with a Problem whatever goes wrong.
func ForAPI(r *http.Request) bool {
	return strings.Contains(r.URL.Path, "/api/v1/")
}

// RefuseAs answers an API call with a Problem, and anything else as text, which a
// browser is shown as a page.
func RefuseAs(w http.ResponseWriter, r *http.Request, status int, text string) {
	if ForAPI(r) {
		WriteProblem(w, r, status, say.New(text))
		return
	}
	http.Error(w, text, status)
}

// HasKey is a request carrying an API key. A browser never attaches a Bearer header by
// itself, unlike the Basic one it resends once a proxy in front has asked for it, so
// only Bearer can stand in for the checks that guard a signed-in browser.
func HasKey(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ")
}

var (
	readOnly = say.New("this organisation is behind on paying for its seats, so it can only be read: an owner can pay in Settings")
	locked   = say.New("this organisation is too far behind on paying for its seats to be opened: an owner can pay in Settings, or take its data out")
	noPlan   = say.New("this organisation has more members than its free seats and nothing paying for them, so it can only be read: an owner can start paying in Settings, or take members out until it is back to its free seats")
)

// Refusal is mayi's no, as the error a store or a handler answers with.
type Refusal struct{ mayi.Decision }

func (r Refusal) Error() string {
	if q := r.Quota(); r.Reason() == mayi.ReasonQuota {
		return fmt.Sprintf("the %s limit of %d is reached", q.Name, q.HardLimit)
	}
	return r.String()
}

// Allowed is nil for a yes, a Refusal for a no, and err where there was no answer.
func Allowed(d mayi.Decision, err error) error {
	if err != nil || d.Allowed() {
		return err
	}
	return Refusal{d}
}

// StandingText is why a standing at stage refused the request.
func StandingText(stage string) *say.Text {
	switch stage {
	case overdue.StageLocked:
		return locked
	case NoPlanStage:
		return noPlan
	}
	return readOnly
}

// NoPlanStage names the standing of an organisation past its free seats with nothing
// paying for them. Package seats, which this one can't import, names its stage by it.
const NoPlanStage = "no_plan"

// WriteRefusal answers with a refusal that paying would lift, as mayi writes one, worded
// in r's language.
func WriteRefusal(w http.ResponseWriter, r *http.Request, no Refusal) {
	lang := speaking(w, r)
	p := problem.Problem{Decision: no.Decision}
	switch no.Reason() {
	case mayi.ReasonQuota:
		p.Detail = say.Errorf("this organisation's %d free seats are taken: an owner can start paying for more seats in Settings", no.Quota().HardLimit).In(lang)
	case mayi.ReasonStanding:
		p.Detail = StandingText(no.Stage()).In(lang)
	case mayi.ReasonRBAC, mayi.ReasonEntitlement:
		// Roles are refused before an operation runs, and nothing here needs a feature.
	}
	p.ServeHTTP(w, r)
}
