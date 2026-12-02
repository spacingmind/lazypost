package web

import "net/http"

// registerCalendar registers the calendar routes. Placeholder until the page is built.
func (s *Server) registerCalendar(mux *http.ServeMux) {
	mux.HandleFunc("GET /calendar", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusOK, "calendar.html", "Calendar", "calendar", nil)
	})
}
