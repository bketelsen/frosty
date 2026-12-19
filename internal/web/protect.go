package web

import "net/http"

// All state-changing dashboard routes must go through protect.
func protect(h http.Handler) http.Handler {
	protected := http.NewCrossOriginProtection().Handler(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Datastar-Request") != "true" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		protected.ServeHTTP(w, r)
	})
}
