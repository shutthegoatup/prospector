package request

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"golang.org/x/text/language"

	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/web"
)

var localesJSON = web.Locales

// LocaleSet is what web/locales.json says: the language the app is written in, those
// it has been translated into, and pseudo-locales, which stretch and accent the source
// so that text left out of the catalogues stands out. A pseudo-locale is only ever
// chosen by name, never matched from a browser's languages.
type LocaleSet struct {
	Source     string   `json:"source"`
	Translated []string `json:"translated"`
	Pseudo     []string `json:"pseudo"`
}

var Locales = func() LocaleSet {
	var l LocaleSet
	if err := json.Unmarshal(localesJSON, &l); err != nil || l.Source == "" {
		panic("web/locales.json doesn't say what language the app is written in")
	}
	for _, p := range l.Pseudo {
		say.Pseudo(p)
	}
	return l
}()

func (l LocaleSet) Offers(lang string) bool {
	return lang == l.Source || slices.Contains(l.Translated, lang) || slices.Contains(l.Pseudo, lang)
}

// Speaks is whether lang is one a person can choose: the source or a translation, not
// a pseudo-locale, which is only for looking at the app with ?lang=.
func Speaks(lang string) bool {
	return lang == Locales.Source || slices.Contains(Locales.Translated, lang)
}

// Choose is the language to speak: one chosen if it is offered, otherwise the best of
// the browser's that the app has been translated into, otherwise fallback (an
// organisation's), otherwise the source.
func (l LocaleSet) Choose(chosen, acceptLanguage, fallback string) string {
	if l.Offers(chosen) {
		return chosen
	}
	if !l.Offers(fallback) {
		fallback = l.Source
	}
	wanted, _, err := language.ParseAcceptLanguage(acceptLanguage)
	if err != nil || len(wanted) == 0 {
		return fallback
	}
	have := append([]string{l.Source}, l.Translated...)
	tags := make([]language.Tag, len(have))
	for i, h := range have {
		tags[i] = language.Make(h)
	}
	_, i, confidence := language.NewMatcher(tags).Match(wanted...)
	if confidence == language.No {
		return fallback
	}
	return have[i]
}

const LangCookie = "lang"

// LanguageOf is the language to answer r in.
func LanguageOf(r *http.Request) string {
	fallback, _ := r.Context().Value(fallbackKey{}).(string)
	return LanguageFor(r, fallback)
}

type fallbackKey struct{}

// Outsider is r made on an organisation's behalf by someone outside it with no sign-in,
// such as a signer: answered, when they pick no language and their browser asks for
// none Prospector has, in lang, the one the organisation speaks to its customers.
func Outsider(r *http.Request, lang string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), fallbackKey{}, lang))
}

// LanguageFor is the language to answer r in: one picked with ?lang=, then the
// signed-in member's own, then the best of their browser's, then fallback, which is
// what an organisation speaks to its outsiders and, unless another is given, to its
// members.
func LanguageFor(r *http.Request, fallback string) string {
	picked := ""
	if c, err := r.Cookie(LangCookie); err == nil {
		picked = c.Value
	}
	return Spoken(r, picked, fallback)
}

func Spoken(r *http.Request, picked, fallback string) string {
	// Only a person has a language; a key's caller is answered by its own browser, if any.
	if q, ok := r.Context().Value(ReqKey{}).(*Req); ok && q.User != nil {
		if !Locales.Offers(picked) {
			picked = q.User.Language
		}
		if fallback == "" && q.Org != nil {
			fallback = q.Org.Settings.CustomerLanguage
		}
	}
	return Locales.Choose(picked, r.Header.Get("Accept-Language"), fallback)
}

// speaking stamps an answer with the language r is answered in, which varies with the
// request's own languages and the cookie that can choose one (RFC 9110 §8.5, §12.5.5).
func speaking(w http.ResponseWriter, r *http.Request) string {
	lang := LanguageOf(r)
	w.Header().Set("Content-Language", lang)
	w.Header().Add("Vary", "Accept-Language, Cookie")
	return lang
}

// OutsiderHeaders are for every page an outsider opens: a link in the address mustn't
// travel to another site in a Referer, and none of it belongs in a search index.
func OutsiderHeaders(w http.ResponseWriter) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("content-type", "text/html; charset=utf-8")
}

// PickLanguage keeps the language asked for by opening one of the app's pages with
// ?lang=, until another is picked; an empty or unknown one forgets it. It answers with
// the language r is then in. secure is whether the cookie may be sent only over https.
func PickLanguage(w http.ResponseWriter, r *http.Request, secure bool) string {
	q := r.URL.Query()
	if !q.Has(LangCookie) {
		return LanguageOf(r)
	}
	c := &http.Cookie{Name: LangCookie, Value: q.Get(LangCookie), Path: "/", MaxAge: 365 * 24 * 60 * 60, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode}
	if !Locales.Offers(c.Value) {
		c.Value, c.MaxAge = "", -1
	}
	http.SetCookie(w, c)
	return Spoken(r, c.Value, "")
}
