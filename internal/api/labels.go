package api

import (
	"fmt"
	"net/http"
)

func (h *handler) handleListLabels(w http.ResponseWriter, r *http.Request) {
	labels, err := h.svc.ListLabels(r.Context())
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	out := make([]labelDTO, 0, len(labels))
	for _, l := range labels {
		out = append(out, labelDTOFrom(l))
	}
	h.writeJSON(w, http.StatusOK, out)
}

func (h *handler) handleCreateLabel(w http.ResponseWriter, r *http.Request) {
	var req labelRequest
	if herr := h.decodeJSON(w, r, &req); herr != nil {
		h.writeError(w, r, herr)
		return
	}
	label, err := h.svc.CreateLabel(r.Context(), req.Name, req.Color)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Location", fmt.Sprintf("/api/v1/labels/%d", label.ID))
	h.writeJSON(w, http.StatusCreated, labelDTOFrom(label))
}

func (h *handler) handleUpdateLabel(w http.ResponseWriter, r *http.Request) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	var req labelRequest
	if herr := h.decodeJSON(w, r, &req); herr != nil {
		h.writeError(w, r, herr)
		return
	}
	label, err := h.svc.UpdateLabel(r.Context(), id, req.Name, req.Color)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeJSON(w, http.StatusOK, labelDTOFrom(label))
}

func (h *handler) handleDeleteLabel(w http.ResponseWriter, r *http.Request) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	if err := h.svc.DeleteLabel(r.Context(), id); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
