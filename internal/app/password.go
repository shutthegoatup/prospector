package app

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/shutthegoatup/prospector/internal/identity"
	"github.com/shutthegoatup/prospector/internal/store"
)

// safeNext keeps a post-login redirect on this site. Browsers drop tabs and newlines
// from a URL and read \ as /, so either could turn a path into //another.host.
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.ContainsFunc(next, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
		return "/"
	}
	return next
}

// passwordSignIn checks a password. wait is the seconds to hold off after too many
// attempts; device is set when this browser is new to the account, so its own attempts
// are counted apart from a stranger's.
func (a *Auth) passwordSignIn(r *http.Request, email, password string) (token string, u *store.User, device *http.Cookie, wait int, err error) {
	select {
	case hashSlots <- struct{}{}:
		defer func() { <-hashSlots }()
	case <-r.Context().Done():
		return "", nil, nil, 0, r.Context().Err()
	}
	who, known := identity.SignInBucket(email), false
	// A browser can hold two: one from when the cookie was kept to /login, which a
	// password change since has made worthless, and the one that took its place.
	for _, c := range r.CookiesNamed(deviceCookie) {
		if device, ok := a.Store.KnownDevice(email, c.Value); ok {
			who, known = device, true
			break
		}
	}
	if held := a.Logins.begin(who); held > 0 {
		return "", nil, nil, int(held.Seconds()) + 1, nil
	}
	token, u, err = a.Store.Login(email, password)
	// A failure that isn't a wrong password (the database, say) doesn't count against anyone.
	if err == nil || errors.Is(err, identity.ErrWrongLogin) {
		a.Logins.record(who, err == nil)
	}
	if err != nil {
		return "", nil, nil, 0, err
	}
	if !known {
		device = a.deviceCookie(r, u)
	}
	return token, u, device, 0, nil
}

// deviceCookie vouches for this browser to u's account.
func (a *Auth) deviceCookie(r *http.Request, u *store.User) *http.Cookie {
	return &http.Cookie{Name: deviceCookie, Value: newDeviceToken(u), Path: "/", HttpOnly: true, Secure: a.App.Secure(r),
		SameSite: http.SameSiteLaxMode, Expires: time.Now().Add(deviceLife)}
}

const passwordChanged = "Password changed. Your other sessions are signed out."

// passwordChange changes u's password, keeping the session r came with, and gives the
// device cookie the new password vouches for. wait is the seconds to hold off when there
// have been too many attempts.
func (a *Auth) passwordChange(r *http.Request, u *store.User, current, next string) (device *http.Cookie, wait int, err error) {
	keep := ""
	if c, err := r.Cookie(sessionCookie); err == nil {
		keep = c.Value
	}
	// Guessing the current password from a borrowed session is slowed like guessing at sign-in.
	select {
	case hashSlots <- struct{}{}:
		defer func() { <-hashSlots }()
	case <-r.Context().Done():
		return nil, 0, r.Context().Err()
	}
	// Counted apart from sign-in, so guesses made there by someone else don't hold this up.
	if held := a.Logins.begin(changeBucket(u)); held > 0 {
		return nil, int(held.Seconds()) + 1, nil
	}
	err = a.Store.ChangePassword(u, current, next, keep)
	if err == nil || errors.Is(err, identity.ErrWrongCurrent) {
		a.Logins.record(changeBucket(u), err == nil)
	}
	if err != nil {
		return nil, 0, err
	}
	// The old password vouched for this browser's device cookie; the new one does now.
	if changed, err := a.Store.UserByEmail(u.Email); err == nil {
		device = a.deviceCookie(r, changed)
	}
	return device, 0, nil
}
