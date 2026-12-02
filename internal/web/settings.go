package web

import "net/http"

// registerSettings registers the settings routes. Placeholder until the page is built.
func (s *Server) registerSettings(mux *http.ServeMux) {
	mux.HandleFunc("GET /settings", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusOK, "settings.html", "Settings", "settings", nil)
	})
}
