package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/http/httpx"
	"github.com/vikramrao1994/hookrelay/internal/service"
)

func (wb *Web) overview(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	win := service.WindowByKey(r.URL.Query().Get("window"))
	data, err := wb.Svc.Overview(r.Context(), p, win)
	if err != nil {
		return err
	}
	sources, err := wb.Svc.ListSources(r.Context(), p, "")
	if err != nil {
		return err
	}
	pg := wb.newPage(w, r, p, "Overview", "overview", map[string]any{
		"O": data, "Windows": service.Windows, "Chart": buildChart(data.Activity, win), "SourceCount": len(sources),
	})
	wb.renderPage(w, r, "overview", pg)
	return nil
}

func formIDs(r *http.Request, key string) []int64 {
	ids := []int64{}
	for _, v := range r.PostForm[key] {
		if id := httpx.ParseInt64(v); id > 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

func pathID(r *http.Request) (int64, error) {
	id := httpx.ParseInt64(r.PathValue("id"))
	if id == 0 {
		return 0, domain.ErrNotFound
	}
	return id, nil
}

// formError carries a validation message back into a form.
type formError struct {
	Field   string
	Message string
}

func asFormError(err error) (*formError, bool) {
	var ve *domain.ValidationError
	if errors.As(err, &ve) {
		return &formError{Field: ve.Field, Message: ve.Error()}, true
	}
	if errors.Is(err, domain.ErrConflict) {
		_, msg, _ := httpx.StatusFor(err)
		return &formError{Field: "name", Message: strings.TrimPrefix(msg, "conflict: ")}, true
	}
	return nil, false
}

// ---- Sources ----

func (wb *Web) sourcesList(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	list, err := wb.Svc.ListSources(r.Context(), p, r.URL.Query().Get("q"))
	if err != nil {
		return err
	}
	pg := wb.newPage(w, r, p, "Sources", "sources", map[string]any{"Sources": list, "Svc": wb.Svc})
	wb.renderPage(w, r, "sources", pg)
	return nil
}

type sourceForm struct {
	ID           int64
	Input        domain.SourceInput
	Destinations []*service.DestinationSummary
	Err          *formError
}

func (wb *Web) renderSourceForm(w http.ResponseWriter, r *http.Request, p *domain.Principal, status int, f *sourceForm) error {
	dests, err := wb.Svc.ListDestinations(r.Context(), p, "")
	if err != nil {
		return err
	}
	f.Destinations = dests
	title := "New source"
	if f.ID != 0 {
		title = "Edit source"
	}
	wb.render(w, r, status, "source_form", "", wb.newPage(w, r, p, title, "sources", f))
	return nil
}

func (wb *Web) sourceNew(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	if !p.CanWrite() {
		return domain.ErrForbidden
	}
	in := domain.SourceInput{Enabled: true, SignatureMode: domain.SignatureHookRelay}
	_ = in.Normalize()
	return wb.renderSourceForm(w, r, p, http.StatusOK, &sourceForm{Input: in})
}

func parseSourceForm(r *http.Request) domain.SourceInput {
	return domain.SourceInput{
		Name: r.PostFormValue("name"), Description: r.PostFormValue("description"),
		SignatureMode:     domain.SignatureMode(r.PostFormValue("signature_mode")),
		SignatureHeader:   r.PostFormValue("signature_header"),
		IdempotencyHeader: r.PostFormValue("idempotency_header"),
		Enabled:           r.PostFormValue("enabled") == "on",
		DestinationIDs:    formIDs(r, "destination_ids"),
	}
}

type secretData struct {
	Kind      string // "source" or "destination"
	Name      string
	Secret    string
	Back      string
	IngestURL string
	Header    string
	Mode      string
}

func (wb *Web) sourceCreate(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	in := parseSourceForm(r)
	src, err := wb.Svc.CreateSource(r.Context(), p, in)
	if fe, ok := asFormError(err); ok {
		return wb.renderSourceForm(w, r, p, http.StatusUnprocessableEntity, &sourceForm{Input: in, Err: fe})
	}
	if err != nil {
		return err
	}
	wb.renderSecret(w, r, p, secretData{Kind: "source", Name: src.Name, Secret: src.Secret, Back: "/sources/" + strconv.FormatInt(src.ID, 10),
		IngestURL: wb.Svc.IngestURL(src.Source), Header: src.SignatureHeader, Mode: string(src.SignatureMode)})
	return nil
}

func (wb *Web) renderSecret(w http.ResponseWriter, r *http.Request, p *domain.Principal, d secretData) {
	pg := wb.newPage(w, r, p, "Copy your signing secret", d.Kind+"s", d)
	wb.render(w, r, http.StatusOK, "secret", "", pg)
}

func (wb *Web) sourceDetail(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	src, err := wb.Svc.Source(r.Context(), p, id)
	if err != nil {
		return err
	}
	dests, err := wb.Svc.ListDestinations(r.Context(), p, "")
	if err != nil {
		return err
	}
	events, _, err := wb.Svc.ListEvents(r.Context(), p, service.EventFilter{SourceID: id}, service.Page{Limit: 10})
	if err != nil {
		return err
	}
	pg := wb.newPage(w, r, p, src.Name, "sources", map[string]any{
		"Source": src, "IngestURL": wb.Svc.IngestURL(src), "Destinations": dests, "Events": events,
		"Now": time.Now(), "Tolerance": wb.Svc.Options().SigTolerance,
	})
	wb.render(w, r, http.StatusOK, "source", "", pg)
	return nil
}

func (wb *Web) sourceEdit(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	if !p.CanWrite() {
		return domain.ErrForbidden
	}
	id, err := pathID(r)
	if err != nil {
		return err
	}
	src, err := wb.Svc.Source(r.Context(), p, id)
	if err != nil {
		return err
	}
	in := domain.SourceInput{Name: src.Name, Description: src.Description, SignatureMode: src.SignatureMode,
		SignatureHeader: src.SignatureHeader, IdempotencyHeader: src.IdempotencyHeader, Enabled: src.Enabled, DestinationIDs: src.DestinationIDs}
	return wb.renderSourceForm(w, r, p, http.StatusOK, &sourceForm{ID: id, Input: in})
}

func (wb *Web) sourceUpdate(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	in := parseSourceForm(r)
	_, err = wb.Svc.UpdateSource(r.Context(), p, id, in)
	if fe, ok := asFormError(err); ok {
		return wb.renderSourceForm(w, r, p, http.StatusUnprocessableEntity, &sourceForm{ID: id, Input: in, Err: fe})
	}
	if err != nil {
		return err
	}
	wb.setFlash(w, "success", "Source saved.")
	wb.redirect(w, r, "/sources/"+strconv.FormatInt(id, 10))
	return nil
}

func (wb *Web) sourceToggle(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	enabled := r.PostFormValue("enabled") == "true"
	if err := wb.Svc.SetSourceEnabled(r.Context(), p, id, enabled); err != nil {
		return err
	}
	msg := "Source disabled. Incoming webhooks are rejected with 403."
	if enabled {
		msg = "Source enabled."
	}
	wb.setFlash(w, "success", msg)
	wb.back(w, r, "/sources")
	return nil
}

func (wb *Web) sourceRotate(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	src, err := wb.Svc.RotateSourceSecret(r.Context(), p, id, r.PostFormValue("keep_previous") == "on")
	if err != nil {
		return err
	}
	wb.renderSecret(w, r, p, secretData{Kind: "source", Name: src.Name, Secret: src.Secret, Back: "/sources/" + strconv.FormatInt(id, 10),
		IngestURL: wb.Svc.IngestURL(src.Source), Header: src.SignatureHeader, Mode: string(src.SignatureMode)})
	return nil
}

func (wb *Web) sourceDelete(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := wb.Svc.DeleteSource(r.Context(), p, id); err != nil {
		return err
	}
	wb.setFlash(w, "success", "Source deleted.")
	wb.redirect(w, r, "/sources")
	return nil
}

// ---- Destinations ----

func (wb *Web) destinationsList(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	list, err := wb.Svc.ListDestinations(r.Context(), p, r.URL.Query().Get("q"))
	if err != nil {
		return err
	}
	pg := wb.newPage(w, r, p, "Destinations", "destinations", map[string]any{"Destinations": list})
	wb.renderPage(w, r, "destinations", pg)
	return nil
}

type destinationForm struct {
	ID          int64
	Input       domain.DestinationInput
	HeaderNames []string // existing header names (values hidden)
	Sources     []*service.SourceSummary
	Err         *formError
}

func (wb *Web) renderDestinationForm(w http.ResponseWriter, r *http.Request, p *domain.Principal, status int, f *destinationForm) error {
	srcs, err := wb.Svc.ListSources(r.Context(), p, "")
	if err != nil {
		return err
	}
	f.Sources = srcs
	// Always offer a few blank header rows.
	for len(f.Input.Headers) < len(f.HeaderNames)+2 || len(f.Input.Headers) < 3 {
		f.Input.Headers = append(f.Input.Headers, domain.Header{})
	}
	title := "New destination"
	if f.ID != 0 {
		title = "Edit destination"
	}
	wb.render(w, r, status, "destination_form", "", wb.newPage(w, r, p, title, "destinations", f))
	return nil
}

func (wb *Web) destinationNew(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	if !p.CanWrite() {
		return domain.ErrForbidden
	}
	in := domain.DestinationInput{Enabled: true, Timeout: 10 * time.Second, Retry: domain.DefaultRetryPolicy, MaxInFlight: 4}
	return wb.renderDestinationForm(w, r, p, http.StatusOK, &destinationForm{Input: in})
}

func atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

func parseDestinationForm(r *http.Request) domain.DestinationInput {
	in := domain.DestinationInput{
		Name: r.PostFormValue("name"), URL: r.PostFormValue("url"), Description: r.PostFormValue("description"),
		Enabled:     r.PostFormValue("enabled") == "on",
		Timeout:     time.Duration(atoi(r.PostFormValue("timeout_seconds"))) * time.Second,
		MaxInFlight: atoi(r.PostFormValue("max_in_flight")),
		Retry: domain.RetryPolicy{
			MaxAttempts:    atoi(r.PostFormValue("max_attempts")),
			InitialBackoff: time.Duration(atoi(r.PostFormValue("initial_backoff_seconds"))) * time.Second,
			MaxBackoff:     time.Duration(atoi(r.PostFormValue("max_backoff_seconds"))) * time.Second,
		},
		SourceIDs: formIDs(r, "source_ids"),
		Headers:   []domain.Header{},
	}
	names, values := r.PostForm["header_name"], r.PostForm["header_value"]
	for i, n := range names {
		if strings.TrimSpace(n) == "" {
			continue
		}
		v := ""
		if i < len(values) {
			v = values[i]
		}
		in.Headers = append(in.Headers, domain.Header{Name: n, Value: v})
	}
	return in
}

func (wb *Web) destinationCreate(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	in := parseDestinationForm(r)
	d, err := wb.Svc.CreateDestination(r.Context(), p, in)
	if fe, ok := asFormError(err); ok {
		for i := range in.Headers {
			in.Headers[i].Value = "" // never echo secrets back into the page
		}
		return wb.renderDestinationForm(w, r, p, http.StatusUnprocessableEntity, &destinationForm{Input: in, Err: fe})
	}
	if err != nil {
		return err
	}
	wb.renderSecret(w, r, p, secretData{Kind: "destination", Name: d.Name, Secret: d.Secret, Back: "/destinations/" + strconv.FormatInt(d.ID, 10)})
	return nil
}

func (wb *Web) destinationDetail(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	d, err := wb.Svc.Destination(r.Context(), p, id)
	if err != nil {
		return err
	}
	srcs, err := wb.Svc.ListSources(r.Context(), p, "")
	if err != nil {
		return err
	}
	deliveries, _, err := wb.Svc.ListDeliveries(r.Context(), p, service.DeliveryFilter{DestinationID: id}, service.Page{Limit: 15})
	if err != nil {
		return err
	}
	pg := wb.newPage(w, r, p, d.Name, "destinations", map[string]any{"D": d, "Sources": srcs, "Deliveries": deliveries})
	wb.render(w, r, http.StatusOK, "destination", "", pg)
	return nil
}

func (wb *Web) destinationEdit(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	if !p.CanWrite() {
		return domain.ErrForbidden
	}
	id, err := pathID(r)
	if err != nil {
		return err
	}
	d, err := wb.Svc.Destination(r.Context(), p, id)
	if err != nil {
		return err
	}
	in := domain.DestinationInput{Name: d.Name, URL: d.URL, Description: d.Description, Enabled: d.Enabled, Timeout: d.Timeout,
		Retry: d.Retry, MaxInFlight: d.MaxInFlight, SourceIDs: d.SourceIDs}
	for _, n := range d.HeaderNames {
		in.Headers = append(in.Headers, domain.Header{Name: n})
	}
	return wb.renderDestinationForm(w, r, p, http.StatusOK, &destinationForm{ID: id, Input: in, HeaderNames: d.HeaderNames})
}

func (wb *Web) destinationUpdate(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	in := parseDestinationForm(r)
	_, err = wb.Svc.UpdateDestination(r.Context(), p, id, in)
	if fe, ok := asFormError(err); ok {
		for i := range in.Headers {
			in.Headers[i].Value = ""
		}
		return wb.renderDestinationForm(w, r, p, http.StatusUnprocessableEntity, &destinationForm{ID: id, Input: in, Err: fe})
	}
	if err != nil {
		return err
	}
	wb.setFlash(w, "success", "Destination saved.")
	wb.redirect(w, r, "/destinations/"+strconv.FormatInt(id, 10))
	return nil
}

func (wb *Web) destinationToggle(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	enabled := r.PostFormValue("enabled") == "true"
	if err := wb.Svc.SetDestinationEnabled(r.Context(), p, id, enabled); err != nil {
		return err
	}
	msg := "Destination disabled. New events skip it and queued deliveries wait until it is re-enabled."
	if enabled {
		msg = "Destination enabled."
		wb.wake()
	}
	wb.setFlash(w, "success", msg)
	wb.back(w, r, "/destinations")
	return nil
}

func (wb *Web) destinationRotate(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	d, err := wb.Svc.RotateDestinationSecret(r.Context(), p, id)
	if err != nil {
		return err
	}
	wb.renderSecret(w, r, p, secretData{Kind: "destination", Name: d.Name, Secret: d.Secret, Back: "/destinations/" + strconv.FormatInt(id, 10)})
	return nil
}

func (wb *Web) destinationTest(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	res, err := wb.Svc.TestDestination(r.Context(), p, id)
	if err != nil {
		return err
	}
	pg := wb.newPage(w, r, p, "Test", "destinations", res)
	wb.render(w, r, http.StatusOK, "destination", "test_result", pg)
	return nil
}

func (wb *Web) destinationDelete(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := wb.Svc.DeleteDestination(r.Context(), p, id); err != nil {
		return err
	}
	wb.setFlash(w, "success", "Destination deleted.")
	wb.redirect(w, r, "/destinations")
	return nil
}

func (wb *Web) wake() {
	if wb.OnWork != nil {
		wb.OnWork()
	}
}
