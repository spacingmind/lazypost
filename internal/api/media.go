package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

func (h *handler) handleUploadMedia(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, h.maxUpload)
	file, header, err := r.FormFile("file")
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			h.writeError(w, r, payloadTooLarge())
			return
		}
		if errors.Is(err, http.ErrMissingFile) {
			h.writeError(w, r, badRequest("missing multipart field file"))
			return
		}
		h.writeError(w, r, badRequest("invalid multipart body"))
		return
	}
	defer func() { _ = file.Close() }()

	media, err := h.svc.UploadMedia(r.Context(), file, header.Filename)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Location", fmt.Sprintf("/api/v1/media/%d", media.ID))
	h.writeJSON(w, http.StatusCreated, mediaDTOFrom(media))
}

func (h *handler) handleImportMedia(w http.ResponseWriter, r *http.Request) {
	var req mediaImportRequest
	if herr := h.decodeJSON(w, r, &req); herr != nil {
		h.writeError(w, r, herr)
		return
	}
	rawURL := strings.TrimSpace(req.URL)
	if rawURL == "" {
		h.writeError(w, r, validationFailed(map[string]string{"url": "required"}))
		return
	}
	media, err := h.svc.ImportMediaFromURL(r.Context(), rawURL)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Location", fmt.Sprintf("/api/v1/media/%d", media.ID))
	h.writeJSON(w, http.StatusCreated, mediaDTOFrom(media))
}

func (h *handler) handleGetMedia(w http.ResponseWriter, r *http.Request) {
	id, herr := pathID(r)
	if herr != nil {
		h.writeError(w, r, herr)
		return
	}
	media, err := h.svc.GetMedia(r.Context(), id)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeJSON(w, http.StatusOK, mediaDTOFrom(media))
}
