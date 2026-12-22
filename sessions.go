package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
)

// Server 2's own logins. Tokens are calculated from SERVER_KEY, so nothing secret is stored and
// a repeated renewal can return exactly the same tokens.
//
//	access:  a.<session>.<number>.<expires, unix seconds>.<mac>   lasts 15 minutes
//	refresh: r.<session>.<number>.0.<mac>                         used once, then number goes up
const (
	accessLife  = 15 * time.Minute
	refreshSlop = time.Minute // a renewal may be repeated for this long, for replies lost on a weak network
)

type Session struct {
	ID        string `db:"id"`
	Person    string `db:"person"`
	Number    int64  `db:"number"`
	RotatedAt int64  `db:"rotated_at"` // unix ms
	ExpiresAt int64  `db:"expires_at"` // unix ms
}

// Caller is the logged-in person.
type Caller struct {
	*Access
	Session string
}

func (s *Server) mac(purpose, message string) []byte {
	h := hmac.New(sha256.New, s.cfg.ServerKey)
	h.Write([]byte(purpose + "\x00" + message))
	return h.Sum(nil)
}

func (s *Server) token(kind, session string, number, expires int64) string {
	t := fmt.Sprintf("%s.%s.%d.%d", kind, session, number, expires)
	return t + "." + base64.RawURLEncoding.EncodeToString(s.mac("session", t))
}

func (s *Server) readToken(kind, token string) (session string, number, expires int64, ok bool) {
	f := strings.Split(token, ".")
	if len(f) != 5 || f[0] != kind {
		return
	}
	got, err := base64.RawURLEncoding.DecodeString(f[4])
	if err != nil || !hmac.Equal(got, s.mac("session", strings.Join(f[:4], "."))) {
		return
	}
	number, err1 := strconv.ParseInt(f[2], 10, 64)
	expires, err2 := strconv.ParseInt(f[3], 10, 64)
	return f[1], number, expires, err1 == nil && err2 == nil
}

func (s *Server) tokens(x *Session) obj {
	expires := min(time.UnixMilli(x.RotatedAt).Add(accessLife).Unix(), x.ExpiresAt/1000)
	return obj{
		"access_token":  s.token("a", x.ID, x.Number, expires),
		"refresh_token": s.token("r", x.ID, x.Number, 0),
	}
}

func errLogin() error { return fail(401, "UNAUTHORIZED", "Please log in again.") }

func (s *Server) addSessionRoutes(g *router.RouterGroup[*core.RequestEvent], public func(handler) func(*core.RequestEvent) error) {
	g.POST("/session", public(s.openSession))
	g.POST("/session/refresh", public(s.refreshSession))
	g.POST("/session/logout", public(s.closeSession))
	g.GET("/me", s.loggedIn(s.getMe))
	g.POST("/me/sync", s.loggedIn(s.syncMe))
}

func (s *Server) openSession(e *core.RequestEvent, _ *Caller) (any, error) {
	in, err := body[struct {
		Token string `json:"website_access_token"`
	}](e)
	if err != nil {
		return nil, err
	}
	if !s.now().Before(s.cfg.SessionUntil) {
		return nil, fail(403, "FEST_OVER", "Ignus 2027 is over.")
	}
	w, err := s.checkLogin(e.Request.Context(), in.Token)
	if err != nil {
		return nil, err
	}
	person, err := s.savePerson(w)
	if err != nil {
		return nil, err
	}
	x := &Session{ID: core.GenerateDefaultRandomId(), Person: person, Number: 1, RotatedAt: s.now().UnixMilli(), ExpiresAt: s.cfg.SessionUntil.UnixMilli()}
	_, err = s.app.NonconcurrentDB().Insert("sessions", dbx.Params{"id": x.ID, "person": x.Person, "number": x.Number, "rotated_at": x.RotatedAt, "expires_at": x.ExpiresAt}).Execute()
	if err != nil {
		return nil, err
	}
	return s.tokens(x), nil
}

type refreshBody struct {
	Token string `json:"refresh_token"`
}

func (s *Server) refreshSession(e *core.RequestEvent, _ *Caller) (any, error) {
	in, err := body[refreshBody](e)
	if err != nil {
		return nil, err
	}
	id, number, _, ok := s.readToken("r", in.Token)
	if !ok {
		return nil, errLogin()
	}
	var out obj
	err = s.app.RunInTransaction(func(tx core.App) error {
		x, err := one[Session](tx.DB().Select("*").From("sessions").Where(dbx.HashExp{"id": id}))
		if err != nil {
			return err
		}
		now := s.now().UnixMilli()
		if x == nil || now >= x.ExpiresAt {
			return nil
		}
		switch {
		case number == x.Number:
			x.Number++
			x.RotatedAt = now
			_, err = tx.DB().Update("sessions", dbx.Params{"number": x.Number, "rotated_at": now}, dbx.HashExp{"id": id}).Execute()
			out = s.tokens(x)
		case number == x.Number-1 && now-x.RotatedAt <= refreshSlop.Milliseconds():
			out = s.tokens(x) // the last reply got lost: send the same tokens again
		default:
			// An old token was used again: someone may have copied it, so end this login.
			_, err = tx.DB().Delete("sessions", dbx.HashExp{"id": id}).Execute()
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errLogin()
	}
	return out, nil
}

func (s *Server) closeSession(e *core.RequestEvent, _ *Caller) (any, error) {
	in, err := body[refreshBody](e)
	if err != nil {
		return nil, err
	}
	if id, _, _, ok := s.readToken("r", in.Token); ok {
		if _, err := s.app.NonconcurrentDB().Delete("sessions", dbx.HashExp{"id": id}).Execute(); err != nil {
			return nil, err
		}
	}
	return done, nil
}

func (s *Server) caller(e *core.RequestEvent) (*Caller, error) {
	token, ok := strings.CutPrefix(e.Request.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return nil, errLogin()
	}
	id, _, expires, ok := s.readToken("a", token)
	if !ok || s.now().Unix() >= expires {
		return nil, errLogin()
	}
	x, err := one[Session](s.app.DB().Select("*").From("sessions").Where(dbx.HashExp{"id": id}))
	if err != nil {
		return nil, err
	}
	if x == nil {
		return nil, errLogin()
	}
	a, err := loadAccess(s.app.DB(), x.Person)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, errLogin()
	}
	return &Caller{Access: a, Session: x.ID}, nil
}

func (s *Server) guarded(allowed func(*Caller) error, h handler) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		me, err := s.caller(e)
		if err == nil && allowed != nil {
			err = allowed(me)
		}
		if err != nil {
			return s.reply(e, nil, err)
		}
		out, err := h(e, me)
		return s.reply(e, out, err)
	}
}

func (s *Server) loggedIn(h handler) func(*core.RequestEvent) error { return s.guarded(nil, h) }

// Scanner and admin rights are read from the database on every request, so removing someone works at once.
func (s *Server) scanner(h handler) func(*core.RequestEvent) error {
	return s.guarded(func(me *Caller) error {
		if me.Org == nil || !(me.Org.CanScan || me.Org.IsAdmin) {
			return fail(403, "NO_SCANNER_ACCESS", "You do not have scanner access.")
		}
		return nil
	}, h)
}

func (s *Server) admin(h handler) func(*core.RequestEvent) error {
	return s.guarded(func(me *Caller) error {
		if me.Org == nil || !me.Org.IsAdmin {
			return fail(403, "ADMIN_ONLY", "Admins only.")
		}
		return nil
	}, h)
}
