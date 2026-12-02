package web

import "net/http"

// registerOAuth registers the oauth routes. Placeholder until the page is built.
func (s *Server) registerOAuth(mux *http.ServeMux) {
	mux.HandleFunc("GET /oauth/connect", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusOK, "oauth.html", "Connect a channel", "channels", nil)
	})
}
