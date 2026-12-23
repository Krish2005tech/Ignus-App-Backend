package main

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
)

type Server struct {
	app core.App
	cfg *Config
	now func() time.Time

	web    *Website
	limits limiter
	list   listCache
}

func newServer(app core.App, cfg *Config) *Server {
	return &Server{
		app: app, cfg: cfg,
		now: func() time.Time { return time.Now().Add(cfg.ClockShift) },
		web: newWebsite(cfg),
	}
}

func (s *Server) festOver() bool { return !s.now().Before(s.cfg.FestOverAt) }

// --- replies ---------------------------------------------------------------------

type obj = map[string]any

// Fail is an error meant for the app: { code, error }.
type Fail struct {
	Status        int
	Code, Message string
}

func (f *Fail) Error() string { return f.Code + ": " + f.Message }

func fail(status int, code, message string) error { return &Fail{status, code, message} }

var done = obj{"ok": true}

// handler is one route. `me` is nil on public routes.
type handler func(e *core.RequestEvent, me *Caller) (any, error)

// reply sends the handler's result as JSON. Unexpected errors are logged and hidden from the caller.
func (s *Server) reply(e *core.RequestEvent, out any, err error) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var f *Fail
	switch {
	case err == nil:
		if text, ok := out.(csvText); ok {
			return e.Blob(http.StatusOK, "text/csv; charset=utf-8", []byte(text))
		}
		return e.JSON(http.StatusOK, out)
	case errors.As(err, &f):
		return e.JSON(f.Status, obj{"code": f.Code, "error": f.Message})
	default:
		s.app.Logger().Error("request failed", "path", e.Request.URL.Path, "error", err.Error())
		return e.JSON(http.StatusInternalServerError, obj{"code": "INTERNAL", "error": "Something went wrong on the server. Try again."})
	}
}

func body[T any](e *core.RequestEvent) (T, error) {
	var v T
	if err := e.BindBody(&v); err != nil {
		return v, fail(400, "BAD_REQUEST", "The request could not be read.")
	}
	return v, nil
}

// --- routes ----------------------------------------------------------------------

func (s *Server) addRoutes(r *router.Router[*core.RequestEvent]) {
	r.Unbind(apis.DefaultCorsMiddlewareId)
	r.Bind(apis.CORS(apis.CORSConfig{
		AllowOrigins: s.cfg.Origins,
		AllowMethods: []string{"GET", "POST", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders: []string{"Authorization", "Content-Type", "Accept"},
		MaxAge:       3600,
	}))

	g := r.Group("/api/v1")
	// PocketBase refuses tokens it didn't make. Ours are checked in `as` below instead.
	g.Unbind(apis.DefaultLoadAuthTokenMiddlewareId, apis.DefaultRejectUnknownTokenMiddlewareId)
	g.Bind(apis.SkipSuccessActivityLog(), apis.BodyLimit(1<<20))

	public := func(h handler) func(*core.RequestEvent) error {
		return func(e *core.RequestEvent) error { out, err := h(e, nil); return s.reply(e, out, err) }
	}
	g.GET("/health", public(s.health))
	s.addSessionRoutes(g, public)
	g.GET("/me/wifi", s.loggedIn(s.myWifi))
	g.GET("/me/meals", s.loggedIn(s.myMeals))
	// Public: never put anything personal or secret in /content.
	g.GET("/content", public(s.getContent)).Bind(apis.Gzip())
	s.addScanRoutes(g)
	s.addAdminRoutes(g)
}

func (s *Server) health(*core.RequestEvent, *Caller) (any, error) {
	var n int
	if err := s.app.DB().NewQuery("SELECT count(*) FROM nights").Row(&n); err != nil {
		return nil, err
	}
	return obj{"ok": true, "server_time": stamp(s.now())}, nil
}

// --- simple per-person limits ------------------------------------------------------

type limiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func (l *limiter) recent(key string, now time.Time, per time.Duration) []time.Time {
	if l.hits == nil {
		l.hits = map[string][]time.Time{}
	}
	keep := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if now.Sub(t) < per {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(l.hits, key)
		return nil
	}
	l.hits[key] = keep
	return keep
}

// full says whether `max` hits were already recorded within `per`.
func (l *limiter) full(key string, now time.Time, max int, per time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recent(key, now, per)) >= max
}

func (l *limiter) hit(key string, now time.Time, per time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hits[key] = append(l.recent(key, now, per), now)
}
