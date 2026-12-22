package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// Website talks to the website backend. It only ever reads from it.
type Website struct {
	base, peopleKey string
	client          *http.Client
	slots           chan struct{} // at most this many calls at once, so a login rush can't overload the website
}

func newWebsite(cfg *Config) *Website {
	return &Website{base: cfg.WebsiteURL, peopleKey: cfg.PeopleKey, client: &http.Client{
		// A redirect could carry the login somewhere else, so never follow one.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, slots: make(chan struct{}, 10)}
}

type websitePass struct {
	Name   string `json:"name"`
	Paid   bool   `json:"paid"`
	IsGold bool   `json:"is_gold"`
}

type websitePerson struct {
	Email         string       `json:"email"`
	EmailVerified bool         `json:"email_verified"`
	FirstName     string       `json:"first_name"`
	LastName      string       `json:"last_name"`
	IgnusID       string       `json:"registration_code"`
	Phone         string       `json:"phone"`
	College       string       `json:"college"`
	HasGovtID     bool         `json:"has_govt_id"`
	HasCollegeID  bool         `json:"has_college_id"`
	Pass          *websitePass `json:"pass"`
}

func cleanEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

var errWebsiteLogin = errors.New("the website refused this login")

func (w *Website) get(ctx context.Context, path, token string, maxBytes int64, timeout time.Duration, into any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case w.slots <- struct{}{}:
		defer func() { <-w.slots }()
	case <-ctx.Done():
		return errors.New("website is busy")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", w.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	res, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		return errWebsiteLogin
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("website answered %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > maxBytes {
		return errors.New("website reply is too large")
	}
	return json.Unmarshal(data, into)
}

// whoIs asks the website who a login belongs to.
func (w *Website) whoIs(ctx context.Context, token string) (*websitePerson, error) {
	var r struct {
		User    *websitePerson `json:"user"`
		Profile *websitePerson `json:"profile"`
		Pass    *websitePass   `json:"pass"`
	}
	if err := w.get(ctx, "/api/accounts/me/", token, 4<<20, 8*time.Second, &r); err != nil {
		return nil, err
	}
	if r.User == nil || cleanEmail(r.User.Email) == "" {
		return nil, errors.New("website reply has no user")
	}
	p := *r.User
	if r.Profile != nil {
		p.IgnusID, p.Phone, p.College = r.Profile.IgnusID, r.Profile.Phone, r.Profile.College
		p.HasGovtID, p.HasCollegeID = r.Profile.HasGovtID, r.Profile.HasCollegeID
	}
	p.Pass = r.Pass
	return &p, nil
}

// checkLogin is whoIs with errors the app understands.
func (s *Server) checkLogin(ctx context.Context, token string) (*websitePerson, error) {
	if strings.TrimSpace(token) == "" {
		return nil, fail(400, "BAD_REQUEST", "website_access_token is missing.")
	}
	w, err := s.web.whoIs(ctx, token)
	if errors.Is(err, errWebsiteLogin) {
		return nil, fail(401, "WEBSITE_LOGIN_EXPIRED", "Please log in again.")
	}
	if err != nil {
		s.app.Logger().Warn("website check failed", "error", err.Error())
		return nil, fail(503, "WEBSITE_DOWN", "The Ignus website isn’t answering. Try again shortly.")
	}
	if !w.EmailVerified {
		return nil, fail(403, "EMAIL_NOT_VERIFIED", "Verify your email on the Ignus website first.")
	}
	return w, nil
}

// apply copies the website's fields only. Checks, blocks and assignments are never touched.
func (w *websitePerson) apply(p *Person) {
	p.Email = cleanEmail(w.Email)
	p.Name = strings.TrimSpace(strings.TrimSpace(w.FirstName) + " " + strings.TrimSpace(w.LastName))
	if p.Name == "" {
		p.Name = "(no name)" // never the email: names go into the offline list
	}
	if w.IgnusID != "" || !strings.HasPrefix(p.IgnusID, "GUEST-") {
		p.IgnusID = w.IgnusID
	}
	p.Phone, p.College, p.HasGovtID, p.HasCollegeID = w.Phone, w.College, w.HasGovtID, w.HasCollegeID
	p.PassName, p.PassPaid, p.PassGold = "", false, false
	if w.Pass != nil {
		p.PassName, p.PassPaid, p.PassGold = w.Pass.Name, w.Pass.Paid, w.Pass.IsGold
	}
	p.InWebsite, p.MissedLists = true, 0
}

func (p *Person) columns() dbx.Params {
	return dbx.Params{
		"email": p.Email, "name": p.Name, "ignus_id": p.IgnusID, "phone": p.Phone, "college": p.College,
		"pass_name": p.PassName, "pass_paid": p.PassPaid, "pass_gold": p.PassGold,
		"has_govt_id": p.HasGovtID, "has_college_id": p.HasCollegeID,
		"in_website": p.InWebsite, "missed_lists": p.MissedLists, "synced_at": p.SyncedAt,
	}
}

func newPersonRow(p *Person) dbx.Params {
	c := p.columns()
	c["id"], c["blocked_reason"], c["qr_version"], c["id_checked"], c["blocked"] = p.ID, "", 0, false, false
	return c
}

func (s *Server) warnUnknownPass(p *Person) {
	if p.PassName != "" && tierOf(p.PassName) == "" {
		s.app.Logger().Warn("unknown pass name: it gives no entry until rules.go knows it", "pass", p.PassName)
	}
}

// savePerson adds or updates one person from the website and returns their id.
func (s *Server) savePerson(w *websitePerson) (string, error) {
	var id string
	err := s.app.RunInTransaction(func(tx core.App) error {
		old, err := one[Person](tx.DB().Select("*").From("people").Where(dbx.HashExp{"email": cleanEmail(w.Email)}))
		if err != nil {
			return err
		}
		p := Person{ID: core.GenerateDefaultRandomId()}
		if old != nil {
			p = *old
		}
		w.apply(&p)
		p.SyncedAt = stamp(s.now())
		s.warnUnknownPass(&p)
		id = p.ID
		if old == nil {
			_, err = tx.DB().Insert("people", newPersonRow(&p)).Execute()
		} else {
			_, err = tx.DB().Update("people", p.columns(), dbx.HashExp{"id": p.ID}).Execute()
		}
		return err
	})
	return id, err
}

// --- people list -------------------------------------------------------------------

const peopleEvery = 3 * time.Minute

// syncPeople copies the website's people list, so scanners can look up everyone and new
// buyers appear without opening the app.
func (s *Server) syncPeople(ctx context.Context) error {
	var r struct {
		People []websitePerson `json:"people"`
	}
	if err := s.web.get(ctx, "/api/app/people", s.web.peopleKey, 32<<20, time.Minute, &r); err != nil {
		return err
	}
	return s.savePeople(r.People)
}

func (s *Server) savePeople(list []websitePerson) error {
	byEmail := map[string]*websitePerson{}
	for i := range list {
		if e := cleanEmail(list[i].Email); e != "" && list[i].EmailVerified {
			byEmail[e] = &list[i]
		}
	}
	return s.app.RunInTransaction(func(tx core.App) error {
		var existing []Person
		if err := tx.DB().Select("*").From("people").All(&existing); err != nil {
			return err
		}
		known := 0
		for _, p := range existing {
			if p.InWebsite {
				known++
			}
		}
		if len(byEmail) == 0 || len(byEmail)*5 < known*4 {
			return fmt.Errorf("people list has %d people but we know %d: ignored", len(byEmail), known)
		}
		now := stamp(s.now())
		for i := range existing {
			old := existing[i]
			p := old
			if w := byEmail[old.Email]; w != nil && old.Email != "" {
				w.apply(&p)
				delete(byEmail, old.Email)
			} else if old.InWebsite {
				p.MissedLists++ // one miss may be a glitch, two in a row means the account is gone
				p.InWebsite = p.MissedLists < 2
			}
			if p == old {
				continue
			}
			p.SyncedAt = now
			s.warnUnknownPass(&p)
			if _, err := tx.DB().Update("people", p.columns(), dbx.HashExp{"id": p.ID}).Execute(); err != nil {
				return err
			}
		}
		for _, w := range byEmail {
			p := Person{ID: core.GenerateDefaultRandomId(), SyncedAt: now}
			w.apply(&p)
			s.warnUnknownPass(&p)
			if _, err := tx.DB().Insert("people", newPersonRow(&p)).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
}

// start runs the background work until the server stops.
func (s *Server) start() {
	ctx, cancel := context.WithCancel(context.Background())
	s.app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error { cancel(); return e.Next() })
	if s.web.peopleKey == "" {
		return
	}
	go func() {
		for {
			if err := s.syncPeople(ctx); err != nil && ctx.Err() == nil {
				s.app.Logger().Warn("people list not copied", "error", err.Error())
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(peopleEvery):
			}
		}
	}()
}
