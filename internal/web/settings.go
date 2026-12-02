package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

// Settings: API tokens (hash only at rest), outbound webhooks (encrypted
// secret) and read-only workspace information incl. the OAuth redirect URIs.

type eventOption struct {
	Name    string
	Checked bool
}

type webhookRow struct {
	Webhook     domain.Webhook
	EventsLabel string
}

type settingsData struct {
	Tokens             []domain.APIToken
	Webhooks           []webhookRow
	EventOptions       []eventOption
	DefaultTZ          string
	BaseURL            string
	XRedirectURI       string
	MetaRedirectURI    string
	ThreadsRedirectURI string

	// Review gate settings (stored in the settings table, not env).
	ReviewRequiredFor string // none | api | all
	AgentCanApprove   bool
	ReviewError       string

	// Form values and messages, kept so a failed POST re-renders the form
	// with what the user typed instead of a blank page.
	TokenName          string
	TokenNameError     string
	WebhookURL         string
	WebhookSecret      string
	WebhookURLError    string
	WebhookEventsError string
}

// secretData powers token_created.html for both API tokens and webhook secrets.
type secretData struct {
	Kind  string // API token | Webhook signing secret
	Name  string // token name or webhook URL
	Value string // plaintext, rendered exactly once
}

func (s *Server) registerSettings(mux *http.ServeMux) {
	mux.HandleFunc("GET /settings", s.settingsPage)
	mux.HandleFunc("POST /settings/tokens", s.tokenCreate)
	mux.HandleFunc("POST /settings/tokens/{id}/revoke", s.tokenRevoke)
	mux.HandleFunc("POST /settings/review", s.reviewSettingsSave)
	mux.HandleFunc("GET /settings/review", postOnly)
	mux.HandleFunc("POST /settings/webhooks", s.webhookCreate)
	mux.HandleFunc("POST /settings/webhooks/{id}/toggle", s.webhookToggle)
	mux.HandleFunc("POST /settings/webhooks/{id}/delete", s.webhookDelete)
	mux.HandleFunc("GET /settings/tokens", postOnly)
	mux.HandleFunc("GET /settings/tokens/{id}/revoke", postOnly)
	mux.HandleFunc("GET /settings/webhooks", postOnly)
	mux.HandleFunc("GET /settings/webhooks/{id}/toggle", postOnly)
	mux.HandleFunc("GET /settings/webhooks/{id}/delete", postOnly)
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	data, err := s.settingsPageData(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.renderSettings(w, r, http.StatusOK, data)
}

func (s *Server) tokenCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireSettingsService(w, r) {
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	tok, plaintext, err := s.Service.CreateToken(r.Context(), name)
	if err != nil {
		var ve *domain.ValidationError
		if errors.As(err, &ve) {
			data, viewErr := s.settingsPageData(r.Context())
			if viewErr != nil {
				s.serverError(w, r, viewErr)
				return
			}
			data.TokenName = name
			data.TokenNameError = ve.Fields["name"]
			s.renderSettings(w, r, http.StatusUnprocessableEntity, data)
			return
		}
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, http.StatusCreated, "token_created.html", "API token created", "settings",
		secretData{Kind: "API token", Name: tok.Name, Value: plaintext})
}

func (s *Server) tokenRevoke(w http.ResponseWriter, r *http.Request) {
	id, ok := s.settingsID(w, r, "id")
	if !ok {
		return
	}
	if err := s.Service.RevokeToken(r.Context(), id); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			s.userError(w, r, http.StatusNotFound, "That token no longer exists.")
		} else {
			s.serverError(w, r, err)
		}
		return
	}
	s.redirectFlash(w, r, "/settings", "ok", "Token revoked.")
}

// reviewSettingsSave stores review_required_for and agent_can_approve. A field
// missing from the form is left alone; invalid values re-render the page with
// the validation message and change nothing.
func (s *Server) reviewSettingsSave(w http.ResponseWriter, r *http.Request) {
	if !s.requireSettingsService(w, r) {
		return
	}
	updates := []struct{ key, value string }{
		{core.SettingReviewRequiredFor, strings.TrimSpace(r.FormValue("review_required_for"))},
		{core.SettingAgentCanApprove, strings.TrimSpace(r.FormValue("agent_can_approve"))},
	}
	// Validate everything first so a bad second field does not leave the
	// first one half-applied.
	for _, u := range updates {
		if u.value == "" {
			continue
		}
		if !validReviewSetting(u.key, u.value) {
			s.reviewSettingsInvalid(w, r, u.key)
			return
		}
	}
	for _, u := range updates {
		if u.value == "" {
			continue
		}
		if err := s.Service.SetSetting(r.Context(), u.key, u.value); err != nil {
			var ve *domain.ValidationError
			if errors.As(err, &ve) {
				s.reviewSettingsInvalid(w, r, u.key)
				return
			}
			s.serverError(w, r, err)
			return
		}
	}
	s.redirectFlash(w, r, "/settings", "ok", "Review settings saved.")
}

func validReviewSetting(key, value string) bool {
	switch key {
	case core.SettingReviewRequiredFor:
		return value == core.ReviewNone || value == core.ReviewAPI || value == core.ReviewAll
	case core.SettingAgentCanApprove:
		return value == "true" || value == "false"
	}
	return false
}

func (s *Server) reviewSettingsInvalid(w http.ResponseWriter, r *http.Request, key string) {
	data, err := s.settingsPageData(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	switch key {
	case core.SettingReviewRequiredFor:
		data.ReviewError = "Choose none, api or all for review_required_for."
	default:
		data.ReviewError = "Choose true or false for agent_can_approve."
	}
	s.renderSettings(w, r, http.StatusUnprocessableEntity, data)
}

func (s *Server) webhookCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireSettingsService(w, r) {
		return
	}
	rawURL := strings.TrimSpace(r.FormValue("url"))
	events := r.Form["events"]
	wh, secret, err := s.Service.CreateWebhook(r.Context(), core.CreateWebhookInput{
		URL: rawURL, Events: events, Secret: strings.TrimSpace(r.FormValue("secret")),
	})
	if err != nil {
		var ve *domain.ValidationError
		if !errors.As(err, &ve) {
			s.serverError(w, r, err)
			return
		}
		data, viewErr := s.settingsPageData(r.Context())
		if viewErr != nil {
			s.serverError(w, r, viewErr)
			return
		}
		data.WebhookURL = rawURL
		data.WebhookURLError = ve.Fields["url"]
		data.WebhookEventsError = ve.Fields["events"]
		s.setEventOptions(&data, events)
		s.renderSettings(w, r, http.StatusUnprocessableEntity, data)
		return
	}
	s.render(w, r, http.StatusCreated, "token_created.html", "Webhook secret created", "settings",
		secretData{Kind: "Webhook signing secret", Name: wh.URL, Value: secret})
}

func (s *Server) webhookToggle(w http.ResponseWriter, r *http.Request) {
	id, ok := s.settingsID(w, r, "id")
	if !ok {
		return
	}
	wh, err := s.webhookByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			s.userError(w, r, http.StatusNotFound, "That webhook no longer exists.")
		} else {
			s.serverError(w, r, err)
		}
		return
	}
	if _, err := s.Service.UpdateWebhook(r.Context(), id, wh.URL, webhookEventsForUpdate(wh.Events), !wh.Active); err != nil {
		var ve *domain.ValidationError
		if errors.As(err, &ve) {
			s.redirectFlash(w, r, "/settings", "error", "That webhook cannot be updated: "+ve.Error())
		} else {
			s.serverError(w, r, err)
		}
		return
	}
	state := "disabled"
	if !wh.Active {
		state = "enabled"
	}
	s.redirectFlash(w, r, "/settings", "ok", "Webhook "+state+".")
}

func (s *Server) webhookDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := s.settingsID(w, r, "id")
	if !ok {
		return
	}
	if err := s.Service.DeleteWebhook(r.Context(), id); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			s.userError(w, r, http.StatusNotFound, "That webhook no longer exists.")
		} else {
			s.serverError(w, r, err)
		}
		return
	}
	s.redirectFlash(w, r, "/settings", "ok", "Webhook deleted.")
}

func (s *Server) settingsPageData(ctx context.Context) (settingsData, error) {
	data := settingsData{
		DefaultTZ:          s.Cfg.DefaultTZ,
		BaseURL:            s.Cfg.BaseURL,
		XRedirectURI:       s.redirectURI("x"),
		MetaRedirectURI:    s.redirectURI("meta"),
		ThreadsRedirectURI: s.redirectURI("threads"),
		ReviewRequiredFor:  core.ReviewAPI,
	}
	s.setEventOptions(&data, nil)
	if s.Service == nil {
		return data, nil
	}
	if v, found, err := s.Service.GetSetting(ctx, core.SettingReviewRequiredFor); err != nil {
		return data, err
	} else if found && (v == core.ReviewNone || v == core.ReviewAPI || v == core.ReviewAll) {
		data.ReviewRequiredFor = v
	}
	if v, found, err := s.Service.GetSetting(ctx, core.SettingAgentCanApprove); err != nil {
		return data, err
	} else if found {
		data.AgentCanApprove = v == "true"
	}
	tokens, err := s.Service.ListTokens(ctx)
	if err != nil {
		return data, err
	}
	data.Tokens = tokens
	webhooks, err := s.Service.ListWebhooks(ctx)
	if err != nil {
		return data, err
	}
	for _, wh := range webhooks {
		data.Webhooks = append(data.Webhooks, webhookRow{Webhook: wh, EventsLabel: strings.Join(wh.Events, ", ")})
	}
	return data, nil
}

func (s *Server) setEventOptions(data *settingsData, selected []string) {
	want := map[string]bool{}
	for _, ev := range selected {
		want[ev] = true
	}
	data.EventOptions = nil
	for _, ev := range domain.AllEvents {
		data.EventOptions = append(data.EventOptions, eventOption{Name: ev, Checked: want[ev]})
	}
}

func (s *Server) webhookByID(ctx context.Context, id int64) (domain.Webhook, error) {
	webhooks, err := s.Service.ListWebhooks(ctx)
	if err != nil {
		return domain.Webhook{}, err
	}
	for _, wh := range webhooks {
		if wh.ID == id {
			return wh, nil
		}
	}
	return domain.Webhook{}, domain.ErrNotFound
}

// webhookEventsForUpdate turns the stored ["*"] marker into an empty filter.
func webhookEventsForUpdate(events []string) []string {
	for _, ev := range events {
		if ev == "*" {
			return nil
		}
	}
	return events
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, status int, data settingsData) {
	s.render(w, r, status, "settings.html", "Settings", "settings", data)
}

func (s *Server) requireSettingsService(w http.ResponseWriter, r *http.Request) bool {
	if s.Service == nil {
		s.userError(w, r, http.StatusServiceUnavailable, "Settings are not available right now.")
		return false
	}
	return true
}

func (s *Server) settingsID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	if !s.requireSettingsService(w, r) {
		return 0, false
	}
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		s.userError(w, r, http.StatusBadRequest, "Invalid id.")
		return 0, false
	}
	return id, true
}
