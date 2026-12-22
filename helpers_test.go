package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
)

// rig is a full Server 2 with an empty database, a fake website and a clock we control.
type rig struct {
	t    testing.TB
	s    *Server
	http http.Handler

	mu     sync.Mutex
	clock  time.Time
	logins map[string]websitePerson // website token → person
	list   []websitePerson
	down   bool
}

func at(t testing.TB, s string) time.Time {
	x, err := parseIST(s)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func newRig(t testing.TB) *rig {
	t.Helper()
	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: t.TempDir(), DBConnect: openDB})
	if err != nil {
		t.Fatal(err)
	}
	checkTypedTimes(app)
	r := &rig{t: t, logins: map[string]websitePerson{}, clock: at(t, "2027-01-30 20:00")}
	web := httptest.NewServer(http.HandlerFunc(r.website))
	r.s = newServer(app, &Config{
		WebsiteURL: web.URL, PeopleKey: "people-key", ServerKey: []byte("test-key-test-key-test-key-test-key"),
		Origins: []string{"https://localhost"}, ExportPassword: "export-password",
		SessionUntil: at(t, "2027-02-10 00:00"), FestOverAt: at(t, "2027-02-02 00:00"),
	})
	r.s.now = func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.clock }
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	r.s.addRoutes(router)
	if r.http, err = router.BuildMux(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { web.Close(); app.Cleanup() })
	return r
}

func (r *rig) setClock(s string)    { r.mu.Lock(); r.clock = at(r.t, s); r.mu.Unlock() }
func (r *rig) wait(d time.Duration) { r.mu.Lock(); r.clock = r.clock.Add(d); r.mu.Unlock() }
func (r *rig) edit(f func())        { r.mu.Lock(); defer r.mu.Unlock(); f() }

func (r *rig) website(w http.ResponseWriter, q *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	token := q.Header.Get("Authorization")
	if r.down {
		w.WriteHeader(502)
		return
	}
	if q.URL.Path == "/api/app/people" {
		if token != "Bearer people-key" {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"people": r.list})
		return
	}
	p, ok := r.logins[token]
	if !ok {
		w.WriteHeader(401)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"user": p, "profile": p, "pass": p.Pass})
}

type answer struct {
	status int
	body   map[string]any
	raw    string
}

func (r *rig) call(method, path, token string, in any) answer {
	var data io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		data = bytes.NewReader(b)
	}
	q := httptest.NewRequest(method, "/api/v1"+path, data)
	q.Header.Set("Content-Type", "application/json")
	if token != "" {
		q.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	r.http.ServeHTTP(w, q)
	a := answer{status: w.Code, raw: w.Body.String()}
	if json.Unmarshal(w.Body.Bytes(), &a.body) == nil {
		sorted, _ := json.Marshal(a.body) // PocketBase writes keys in random order
		a.raw = string(sorted)
	}
	return a
}

// user is a logged-in phone.
type user struct {
	r               *rig
	email           string
	access, refresh string
}

func outsider(email, pass string, gold bool) websitePerson {
	p := websitePerson{Email: email, EmailVerified: true, FirstName: "Test", LastName: strings.ToUpper(strings.Split(email, "@")[0]), IgnusID: "IG-TES-1", Phone: "9000000001", College: "Example College", HasGovtID: true, HasCollegeID: true}
	if pass != "" {
		p.Pass = &websitePass{Name: pass, Paid: true, IsGold: gold}
	}
	return p
}

func (r *rig) login(p websitePerson) *user {
	r.t.Helper()
	r.edit(func() { r.logins["Bearer web-"+p.Email] = p })
	a := r.call("POST", "/session", "", obj{"website_access_token": "web-" + p.Email})
	if a.status != 200 {
		r.t.Fatalf("login %s: %d %s", p.Email, a.status, a.raw)
	}
	return &user{r, p.Email, a.body["access_token"].(string), a.body["refresh_token"].(string)}
}

func (u *user) get(path string) answer          { return u.r.call("GET", path, u.access, nil) }
func (u *user) post(path string, in any) answer { return u.r.call("POST", path, u.access, in) }

func (u *user) id() string { return u.get("/me").body["id"].(string) }

// organiser puts someone on the team directly in the database and logs them in.
func (r *rig) organiser(roll string, vip, scan, admin bool) *user {
	r.t.Helper()
	r.exec("INSERT INTO organisers (id,name,roll_no,email,phone,team,vip_lane,can_scan,is_admin,active,source,added_at) VALUES ({:id},{:name},{:roll},{:email},'','Core',{:v},{:s},{:a},1,'TEST','')",
		dbx.Params{"id": core.GenerateDefaultRandomId(), "name": "Org " + roll, "roll": roll, "email": cleanEmail(roll) + instiDomain, "v": vip, "s": scan, "a": admin})
	return r.login(outsider(cleanEmail(roll)+instiDomain, "", false))
}

func (r *rig) exec(sql string, p dbx.Params) {
	r.t.Helper()
	if _, err := r.s.app.NonconcurrentDB().NewQuery(sql).Bind(p).Execute(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) count(sql string) int {
	r.t.Helper()
	var n int
	if err := r.s.app.DB().NewQuery(sql).Row(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func want(t testing.TB, what string, got, expected any) {
	t.Helper()
	g, _ := json.Marshal(got)
	e, _ := json.Marshal(expected)
	if string(g) != string(e) {
		t.Errorf("%s: got %s, want %s", what, g, e)
	}
}
