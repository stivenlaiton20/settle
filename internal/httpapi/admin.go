package httpapi

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"
)

// Readiness answers the question a load balancer asks before sending
// traffic: can this instance serve a request right now?
type Readiness struct {
	draining atomic.Bool
	check    func(context.Context) error
}

// NewReadiness reports ready while check succeeds. The check should be the
// cheapest call that proves the dependencies are reachable.
func NewReadiness(check func(context.Context) error) *Readiness {
	return &Readiness{check: check}
}

// Drain makes the instance report not ready from now on. It is the first
// step of a shutdown: the instance keeps serving, but the load balancer
// stops choosing it, so by the time the listener closes nothing is still
// being routed to it.
func (r *Readiness) Drain() { r.draining.Store(true) }

func (r *Readiness) ready(ctx context.Context) error {
	if r.draining.Load() {
		return context.Canceled
	}
	return r.check(ctx)
}

// NewAdminHandler serves what the platform needs and the public must not
// reach: liveness, readiness and metrics. It runs on its own port so that an
// ingress rule cannot expose it by accident.
//
// Liveness deliberately ignores the database. If it did not, a database
// outage would make every replica fail its liveness probe and be restarted
// in a loop, which helps nothing and adds a reconnect storm to the outage.
func NewAdminHandler(metrics http.Handler, readiness *Readiness) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metrics)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := readiness.ready(ctx); err != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ready\n"))
	})
	return mux
}
