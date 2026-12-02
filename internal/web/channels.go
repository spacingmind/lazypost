package web

import "net/http"

// registerChannels registers the channels routes. Placeholder until the page is built.
func (s *Server) registerChannels(mux *http.ServeMux) {
	mux.HandleFunc("GET /channels", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusOK, "channels.html", "Channels", "channels", nil)
	})
}
