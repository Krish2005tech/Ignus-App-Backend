package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLogin(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	want(t, "bad website token", r.call("POST", "/session", "", obj{"website_access_token": "nope"}).status, 401)
	want(t, "no token", r.call("POST", "/session", "", obj{}).status, 400)
	p := outsider("new@example.com", "", false)
	p.EmailVerified = false
	r.edit(func() { r.logins["Bearer x"] = p })
	want(t, "unverified email", r.call("POST", "/session", "", obj{"website_access_token": "x"}).status, 403)
	want(t, "no login", r.call("GET", "/me", "", nil).status, 401)
	want(t, "health", r.call("GET", "/health", "", nil).status, 200)

	u := r.login(outsider("Asha@Example.com", "Imperial Gold", true))
	again := r.login(outsider("ASHA@example.com", "Imperial Gold", true))
	want(t, "same person from two phones", u.id(), again.id())
	if id := u.id(); id != strings.ToUpper(id) || len(id) != 15 {
		t.Errorf("id %q can't go in the QR", id)
	}

	r.edit(func() { r.down = true })
	want(t, "website down, new login", r.call("POST", "/session", "", obj{"website_access_token": "web-asha@example.com"}).status, 503)
	want(t, "website down, existing login", u.get("/me").status, 200)
	r.edit(func() { r.down = false })

	parts := strings.Split(u.access, ".")
	parts[3] = "9999999999"
	want(t, "changed token", r.call("GET", "/me", strings.Join(parts, "."), nil).status, 401)
	want(t, "refresh token used as access token", r.call("GET", "/me", u.refresh, nil).status, 401)
}

func TestRenewal(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	u := r.login(outsider("a@example.com", "Royal Gold", true))
	renew := func(token string) answer { return r.call("POST", "/session/refresh", "", obj{"refresh_token": token}) }

	r.wait(16 * time.Minute)
	want(t, "expired access token", u.get("/me").status, 401)
	first := renew(u.refresh)
	want(t, "renewal", first.status, 200)
	r.wait(50 * time.Second)
	want(t, "lost reply: the same tokens again", renew(u.refresh).body, first.body)
	next := first.body["refresh_token"].(string)
	second := renew(next)
	want(t, "next renewal", second.status, 200)
	r.wait(2 * time.Minute)
	want(t, "old token much later", renew(next).status, 401)
	want(t, "and that ends the login", renew(second.body["refresh_token"].(string)).status, 401)

	u = r.login(outsider("a@example.com", "Royal Gold", true))
	r.setClock("2027-02-09 23:50")
	want(t, "login still works at the end", renew(u.refresh).status, 200)
	r.setClock("2027-02-10 00:01")
	want(t, "all logins end", renew(u.refresh).status, 401)

	r.setClock("2027-01-30 20:00")
	u = r.login(outsider("b@example.com", "", false))
	want(t, "logout", r.call("POST", "/session/logout", "", obj{"refresh_token": u.refresh}).status, 200)
	want(t, "after logout", u.get("/me").status, 401)
}

func TestSyncAndPeopleList(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	p := outsider("ravi@example.com", "", false)
	p.HasGovtID, p.HasCollegeID = false, false
	u := r.login(p)
	want(t, "no pass yet", u.get("/me").body["pass"], nil)
	r.exec("UPDATE people SET id_checked = 1", nil)

	p.Pass, p.HasGovtID, p.HasCollegeID = &websitePass{"Royal Silver", true, false}, true, true
	r.edit(func() { r.logins["Bearer web-ravi@example.com"] = p })
	want(t, "sync", u.post("/me/sync", obj{"website_access_token": "web-ravi@example.com"}).status, 200)
	want(t, "lane after buying", u.get("/me").body["lane"], "SILVER")
	want(t, "ID check kept", u.get("/me").body["id_checked"], true)
	r.login(outsider("other@example.com", "", false))
	want(t, "someone else's website login", u.post("/me/sync", obj{"website_access_token": "web-other@example.com"}).status, 403)

	// The people list.
	list := []websitePerson{p}
	for _, n := range []string{"p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "other"} {
		list = append(list, outsider(n+"@example.com", "Imperial Gold", true))
	}
	r.edit(func() { r.list = list })
	sync := func() error { return r.s.syncPeople(t.Context()) }
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	want(t, "everyone copied", r.count("SELECT count(*) FROM people WHERE in_website"), 10)

	r.edit(func() { r.list = list[:3] })
	if sync() == nil {
		t.Error("a much shorter list must be refused")
	}
	r.edit(func() { r.list = nil })
	if sync() == nil {
		t.Error("an empty list must be refused")
	}
	want(t, "nothing changed", r.count("SELECT count(*) FROM people WHERE in_website"), 10)

	r.edit(func() { r.list = list[1:] }) // ravi deleted his account
	sync()
	want(t, "missing once", u.get("/me").body["lane"], "SILVER")
	sync()
	want(t, "missing twice", u.get("/me").body["lane"], nil)
}

// Every row of the table in plan_server2.md section 6.
func TestWhoGetsWhat(t *testing.T) {
	t.Parallel()
	nights := []Night{{Key: "EDM", Tiers: "IMPERIAL,EXECUTIVE,ROYAL,INSTITUTE"}, {Key: "PRONITE", Tiers: "IMPERIAL,EXECUTIVE,ROYAL,INSTITUTE,PRONITE"}}
	both, last, none := []string{"EDM", "PRONITE"}, []string{"PRONITE"}, []string{}
	out := func(pass string, gold, paid bool) *Person {
		return &Person{Email: "x@example.com", InWebsite: true, PassName: pass, PassGold: gold, PassPaid: paid, HasGovtID: true, HasCollegeID: true}
	}
	iitj := func(pass string) *Person {
		return &Person{Email: "b23cs0001@iitj.ac.in", InWebsite: true, PassName: pass, PassPaid: pass != "", PassGold: true}
	}
	blocked := out("Imperial Gold", true, true)
	blocked.Blocked = true
	noIDs := out("Imperial Gold", true, true)
	noIDs.HasGovtID = false
	fake := &Person{Email: "x@iitj.ac.in.example.com", InWebsite: true}
	unconfirmed := iitj("")
	unconfirmed.InWebsite = false
	org := func(vip bool) *Organiser { return &Organiser{Active: true, VIPLane: vip} }

	for _, c := range []struct {
		name   string
		p      *Person
		org    *Organiser
		guest  *Guest
		lane   string
		nights []string
		meals  bool
		wifi   string
		unlock bool
	}{
		{"Imperial Gold", out("Imperial Gold", true, true), nil, nil, "GOLD", both, true, "", true},
		{"Executive Silver", out("Executive Silver", false, true), nil, nil, "SILVER", both, true, "", true},
		{"Royal Silver", out("Royal Silver", false, true), nil, nil, "SILVER", both, false, "", true},
		{"Pronite Gold", out("Gold Pronite Pass", true, true), nil, nil, "GOLD", last, false, "", true},
		{"IDs missing", noIDs, nil, nil, "GOLD", both, true, "DOCS_REQUIRED", false},
		{"not paid", out("Imperial Gold", true, false), nil, nil, "", none, false, "NO_PASS", true},
		{"no pass", out("", false, false), nil, nil, "", none, false, "NO_PASS", true},
		{"unknown pass", out("Super Pass", true, true), nil, nil, "", none, false, "NO_PASS", true},
		{"IITJ", iitj(""), nil, nil, "GOLD", both, false, "NOT_ELIGIBLE", true},
		{"IITJ Executive", iitj("Executive Gold"), nil, nil, "GOLD", both, true, "NOT_ELIGIBLE", true},
		{"look-alike email", fake, nil, nil, "", none, false, "NO_PASS", false},
		{"IITJ email never confirmed", unconfirmed, org(true), nil, "", none, false, "NO_PASS", false},
		{"guest", out("", false, false), nil, &Guest{Lane: "VIP", Nights: "EDM"}, "VIP", []string{"EDM"}, false, "NOT_ELIGIBLE", true},
		{"guest who bought a pass", out("Royal Gold", true, true), nil, &Guest{Lane: "VIP", Nights: "EDM"}, "GOLD", both, false, "", true},
		{"organiser VIP", iitj(""), org(true), nil, "VIP", both, false, "NOT_ELIGIBLE", true},
		{"organiser VIP Executive", iitj("Executive Gold"), org(true), nil, "VIP", both, true, "NOT_ELIGIBLE", true},
		{"organiser, no VIP", iitj(""), org(false), nil, "GOLD", both, false, "NOT_ELIGIBLE", true},
		{"organiser turned off", iitj(""), &Organiser{VIPLane: true}, nil, "GOLD", both, false, "NOT_ELIGIBLE", true},
		{"blocked", blocked, nil, nil, "", none, false, "NO_PASS", true},
	} {
		a := judge(c.p, c.org, c.guest, nights)
		want(t, c.name+": lane", a.Lane, c.lane)
		want(t, c.name+": nights", a.Nights, c.nights)
		want(t, c.name+": meals", a.Meals, c.meals)
		want(t, c.name+": wifi", a.wifiBlocker(), c.wifi)
		want(t, c.name+": unlocked", a.Unlocked, c.unlock)
	}
}

func TestBrowserAccessAndClosedTables(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	pre := func(origin string) string {
		q := httptest.NewRequest("OPTIONS", "/api/v1/me", nil)
		q.Header.Set("Origin", origin)
		q.Header.Set("Access-Control-Request-Method", "GET")
		q.Header.Set("Access-Control-Request-Headers", "authorization")
		w := httptest.NewRecorder()
		r.http.ServeHTTP(w, q)
		return w.Header().Get("Access-Control-Allow-Origin")
	}
	want(t, "the Android app", pre("https://localhost"), "https://localhost")
	want(t, "another website", pre("https://evil.example"), "")

	r.login(outsider("a@example.com", "Imperial Gold", true))
	for _, table := range []string{"people", "wifi_logins", "mess_codes", "sessions", "organisers", "scans", "audit"} {
		w := httptest.NewRecorder()
		r.http.ServeHTTP(w, httptest.NewRequest("GET", "/api/collections/"+table+"/records", nil))
		if w.Code == 200 {
			t.Errorf("table %s is open to everyone: %s", table, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	r.http.ServeHTTP(w, httptest.NewRequest("POST", "/api/collections/users/records", strings.NewReader(`{}`)))
	want(t, "PocketBase sign-up", w.Code, 404)
}
