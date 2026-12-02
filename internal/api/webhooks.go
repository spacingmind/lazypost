package api

import (
	"fmt"
	"net/http"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

func (h *handler) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	webhooks, err := h.svc.ListWebhooks(r.Context())
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	out := make([]webhookDTO, 0, len(webhooks))
	for _, wh := range webhooks {
		out = append(out, webhookDTOFrom(wh))
	}
	h.writeJSON(w, http.StatusOK, out)
}

func (h *handler) handleCreateWebhook(w http.ResponseWriter, r *http.Request) {
	var req createWebhookRequest
	if herr := h.decodeJSON(w, r, &req); herr != nil {
		h.writeError(w, r, herr)
		return
	}
	wh, secret, err := h.svc.CreateWebhook(r.Context(), core.CreateWebhookInput{
		URL:    req.URL,
		Events: req.Events,
		Secret: req.Secret,
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	dto := webhookDTOFrom(wh)
	dto.Secret = secret
	w.Header().Set("Location", fmt.Sprintf("/api/v1/webhooks/%d", wh.ID))
	h.writeJSON(w, http.StatusCreated, dto)
}

func (h *handler) handleUpdateWebhook(w http.ResponseWriter, r *http.Request) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	var req updateWebhookRequest
	if herr := h.decodeJSON(w, r, &req); herr != nil {
		h.writeError(w, r, herr)
		return
	}

	current := domain.Webhook{ID: id}
	if req.URL == nil || req.Events == nil || req.Active == nil {
		webhooks, err := h.svc.ListWebhooks(r.Context())
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		found := false
		for _, wh := range webhooks {
			if wh.ID == id {
				current = wh
				found = true
				break
			}
		}
		if !found {
			h.writeError(w, r, domain.ErrNotFound)
			return
		}
	}

	url := current.URL
	if req.URL != nil {
		url = *req.URL
	}
	events := current.Events
	if req.Events != nil {
		events = *req.Events
	}
	active := current.Active
	if req.Active != nil {
		active = *req.Active
	}

	wh, err := h.svc.UpdateWebhook(r.Context(), id, url, events, active)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeJSON(w, http.StatusOK, webhookDTOFrom(wh))
}

func (h *handler) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	if err := h.svc.DeleteWebhook(r.Context(), id); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
