package web

import "net/http"

// registerComposer registers the composer routes. Placeholder until the page is built.
func (s *Server) registerComposer(mux *http.ServeMux) {
	mux.HandleFunc("GET /compose", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusOK, "compose.html", "Compose", "compose", nil)
	})
}
