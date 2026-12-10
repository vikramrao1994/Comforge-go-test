package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/app"
	"github.com/vikramrao1994/hookrelay/internal/config"
	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/platform/signature"
	"github.com/vikramrao1994/hookrelay/internal/service"
	"github.com/vikramrao1994/hookrelay/internal/testutil"
)

const origin = "http://hookrelay.test"

var ctx = context.Background()

type env struct {
	app *app.App
	srv *httptest.Server
}

func newEnv(t *testing.T, mutate func(*config.Config)) *env {
	t.Helper()
	a := testutil.App(t, mutate)
	srv := httptest.NewServer(a.Handler)
	t.Cleanup(srv.Close)
	if _, err := a.Service.BootstrapAdmin(ctx, "admin@example.com", "correct horse battery"); err != nil {
		t.Fatal(err)
	}
	return &env{app: a, srv: srv}
}

func (e *env) do(t *testing.T, method, path string, body io.Reader, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, body)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func (e *env) adminPrincipal(t *testing.T) *domain.Principal {
	_, p, err := e.app.Service.Login(ctx, "admin@example.com", "correct horse battery", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (e *env) token(t *testing.T, scope domain.Role) string {
	tok, err := e.app.Service.CreateAPIToken(ctx, e.adminPrincipal(t), "t", scope, 0)
	if err != nil {
		t.Fatal(err)
	}
	return tok.Token
}

func TestHealthReadinessAndMetrics(t *testing.T) {
	e := newEnv(t, nil)
	if r, _ := e.do(t, "GET", "/healthz", nil, nil); r.StatusCode != 200 {
		t.Fatalf("healthz %d", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", "/readyz", nil, nil); r.StatusCode != 503 {
		t.Fatalf("readyz must fail before workers start, got %d", r.StatusCode)
	}
	e.app.Start()
	if r, b := e.do(t, "GET", "/readyz", nil, nil); r.StatusCode != 200 {
		t.Fatalf("readyz %d %s", r.StatusCode, b)
	}
	r, b := e.do(t, "GET", "/metrics", nil, nil)
	if r.StatusCode != 200 || !bytes.Contains(b, []byte("hookrelay_queue_depth")) || !bytes.Contains(b, []byte("hookrelay_build_info")) {
		t.Fatalf("metrics: %d\n%s", r.StatusCode, b)
	}
	if r.Header.Get("X-Request-Id") == "" {
		t.Error("responses must carry a correlation id")
	}
}

func TestMetricsToken(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.MetricsToken = "scrape-secret" })
	if r, _ := e.do(t, "GET", "/metrics", nil, nil); r.StatusCode != 401 {
		t.Fatalf("unauthenticated metrics: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", "/metrics", nil, map[string]string{"Authorization": "Bearer scrape-secret"}); r.StatusCode != 200 {
		t.Fatalf("authenticated metrics: %d", r.StatusCode)
	}
}

func TestIngestHTTPBehaviour(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.MaxBodyBytes = 1024; c.IngestRate = 1; c.IngestBurst = 5 })
	src, _ := e.app.Service.CreateSource(ctx, &domain.Principal{Role: domain.RoleAdmin}, domain.SourceInput{Name: "s", Enabled: true})
	path := "/in/" + src.IngestToken
	body := []byte(`{"x":1}`)
	signed := func(b []byte, key string) map[string]string {
		h := map[string]string{"Content-Type": "application/json", "X-HookRelay-Signature": signature.Sign([]byte(src.Secret), b, time.Now())}
		if key != "" {
			h["Idempotency-Key"] = key
		}
		return h
	}
	r, b := e.do(t, "POST", path, bytes.NewReader(body), signed(body, "k1"))
	var ack struct {
		EventID   string `json:"event_id"`
		Duplicate bool   `json:"duplicate"`
	}
	_ = json.Unmarshal(b, &ack)
	if r.StatusCode != 202 || ack.Duplicate || !domain.ValidID("evt", ack.EventID) {
		t.Fatalf("accept: %d %s", r.StatusCode, b)
	}
	r, b = e.do(t, "POST", path, bytes.NewReader(body), signed(body, "k1"))
	var dup struct {
		EventID   string `json:"event_id"`
		Duplicate bool   `json:"duplicate"`
	}
	_ = json.Unmarshal(b, &dup)
	if r.StatusCode != 200 || !dup.Duplicate || dup.EventID != ack.EventID {
		t.Fatalf("duplicate: %d %s", r.StatusCode, b)
	}
	if r, _ := e.do(t, "POST", path, bytes.NewReader(body), map[string]string{"X-HookRelay-Signature": "t=1,v1=00"}); r.StatusCode != 401 {
		t.Errorf("bad signature: %d", r.StatusCode)
	}
	big := bytes.Repeat([]byte("a"), 2048)
	if r, _ := e.do(t, "POST", path, bytes.NewReader(big), signed(big, "")); r.StatusCode != 413 {
		t.Errorf("oversized: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", path, nil, nil); r.StatusCode != 405 {
		t.Errorf("GET: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "POST", "/in/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", bytes.NewReader(body), nil); r.StatusCode != 404 {
		t.Errorf("unknown source: %d", r.StatusCode)
	}
	// Admin credentials must not authenticate ingestion.
	tok := e.token(t, domain.RoleAdmin)
	if r, _ := e.do(t, "POST", path, bytes.NewReader(body), map[string]string{"Authorization": "Bearer " + tok}); r.StatusCode != 401 {
		t.Errorf("admin token accepted for ingestion: %d", r.StatusCode)
	}
	// Burst of 5 per source is now exhausted.
	var limited bool
	for i := 0; i < 5; i++ {
		if r, _ := e.do(t, "POST", path, bytes.NewReader(body), signed(body, "")); r.StatusCode == 429 {
			limited = r.Header.Get("Retry-After") != ""
			break
		}
	}
	if !limited {
		t.Error("rate limit not enforced with Retry-After")
	}
	_ = e.app.Service.SetSourceEnabled(ctx, &domain.Principal{Role: domain.RoleAdmin}, src.ID, false)
	time.Sleep(1100 * time.Millisecond) // refill one token
	if r, _ := e.do(t, "POST", path, bytes.NewReader(body), signed(body, "")); r.StatusCode != 403 {
		t.Errorf("disabled source: %d", r.StatusCode)
	}
}

func TestAPIAuthenticationAndAuthorization(t *testing.T) {
	e := newEnv(t, nil)
	create := `{"name":"src","signature_mode":"hookrelay"}`
	with := func(tok string) map[string]string {
		return map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + tok}
	}
	if r, _ := e.do(t, "GET", "/api/v1/sources", nil, nil); r.StatusCode != 401 || r.Header.Get("WWW-Authenticate") == "" {
		t.Errorf("anonymous: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", "/api/v1/sources", nil, with("hr_not-a-real-token")); r.StatusCode != 401 {
		t.Errorf("bogus token: %d", r.StatusCode)
	}
	ro := e.token(t, domain.RoleViewer)
	if r, _ := e.do(t, "GET", "/api/v1/sources", nil, with(ro)); r.StatusCode != 200 {
		t.Errorf("read-only GET: %d", r.StatusCode)
	}
	if r, b := e.do(t, "POST", "/api/v1/sources", strings.NewReader(create), with(ro)); r.StatusCode != 403 {
		t.Errorf("read-only POST: %d %s", r.StatusCode, b)
	}
	rw := e.token(t, domain.RoleAdmin)
	r, b := e.do(t, "POST", "/api/v1/sources", strings.NewReader(create), with(rw))
	if r.StatusCode != 201 || !bytes.Contains(b, []byte(`"signing_secret":"whsec_`)) {
		t.Fatalf("create: %d %s", r.StatusCode, b)
	}
	r, b = e.do(t, "GET", "/api/v1/sources/1", nil, with(rw))
	if r.StatusCode != 200 || bytes.Contains(b, []byte("signing_secret")) || bytes.Contains(b, []byte("ciphertext")) {
		t.Fatalf("secrets must only appear in the create response: %s", b)
	}
	if r, b := e.do(t, "POST", "/api/v1/sources", strings.NewReader(`{"name":""}`), with(rw)); r.StatusCode != 422 || !bytes.Contains(b, []byte(`"field":"name"`)) {
		t.Errorf("validation: %d %s", r.StatusCode, b)
	}
	if r, _ := e.do(t, "POST", "/api/v1/sources", strings.NewReader(`{"name":"x","bogus":1}`), with(rw)); r.StatusCode != 422 {
		t.Errorf("unknown fields must be rejected: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "POST", "/api/v1/sources", strings.NewReader(create), with(rw)); r.StatusCode != 409 {
		t.Errorf("duplicate name: %d", r.StatusCode)
	}
	if r, b := e.do(t, "POST", "/api/v1/destinations", strings.NewReader(`{"name":"meta","url":"http://169.254.169.254/latest"}`), with(rw)); r.StatusCode != 422 {
		t.Errorf("SSRF destination accepted: %d %s", r.StatusCode, b)
	}
	if r, _ := e.do(t, "GET", "/api/v1/nope", nil, with(rw)); r.StatusCode != 404 {
		t.Errorf("unknown endpoint: %d", r.StatusCode)
	}

	// Session cookies work for the API but require CSRF on writes.
	token, p, _ := e.app.Service.Login(ctx, "admin@example.com", "correct horse battery", "", "")
	cookie := map[string]string{"Cookie": "hookrelay_session=" + token, "Content-Type": "application/json", "Origin": origin}
	if r, _ := e.do(t, "POST", "/api/v1/sources", strings.NewReader(`{"name":"viacookie"}`), cookie); r.StatusCode != 403 {
		t.Errorf("cookie write without CSRF: %d", r.StatusCode)
	}
	cookie["X-CSRF-Token"] = p.CSRFToken
	if r, _ := e.do(t, "POST", "/api/v1/sources", strings.NewReader(`{"name":"viacookie"}`), cookie); r.StatusCode != 201 {
		t.Errorf("cookie write with CSRF: %d", r.StatusCode)
	}
}

// The full journey through the public HTTP surface: configure via the API,
// send a signed webhook, and observe the delivery reach the receiver.
func TestEndToEndDelivery(t *testing.T) {
	var got atomic.Pointer[http.Request]
	var gotBody atomic.Value
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody.Store(b)
		got.Store(r)
	}))
	defer receiver.Close()

	e := newEnv(t, nil)
	e.app.Start()
	tok := e.token(t, domain.RoleAdmin)
	auth := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + tok}

	_, b := e.do(t, "POST", "/api/v1/destinations", strings.NewReader(`{"name":"rx","url":"`+receiver.URL+`/hooks","headers":[{"name":"Authorization","value":"Bearer downstream"}]}`), auth)
	var dest struct {
		ID            int64  `json:"id"`
		SigningSecret string `json:"signing_secret"`
	}
	_ = json.Unmarshal(b, &dest)
	_, b = e.do(t, "POST", "/api/v1/sources", strings.NewReader(`{"name":"shop","destination_ids":[`+itoa(dest.ID)+`]}`), auth)
	var src struct {
		IngestURL     string `json:"ingest_url"`
		SigningSecret string `json:"signing_secret"`
	}
	_ = json.Unmarshal(b, &src)
	u, _ := url.Parse(src.IngestURL)

	payload := []byte(`{"type":"order.created","id":"ord_1"}`)
	r, b := e.do(t, "POST", u.Path, bytes.NewReader(payload), map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": "ord_1",
		"X-HookRelay-Signature": signature.Sign([]byte(src.SigningSecret), payload, time.Now()),
	})
	if r.StatusCode != 202 {
		t.Fatalf("ingest: %d %s", r.StatusCode, b)
	}
	testutil.Eventually(t, 10*time.Second, "receiver to get the webhook", func() bool { return got.Load() != nil })
	req := got.Load()
	if req.Header.Get("Authorization") != "Bearer downstream" || !bytes.Equal(gotBody.Load().([]byte), payload) {
		t.Fatalf("forwarded request wrong: %v", req.Header)
	}
	if err := signature.VerifyTimestamped(req.Header.Get("X-HookRelay-Signature"), payload, time.Now(), time.Minute, []byte(dest.SigningSecret)); err != nil {
		t.Fatalf("receiver could not verify signature: %v", err)
	}

	testutil.Eventually(t, 5*time.Second, "delivery recorded as succeeded", func() bool {
		_, b := e.do(t, "GET", "/api/v1/deliveries?status=succeeded", nil, auth)
		return bytes.Contains(b, []byte(`"status":"succeeded"`))
	})
	_, b = e.do(t, "GET", "/api/v1/stats/overview", nil, auth)
	if !bytes.Contains(b, []byte(`"events":1`)) || !bytes.Contains(b, []byte(`"succeeded":1`)) {
		t.Errorf("overview stats: %s", b)
	}
}

var csrfRe = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

// Critical dashboard interactions with a real browser-like client.
func TestDashboardFlows(t *testing.T) {
	e := newEnv(t, nil)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	post := func(path string, form url.Values, hdr map[string]string) *http.Response {
		req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	get := func(path string, hdr map[string]string) (*http.Response, string) {
		req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	// Unauthenticated access redirects to login (and htmx gets HX-Redirect).
	if r, _ := get("/events", nil); r.StatusCode != 303 || !strings.HasPrefix(r.Header.Get("Location"), "/login?next=%2Fevents") {
		t.Fatalf("anonymous: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if r, _ := get("/events", map[string]string{"HX-Request": "true"}); r.Header.Get("HX-Redirect") == "" {
		t.Error("htmx requests must get HX-Redirect")
	}

	// Wrong password, then login; open redirects are neutralised.
	if r := post("/login", url.Values{"email": {"admin@example.com"}, "password": {"nope nope nope"}}, nil); r.StatusCode != 401 {
		t.Fatalf("bad login: %d", r.StatusCode)
	}
	r := post("/login", url.Values{"email": {"admin@example.com"}, "password": {"correct horse battery"}, "next": {"//evil.example"}}, nil)
	if r.StatusCode != 303 || r.Header.Get("Location") != "/" {
		t.Fatalf("login: %d → %s", r.StatusCode, r.Header.Get("Location"))
	}
	var sess *http.Cookie
	for _, ck := range r.Cookies() {
		if ck.Name == "hookrelay_session" {
			sess = ck
		}
	}
	if sess == nil || !sess.HttpOnly || sess.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie attributes: %+v", sess)
	}

	_, page := get("/sources/new", nil)
	m := csrfRe.FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no CSRF token in form")
	}
	csrf := m[1]

	// Forms without a CSRF token, or from another origin, are rejected.
	if r := post("/sources", url.Values{"name": {"x"}}, nil); r.StatusCode != 403 {
		t.Errorf("missing CSRF: %d", r.StatusCode)
	}
	if r := post("/sources", url.Values{"name": {"x"}, "csrf_token": {csrf}}, map[string]string{"Origin": "https://evil.example"}); r.StatusCode != 403 {
		t.Errorf("cross-origin: %d", r.StatusCode)
	}

	// Validation errors re-render the form.
	if r := post("/sources", url.Values{"name": {""}, "csrf_token": {csrf}}, nil); r.StatusCode != 422 {
		t.Errorf("invalid form: %d", r.StatusCode)
	}
	// Creating a source shows the secret exactly once.
	r = post("/sources", url.Values{"name": {"Stripe"}, "signature_mode": {"hookrelay"}, "enabled": {"on"}, "csrf_token": {csrf}}, nil)
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != 200 || !strings.Contains(string(b), "whsec_") || !strings.Contains(string(b), "only time the secret is shown") {
		t.Fatalf("create source: %d", r.StatusCode)
	}
	_, detail := get("/sources/1", nil)
	if strings.Contains(detail, string(regexp.MustCompile(`whsec_[A-Za-z0-9_-]{20,}`).Find(b))) {
		t.Fatal("full secret visible on the detail page")
	}

	// htmx filter requests receive only the results fragment.
	_, frag := get("/sources?q=str", map[string]string{"HX-Request": "true", "HX-Target": "results"})
	if strings.Contains(frag, "<html") || !strings.Contains(frag, "Stripe") {
		t.Errorf("htmx partial wrong: %.200s", frag)
	}
	for _, p := range []string{"/", "/?window=7d", "/sources", "/destinations", "/events", "/deliveries?status=failed", "/settings", "/destinations/new"} {
		if r, body := get(p, nil); r.StatusCode != 200 || !strings.Contains(body, `id="main"`) {
			t.Errorf("GET %s: %d", p, r.StatusCode)
		}
	}
	if r, _ := get("/events/evt_missing", nil); r.StatusCode != 404 {
		t.Errorf("missing event: %d", r.StatusCode)
	}

	// Destructive htmx action: delete returns HX-Redirect.
	r = post("/sources/1/delete", url.Values{}, map[string]string{"HX-Request": "true", "X-CSRF-Token": csrf})
	if r.StatusCode != 204 || r.Header.Get("HX-Redirect") != "/sources" {
		t.Errorf("htmx delete: %d %s", r.StatusCode, r.Header.Get("HX-Redirect"))
	}

	// Viewers cannot mutate.
	if _, err := e.app.Service.CreateUser(ctx, e.adminPrincipal(t), service.UserInput{Email: "v@example.com", Role: domain.RoleViewer, Password: "viewer password 1"}); err != nil {
		t.Fatal(err)
	}
	post("/logout", url.Values{"csrf_token": {csrf}}, nil)
	post("/login", url.Values{"email": {"v@example.com"}, "password": {"viewer password 1"}}, nil)
	_, page = get("/settings", nil)
	vcsrf := csrfRe.FindStringSubmatch(page)[1]
	if r := post("/sources", url.Values{"name": {"nope"}, "csrf_token": {vcsrf}}, nil); r.StatusCode != 403 {
		t.Errorf("viewer create: %d", r.StatusCode)
	}
	if r, body := get("/sources", nil); r.StatusCode != 200 || strings.Contains(body, "New source") {
		t.Error("viewer should not see write actions")
	}

	// Security headers.
	r, _ = get("/login", nil)
	if !strings.Contains(r.Header.Get("Content-Security-Policy"), "script-src 'self'") || r.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("security headers: %v", r.Header)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
