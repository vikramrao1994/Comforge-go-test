package web

import (
	"fmt"
	"net/http"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/http/httpx"
	"github.com/vikramrao1994/hookrelay/internal/service"
)

type pager struct {
	Page    int
	From    int
	To      int
	HasPrev bool
	HasNext bool
}

func newPager(p service.Page, n int, more bool) pager {
	pg := p.Offset/p.Limit + 1
	return pager{Page: pg, From: p.Offset + 1, To: p.Offset + n, HasPrev: p.Offset > 0, HasNext: more}
}

type filterOptions struct {
	Sources      []*service.SourceSummary
	Destinations []*service.DestinationSummary
}

func (wb *Web) filterOptions(r *http.Request, p *domain.Principal) (filterOptions, error) {
	srcs, err := wb.Svc.ListSources(r.Context(), p, "")
	if err != nil {
		return filterOptions{}, err
	}
	dests, err := wb.Svc.ListDestinations(r.Context(), p, "")
	return filterOptions{Sources: srcs, Destinations: dests}, err
}

func (wb *Web) eventsList(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	q := r.URL.Query()
	page := httpx.ParsePage(q, 25)
	events, more, err := wb.Svc.ListEvents(r.Context(), p, httpx.ParseEventFilter(q), page)
	if err != nil {
		return err
	}
	opts, err := wb.filterOptions(r, p)
	if err != nil {
		return err
	}
	pg := wb.newPage(w, r, p, "Events", "events", map[string]any{
		"Events": events, "Pager": newPager(page, len(events), more), "Opts": opts, "Filtered": len(q) > 0,
	})
	wb.renderPage(w, r, "events", pg)
	return nil
}

func (wb *Web) eventDetail(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	ev, err := wb.Svc.Event(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	deliveries, _, err := wb.Svc.ListDeliveries(r.Context(), p, service.DeliveryFilter{EventID: ev.ID}, service.Page{Limit: 200})
	if err != nil {
		return err
	}
	replays, err := wb.Svc.EventReplays(r.Context(), p, ev.ID)
	if err != nil {
		return err
	}
	dests, err := wb.Svc.ListDestinations(r.Context(), p, "")
	if err != nil {
		return err
	}
	pg := wb.newPage(w, r, p, "Event "+ev.ID, "events", map[string]any{
		"E": ev, "Deliveries": deliveries, "Replays": replays, "Destinations": dests,
	})
	wb.render(w, r, http.StatusOK, "event", "", pg)
	return nil
}

func (wb *Web) eventReplay(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	destID := httpx.ParseInt64(r.PostFormValue("destination_id"))
	if destID == 0 {
		return domain.Invalid("destination_id", "choose a destination")
	}
	d, err := wb.Svc.ReplayEvent(r.Context(), p, r.PathValue("id"), destID, r.PostFormValue("reason"))
	if err != nil {
		return err
	}
	wb.wake()
	wb.setFlash(w, "success", "Replay scheduled to "+d.DestinationName+".")
	wb.redirect(w, r, "/deliveries/"+d.ID)
	return nil
}

func (wb *Web) deliveriesList(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	q := r.URL.Query()
	page := httpx.ParsePage(q, 25)
	f := httpx.ParseDeliveryFilter(q)
	list, more, err := wb.Svc.ListDeliveries(r.Context(), p, f, page)
	if err != nil {
		return err
	}
	opts, err := wb.filterOptions(r, p)
	if err != nil {
		return err
	}
	status := ""
	if len(f.Statuses) == 1 {
		status = string(f.Statuses[0])
	}
	pg := wb.newPage(w, r, p, "Deliveries", "deliveries", map[string]any{
		"Deliveries": list, "Pager": newPager(page, len(list), more), "Opts": opts, "Status": status,
		"CanBulk": status == string(domain.StatusFailed),
	})
	wb.renderPage(w, r, "deliveries", pg)
	return nil
}

func (wb *Web) deliveryDetail(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	d, err := wb.Svc.Delivery(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	pg := wb.newPage(w, r, p, "Delivery "+d.ID, "deliveries", map[string]any{"D": d, "Now": time.Now()})
	wb.render(w, r, http.StatusOK, "delivery", "", pg)
	return nil
}

func (wb *Web) deliveryReplay(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	d, err := wb.Svc.ReplayDelivery(r.Context(), p, r.PathValue("id"), r.PostFormValue("reason"))
	if err != nil {
		return err
	}
	wb.wake()
	wb.setFlash(w, "success", "Replay scheduled. This is a new delivery; the original is kept for reference.")
	wb.redirect(w, r, "/deliveries/"+d.ID)
	return nil
}

func (wb *Web) deliveriesBulkReplay(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	reason := r.PostFormValue("reason")
	var res *service.BulkReplayResult
	var err error
	if r.PostFormValue("all") == "1" {
		// Replay every failed delivery matching the list filters.
		f := httpx.ParseDeliveryFilter(r.PostForm)
		res, err = wb.Svc.ReplayFailed(r.Context(), p, f, reason)
	} else {
		res, err = wb.Svc.ReplayDeliveries(r.Context(), p, r.PostForm["delivery_ids"], reason)
	}
	if err != nil {
		return err
	}
	wb.wake()
	msg := fmt.Sprintf("Scheduled %d replay(s).", len(res.Replayed))
	if len(res.Skipped) > 0 {
		msg += fmt.Sprintf(" Skipped %d that were not failed.", len(res.Skipped))
	}
	if len(res.Replayed) == 0 && len(res.Skipped) == 0 {
		msg = "No failed deliveries match these filters (already-replayed deliveries are excluded)."
	}
	wb.setFlash(w, "success", msg)
	wb.redirect(w, r, "/deliveries?replays=1")
	return nil
}

// ---- Settings ----

type settingsData struct {
	User      *domain.User
	Tokens    []*domain.APIToken
	Users     []*domain.User
	NewToken  *service.CreatedToken
	Info      SystemInfo
	Err       *formError
	ErrTarget string
}

func (wb *Web) settingsData(r *http.Request, p *domain.Principal) (*settingsData, error) {
	u, err := wb.Svc.CurrentUser(r.Context(), p)
	if err != nil {
		return nil, err
	}
	d := &settingsData{User: u, Info: wb.Info}
	if d.Tokens, err = wb.Svc.ListAPITokens(r.Context(), p); err != nil {
		return nil, err
	}
	if p.CanWrite() {
		if d.Users, err = wb.Svc.ListUsers(r.Context(), p); err != nil {
			return nil, err
		}
	}
	return d, nil
}

func (wb *Web) settings(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	d, err := wb.settingsData(r, p)
	if err != nil {
		return err
	}
	wb.render(w, r, http.StatusOK, "settings", "", wb.newPage(w, r, p, "Settings", "settings", d))
	return nil
}

func (wb *Web) settingsWithError(w http.ResponseWriter, r *http.Request, p *domain.Principal, target string, err error) error {
	fe, ok := asFormError(err)
	if !ok {
		return err
	}
	d, derr := wb.settingsData(r, p)
	if derr != nil {
		return derr
	}
	d.Err, d.ErrTarget = fe, target
	wb.render(w, r, http.StatusUnprocessableEntity, "settings", "", wb.newPage(w, r, p, "Settings", "settings", d))
	return nil
}

func (wb *Web) changePassword(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	if r.PostFormValue("new_password") != r.PostFormValue("confirm_password") {
		return wb.settingsWithError(w, r, p, "password", domain.Invalid("confirm_password", "does not match the new password"))
	}
	if err := wb.Svc.ChangePassword(r.Context(), p, r.PostFormValue("current_password"), r.PostFormValue("new_password")); err != nil {
		return wb.settingsWithError(w, r, p, "password", err)
	}
	wb.setFlash(w, "success", "Password changed. Your other sessions were signed out.")
	wb.redirect(w, r, "/settings")
	return nil
}

func (wb *Web) createToken(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	var ttl time.Duration
	if days := atoi(r.PostFormValue("expires_days")); days > 0 {
		ttl = time.Duration(days) * 24 * time.Hour
	}
	tok, err := wb.Svc.CreateAPIToken(r.Context(), p, r.PostFormValue("name"), domain.Role(r.PostFormValue("scope")), ttl)
	if err != nil {
		return wb.settingsWithError(w, r, p, "tokens", err)
	}
	d, err := wb.settingsData(r, p)
	if err != nil {
		return err
	}
	d.NewToken = tok
	wb.render(w, r, http.StatusOK, "settings", "", wb.newPage(w, r, p, "Settings", "settings", d))
	return nil
}

func (wb *Web) revokeToken(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := wb.Svc.RevokeAPIToken(r.Context(), p, id); err != nil {
		return err
	}
	wb.setFlash(w, "success", "API token revoked.")
	wb.redirect(w, r, "/settings")
	return nil
}

func (wb *Web) createUser(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	_, err := wb.Svc.CreateUser(r.Context(), p, service.UserInput{
		Email: r.PostFormValue("email"), Name: r.PostFormValue("name"),
		Role: domain.Role(r.PostFormValue("role")), Password: r.PostFormValue("password"),
	})
	if err != nil {
		return wb.settingsWithError(w, r, p, "users", err)
	}
	wb.setFlash(w, "success", "User added. Share the initial password securely and ask them to change it.")
	wb.redirect(w, r, "/settings#users")
	return nil
}

func (wb *Web) setUserRole(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := wb.Svc.SetUserRole(r.Context(), p, id, domain.Role(r.PostFormValue("role"))); err != nil {
		return wb.settingsWithError(w, r, p, "users", err)
	}
	wb.setFlash(w, "success", "Role updated.")
	wb.redirect(w, r, "/settings#users")
	return nil
}

func (wb *Web) deleteUser(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := wb.Svc.DeleteUser(r.Context(), p, id); err != nil {
		return wb.settingsWithError(w, r, p, "users", err)
	}
	wb.setFlash(w, "success", "User removed.")
	wb.redirect(w, r, "/settings#users")
	return nil
}
