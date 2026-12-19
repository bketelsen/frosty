package tsauth

import (
	"fmt"
	"log/slog"
	"net/http"
)

func Middleware(w WhoIser, rule Rule, log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			id, err := w.WhoIs(r.Context(), r.RemoteAddr)
			if err != nil {
				err = fmt.Errorf("WhoIs: %w", err)
			} else {
				err = rule(id)
			}
			if err != nil {
				log.Info("access denied", "remote", r.RemoteAddr, "node", id.Node, "login", id.Login, "reason", err)
				http.Error(rw, "forbidden", http.StatusForbidden)
				return
			}
			next.ServeHTTP(rw, r.WithContext(WithIdentity(r.Context(), id)))
		})
	}
}
