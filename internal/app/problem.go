package app

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/say"
)

// problemPage turns a plain-text error on its way to a browser into a page that looks
// like the rest of the app, so handlers can keep calling http.Error.
type problemPage struct {
	http.ResponseWriter
	r       *http.Request
	started bool
	code    int
	text    bytes.Buffer
}

func (p *problemPage) Unwrap() http.ResponseWriter { return p.ResponseWriter }

func (p *problemPage) WriteHeader(code int) {
	if p.started {
		return
	}
	p.started = true
	if code >= 400 && strings.HasPrefix(p.Header().Get("Content-Type"), "text/plain") {
		p.code = code
		return
	}
	p.ResponseWriter.WriteHeader(code)
}

func (p *problemPage) Write(b []byte) (int, error) {
	if !p.started {
		p.WriteHeader(http.StatusOK)
	}
	if p.code == 0 {
		return p.ResponseWriter.Write(b)
	}
	if p.text.Len() < 2048 {
		p.text.Write(b)
	}
	return len(b), nil
}

func (p *problemPage) finish() {
	if p.code == 0 {
		return
	}
	p.Header().Del("Content-Length")
	title, message := problemText(request.LanguageOf(p.r), p.code, p.text.String())
	writeShell(p.ResponseWriter, request.LanguageOf(p.r), p.code, problemShown{"problem", p.code, title, message, "/"}, title+": "+message+"\n")
}

type problemShown struct {
	Page    string `json:"page"`
	Code    int    `json:"code"`
	Title   string `json:"title"`
	Message string `json:"message"`
	// Back is where the page's one button goes.
	Back string `json:"back"`
}

// problemText is the title and message of the page for a browser's request answered
// with code and text, in lang: the text is the handler's, already in it.
func problemText(lang string, code int, text string) (title, message string) {
	message = strings.TrimSpace(text)
	if first, size := utf8.DecodeRuneInString(message); size > 0 {
		message = string(unicode.ToUpper(first)) + message[size:]
	}
	if last, _ := utf8.DecodeLastRuneInString(message); message != "" && !unicode.Is(unicode.Sentence_Terminal, last) && last != '…' {
		message += "."
	}
	switch {
	case code == http.StatusNotFound:
		return say.New("Nothing here").In(lang), say.New("That page doesn't exist, or it belongs to an organisation you're not in.").In(lang)
	case code == http.StatusForbidden:
		return say.New("Not allowed").In(lang), message
	case code == http.StatusUnauthorized:
		return say.New("Signed out").In(lang), message
	case code == http.StatusTooManyRequests:
		return say.New("Slow down").In(lang), message
	case code >= 500:
		// The text may carry internals, so it stays in the plain-text response only.
		return say.New("Something went wrong").In(lang), say.New("The server couldn't finish that. Try again in a moment.").In(lang)
	}
	return say.New("That didn't work").In(lang), message
}

// SignInProblem is a sign-in through a provider that went wrong, said on a page of the
// server's own: its words never travel in an address, where anyone could write them.
func (a *App) SignInProblem(w http.ResponseWriter, r *http.Request, next string, code int, problem say.Sayer) {
	back := "/login"
	if next != "" {
		back += "?" + url.Values{"next": {identity.SafeNext(next)}}.Encode()
	}
	lang := request.LanguageOf(r)
	title := say.New("Couldn't sign in").In(lang)
	_, message := problemText(lang, http.StatusBadRequest, problem.In(lang))
	writeShell(w, lang, code, problemShown{"problem", code, title, message, back}, title+": "+message+"\n")
}

// Sentence is what a sign-in that failed with err tells the person.
func (a *App) Sentence(err error) say.Sayer {
	_, text := telling("single sign-on", err, http.StatusBadRequest)
	return text
}
