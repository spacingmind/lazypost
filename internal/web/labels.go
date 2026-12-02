package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/spacingmind/lazypost/internal/domain"
)

// registerLabels registers the labels management routes. Called from
// registerPosts so web.go does not need modification.
func (s *Server) registerLabels(mux *http.ServeMux) {
	mux.HandleFunc("GET /labels", s.handleLabelsGet)
	mux.HandleFunc("POST /labels", s.handleLabelsCreate)
	mux.HandleFunc("/labels/{id}/update", requirePost(s.handleLabelsUpdate))
	mux.HandleFunc("/labels/{id}/delete", requirePost(s.handleLabelsDelete))
}

type labelRowView struct {
	ID    int64
	Name  string
	Color string
	Error string
}

type labelsPageData struct {
	Labels      []labelRowView
	CreateName  string
	CreateColor string
	CreateError string
}

func (s *Server) renderLabelsPage(w http.ResponseWriter, r *http.Request, status int, createName, createColor, createErr string, editID int64, editName, editColor, editErr string) {
	if s.Service == nil {
		s.render(w, r, status, "labels.html", "Labels", "posts", labelsPageData{})
		return
	}
	labels, err := s.Service.ListLabels(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	rows := make([]labelRowView, 0, len(labels))
	for _, l := range labels {
		row := labelRowView{
			ID:    l.ID,
			Name:  l.Name,
			Color: l.Color,
		}
		if editID > 0 && l.ID == editID {
			row.Name = editName
			row.Color = editColor
			row.Error = editErr
		}
		rows = append(rows, row)
	}
	s.render(w, r, status, "labels.html", "Labels", "posts", labelsPageData{
		Labels:      rows,
		CreateName:  createName,
		CreateColor: createColor,
		CreateError: createErr,
	})
}

func (s *Server) handleLabelsGet(w http.ResponseWriter, r *http.Request) {
	s.renderLabelsPage(w, r, http.StatusOK, "", "", "", 0, "", "", "")
}

func (s *Server) handleLabelsCreate(w http.ResponseWriter, r *http.Request) {
	if s.Service == nil {
		s.serverError(w, r, errors.New("service not configured"))
		return
	}
	if err := r.ParseForm(); err != nil {
		s.userError(w, r, http.StatusBadRequest, "Could not read form submission.")
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	color := strings.TrimSpace(r.FormValue("color"))
	if _, err := s.Service.CreateLabel(r.Context(), name, color); err != nil {
		var ve *domain.ValidationError
		if errors.As(err, &ve) {
			msg := firstValidationMessage(ve)
			s.renderLabelsPage(w, r, http.StatusUnprocessableEntity, name, color, msg, 0, "", "", "")
			return
		}
		s.serverError(w, r, err)
		return
	}
	s.redirectFlash(w, r, "/labels", "ok", "Label created.")
}

func (s *Server) handleLabelsUpdate(w http.ResponseWriter, r *http.Request) {
	if s.Service == nil {
		s.serverError(w, r, errors.New("service not configured"))
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.redirectFlash(w, r, "/labels", "error", "Invalid label ID.")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.userError(w, r, http.StatusBadRequest, "Could not read form submission.")
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	color := strings.TrimSpace(r.FormValue("color"))
	if _, err := s.Service.UpdateLabel(r.Context(), id, name, color); err != nil {
		var ve *domain.ValidationError
		if errors.As(err, &ve) {
			msg := firstValidationMessage(ve)
			s.renderLabelsPage(w, r, http.StatusUnprocessableEntity, "", "", "", id, name, color, msg)
			return
		}
		if errors.Is(err, domain.ErrNotFound) {
			s.redirectFlash(w, r, "/labels", "error", "Label not found.")
			return
		}
		s.serverError(w, r, err)
		return
	}
	s.redirectFlash(w, r, "/labels", "ok", "Label updated.")
}

func (s *Server) handleLabelsDelete(w http.ResponseWriter, r *http.Request) {
	if s.Service == nil {
		s.serverError(w, r, errors.New("service not configured"))
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.redirectFlash(w, r, "/labels", "error", "Invalid label ID.")
		return
	}
	if err := s.Service.DeleteLabel(r.Context(), id); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			s.redirectFlash(w, r, "/labels", "error", "Label not found.")
			return
		}
		s.serverError(w, r, err)
		return
	}
	s.redirectFlash(w, r, "/labels", "ok", "Label deleted.")
}

func firstValidationMessage(ve *domain.ValidationError) string {
	if msg, ok := ve.Fields["name"]; ok {
		return msg
	}
	for _, msg := range ve.Fields {
		return msg
	}
	return ve.Error()
}
