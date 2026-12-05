package app

import (
	"net/http"

	"github.com/shutthegoatup/prospector/internal/request"
)

// pickLanguage keeps the language asked for by opening one of the app's pages with
// ?lang=, until another is picked; an empty or unknown one forgets it. It answers with
// the language r is then in.
func (a *App) pickLanguage(w http.ResponseWriter, r *http.Request) string {
	q := r.URL.Query()
	if !q.Has(request.LangCookie) {
		return request.LanguageOf(r)
	}
	c := &http.Cookie{Name: request.LangCookie, Value: q.Get(request.LangCookie), Path: "/", MaxAge: 365 * 24 * 60 * 60, HttpOnly: true, Secure: a.Secure(r), SameSite: http.SameSiteLaxMode}
	if !request.Locales.Offers(c.Value) {
		c.Value, c.MaxAge = "", -1
	}
	http.SetCookie(w, c)
	return request.Spoken(r, c.Value, "")
}
