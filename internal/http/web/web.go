// Package web serves the server-rendered dashboard (Go templates + htmx).
package web

import (
	"bytes"
	"embed"
	"encoding/base64"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/http/httpx"
	"github.com/vikramrao1994/hookrelay/internal/platform/ratelimit"
	"github.com/vikramrao1994/hookrelay/internal/service"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

const (
	sessionCookie = "hookrelay_session"
	flashCookie   = "hookrelay_flash"
)

// SystemInfo is displayed on the settings page.
type SystemInfo struct {
	Version          string
	Env              string
	Workers          int
	RetentionDays    int
	MaxBodyBytes     int64
	SigTolerance     time.Duration
	SSRFAllow        []string
	IngestRateLimit  string
	DatabaseMaxConns int32
}

// Web holds dashboard dependencies.
type Web struct {
	Svc          *service.Service
	Log          *slog.Logger
	BaseURL      *url.URL
	CookieSecure bool
	LoginLimiter *ratelimit.Limiter
	Info         SystemInfo
	OnWork       func()

	pages map[string]*template.Template
}

// Init parses templates. It must be called before Routes.
func (wb *Web) Init() error {
	layout, err := template.New("").Funcs(funcs).ParseFS(templateFS, "templates/_*.html")
	if err != nil {
		return err
	}
	files, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil {
		return err
	}
	wb.pages = map[string]*template.Template{}
	for _, f := range files {
		name := path.Base(f)
		if strings.HasPrefix(name, "_") {
			continue
		}
		t, err := template.Must(layout.Clone()).ParseFS(templateFS, f)
		if err != nil {
			return err
		}
		wb.pages[strings.TrimSuffix(name, ".html")] = t
	}
	return nil
}

// Routes registers dashboard handlers.
func (wb *Web) Routes(mux *http.ServeMux) {
	static, _ := fs.Sub(staticFS, "static")
	fileServer := http.StripPrefix("/static/", http.FileServerFS(static))
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		fileServer.ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/static/favicon.svg", http.StatusMovedPermanently)
	})

	mux.HandleFunc("GET /login", wb.loginPage)
	mux.Handle("POST /login", httpx.RateLimit(wb.LoginLimiter, httpx.ByClientIP, wb.loginLimited)(http.HandlerFunc(wb.loginSubmit)))
	mux.Handle("POST /logout", wb.auth(wb.logout))

	h := func(pattern string, fn handlerFunc) { mux.Handle(pattern, wb.auth(fn)) }
	h("GET /{$}", wb.overview)

	h("GET /sources", wb.sourcesList)
	h("GET /sources/new", wb.sourceNew)
	h("POST /sources", wb.sourceCreate)
	h("GET /sources/{id}", wb.sourceDetail)
	h("GET /sources/{id}/edit", wb.sourceEdit)
	h("POST /sources/{id}", wb.sourceUpdate)
	h("POST /sources/{id}/toggle", wb.sourceToggle)
	h("POST /sources/{id}/rotate", wb.sourceRotate)
	h("POST /sources/{id}/delete", wb.sourceDelete)

	h("GET /destinations", wb.destinationsList)
	h("GET /destinations/new", wb.destinationNew)
	h("POST /destinations", wb.destinationCreate)
	h("GET /destinations/{id}", wb.destinationDetail)
	h("GET /destinations/{id}/edit", wb.destinationEdit)
	h("POST /destinations/{id}", wb.destinationUpdate)
	h("POST /destinations/{id}/toggle", wb.destinationToggle)
	h("POST /destinations/{id}/rotate", wb.destinationRotate)
	h("POST /destinations/{id}/test", wb.destinationTest)
	h("POST /destinations/{id}/delete", wb.destinationDelete)

	h("GET /events", wb.eventsList)
	h("GET /events/{id}", wb.eventDetail)
	h("POST /events/{id}/replay", wb.eventReplay)

	h("GET /deliveries", wb.deliveriesList)
	h("GET /deliveries/{id}", wb.deliveryDetail)
	h("POST /deliveries/{id}/replay", wb.deliveryReplay)
	h("POST /deliveries/replay", wb.deliveriesBulkReplay)

	h("GET /settings", wb.settings)
	h("POST /settings/password", wb.changePassword)
	h("POST /settings/tokens", wb.createToken)
	h("POST /settings/tokens/{id}/delete", wb.revokeToken)
	h("POST /settings/users", wb.createUser)
	h("POST /settings/users/{id}/role", wb.setUserRole)
	h("POST /settings/users/{id}/delete", wb.deleteUser)

	mux.Handle("GET /", wb.auth(func(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
		return domain.ErrNotFound
	}))
}

type handlerFunc func(http.ResponseWriter, *http.Request, *domain.Principal) error

// auth requires a session; unsafe methods also require a valid CSRF token
// and a same-origin request.
func (wb *Web) auth(fn handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p *domain.Principal
		if c, err := r.Cookie(sessionCookie); err == nil {
			p, err = wb.Svc.AuthenticateSession(r.Context(), c.Value)
			if err != nil && !errors.Is(err, domain.ErrUnauthorized) {
				wb.renderError(w, r, nil, err)
				return
			}
		}
		if p == nil {
			wb.clearCookie(w, sessionCookie)
			target := "/login"
			if r.Method == http.MethodGet && r.URL.Path != "/" {
				target += "?next=" + url.QueryEscape(r.URL.RequestURI())
			}
			if httpx.IsHTMX(r) {
				w.Header().Set("HX-Redirect", target)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		if !httpx.IsSafeMethod(r.Method) {
			token := r.Header.Get("X-CSRF-Token")
			if token == "" {
				token = r.PostFormValue("csrf_token")
			}
			if !httpx.SameOrigin(r, wb.BaseURL) || !httpx.CSRFValid(p, token) {
				wb.renderError(w, r, p, errCSRF)
				return
			}
		}
		r = r.WithContext(httpx.WithPrincipal(r.Context(), p))
		if err := fn(w, r, p); err != nil {
			wb.renderError(w, r, p, err)
		}
	})
}

var errCSRF = errors.New("csrf")

// page is the data passed to every template.
type page struct {
	Title     string
	Nav       string
	User      *domain.Principal
	CSRF      string
	Flash     *flash
	RequestID string
	Data      any
	Query     url.Values
	Path      string
}

type flash struct {
	Kind    string // success | error
	Message string
}

func (wb *Web) newPage(w http.ResponseWriter, r *http.Request, p *domain.Principal, title, nav string, data any) *page {
	pg := &page{Title: title, Nav: nav, User: p, Data: data, Query: r.URL.Query(), Path: r.URL.Path,
		RequestID: httpx.RequestID(r.Context())}
	if p != nil {
		pg.CSRF = p.CSRFToken
	}
	if c, err := r.Cookie(flashCookie); err == nil {
		if b, err := base64.RawURLEncoding.DecodeString(c.Value); err == nil {
			kind, msg, _ := strings.Cut(string(b), "|")
			pg.Flash = &flash{Kind: kind, Message: msg}
		}
		wb.clearCookie(w, flashCookie)
	}
	return pg
}

func (wb *Web) render(w http.ResponseWriter, r *http.Request, status int, name, block string, pg *page) {
	t, ok := wb.pages[name]
	if !ok {
		wb.Log.Error("unknown template", "template", name)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if block == "" {
		block = "layout"
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, block, pg); err != nil {
		httpx.Logger(r.Context(), wb.Log).Error("template render failed", "template", name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "HX-Request")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// renderPage renders a full page, or only the "results" block for htmx
// requests that target #results (filters and pagination).
func (wb *Web) renderPage(w http.ResponseWriter, r *http.Request, name string, pg *page) {
	block := ""
	if httpx.IsHTMX(r) && r.Header.Get("HX-Target") == "results" {
		block = "results"
	}
	wb.render(w, r, http.StatusOK, name, block, pg)
}

func (wb *Web) setFlash(w http.ResponseWriter, kind, msg string) {
	http.SetCookie(w, &http.Cookie{Name: flashCookie, Value: base64.RawURLEncoding.EncodeToString([]byte(kind + "|" + msg)),
		Path: "/", MaxAge: 60, HttpOnly: true, Secure: wb.CookieSecure, SameSite: http.SameSiteLaxMode})
}

func (wb *Web) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
		Secure: wb.CookieSecure, SameSite: http.SameSiteLaxMode})
}

// redirect sends the browser to target; htmx follows HX-Redirect.
func (wb *Web) redirect(w http.ResponseWriter, r *http.Request, target string) {
	if httpx.IsHTMX(r) {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// back redirects to the Referer when it is a same-origin path.
func (wb *Web) back(w http.ResponseWriter, r *http.Request, fallback string) {
	if ref, err := url.Parse(r.Referer()); err == nil && ref.Path != "" && (ref.Host == "" || ref.Host == wb.BaseURL.Host) {
		target := ref.Path
		if ref.RawQuery != "" {
			target += "?" + ref.RawQuery
		}
		wb.redirect(w, r, target)
		return
	}
	wb.redirect(w, r, fallback)
}

type errorData struct {
	Status  int
	Message string
}

func (wb *Web) renderError(w http.ResponseWriter, r *http.Request, p *domain.Principal, err error) {
	status, msg, _ := httpx.StatusFor(err)
	if errors.Is(err, errCSRF) {
		status, msg = http.StatusForbidden, "Your session form token is missing or expired. Reload the page and try again."
	}
	if status >= 500 {
		httpx.Logger(r.Context(), wb.Log).Error("dashboard request failed", "error", err)
	}
	if httpx.IsHTMX(r) {
		// Surface the error as a toast without replacing page content.
		w.Header().Set("HX-Reswap", "none")
		w.Header().Set("HX-Trigger", `{"hookrelay:toast":{"kind":"error","message":`+jsonString(msg)+`}}`)
		w.WriteHeader(status)
		return
	}
	pg := wb.newPage(w, r, p, http.StatusText(status), "", errorData{Status: status, Message: msg})
	wb.render(w, r, status, "error", "", pg)
}
