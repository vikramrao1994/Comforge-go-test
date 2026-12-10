package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/http/httpx"
	"github.com/vikramrao1994/hookrelay/internal/service"
)

type loginData struct {
	Email string
	Next  string
	Error string
}

// safeNext accepts only local absolute paths, preventing open redirects.
func safeNext(s string) string {
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/\\") || strings.ContainsAny(s, "\r\n") {
		return "/"
	}
	return s
}

func (wb *Web) loginPage(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if _, err := wb.Svc.AuthenticateSession(r.Context(), c.Value); err == nil {
			http.Redirect(w, r, safeNext(r.URL.Query().Get("next")), http.StatusSeeOther)
			return
		}
	}
	pg := wb.newPage(w, r, nil, "Sign in", "", loginData{Next: safeNext(r.URL.Query().Get("next"))})
	wb.render(w, r, http.StatusOK, "login", "", pg)
}

func (wb *Web) loginLimited(w http.ResponseWriter, r *http.Request) {
	pg := wb.newPage(w, r, nil, "Sign in", "", loginData{Email: r.PostFormValue("email"), Next: safeNext(r.PostFormValue("next")),
		Error: "Too many sign-in attempts. Wait a minute and try again."})
	wb.render(w, r, http.StatusTooManyRequests, "login", "", pg)
}

func (wb *Web) loginSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	email, pw, next := r.PostFormValue("email"), r.PostFormValue("password"), safeNext(r.PostFormValue("next"))
	if !httpx.SameOrigin(r, wb.BaseURL) {
		http.Error(w, "cross-origin request rejected", http.StatusForbidden)
		return
	}
	token, _, err := wb.Svc.Login(r.Context(), email, pw, httpx.ClientIP(r.Context()), r.UserAgent())
	if err != nil {
		msg := "Invalid email or password."
		status := http.StatusUnauthorized
		if !errors.Is(err, service.ErrInvalidCredentials) {
			httpx.Logger(r.Context(), wb.Log).Error("login failed", "error", err)
			msg, status = "Sign-in is temporarily unavailable. Try again shortly.", http.StatusServiceUnavailable
		} else {
			httpx.Logger(r.Context(), wb.Log).Info("failed sign-in attempt", "client_ip", httpx.ClientIP(r.Context()))
		}
		pg := wb.newPage(w, r, nil, "Sign in", "", loginData{Email: email, Next: next, Error: msg})
		wb.render(w, r, status, "login", "", pg)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", HttpOnly: true, Secure: wb.CookieSecure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(wb.Svc.Options().SessionTTL.Seconds())})
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (wb *Web) logout(w http.ResponseWriter, r *http.Request, _ *domain.Principal) error {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if err := wb.Svc.Logout(r.Context(), c.Value); err != nil {
			return err
		}
	}
	wb.clearCookie(w, sessionCookie)
	wb.redirect(w, r, "/login")
	return nil
}
