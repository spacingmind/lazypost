package web

import "net/http"

// registerPosts registers the posts routes. Placeholder until the page is built.
func (s *Server) registerPosts(mux *http.ServeMux) {
	mux.HandleFunc("GET /posts", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusOK, "posts.html", "Posts", "posts", nil)
	})
}
