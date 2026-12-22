package main

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

func (u *user) patch(path string, in any) answer { return u.r.call("PATCH", path, u.access, in) }

func (u *user) list(path, key string) []any {
	u.r.t.Helper()
	a := u.get(path)
	l, ok := a.body[key].([]any)
	if a.status != 200 || !ok {
		u.r.t.Fatalf("GET %s: %d %s", path, a.status, a.raw)
	}
	return l
}

func lastAudit(u *user) map[string]any { return u.list("/admin/audit", "entries")[0].(map[string]any) }

func TestAdminOnly(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	scanner, admin := r.organiser("B23EE1002", true, true, false), r.organiser("B22AD0001", false, false, true)
	for _, c := range [][2]string{
		{"GET", "/admin/dashboard"}, {"POST", "/admin/nights/EDM/open"}, {"POST", "/admin/nights/EDM/close"}, {"PATCH", "/admin/nights/EDM"}, {"GET", "/admin/nights/EDM/admissions"},
		{"POST", "/admin/nights/EDM/readmit"}, {"GET", "/admin/team"}, {"POST", "/admin/team"}, {"PATCH", "/admin/team/x"}, {"POST", "/admin/team/import"}, {"GET", "/admin/people?filter=guests"},
		{"POST", "/admin/people/x/id-check"}, {"POST", "/admin/people/x/block"}, {"POST", "/admin/guest-passes"}, {"GET", "/admin/audit"}, {"POST", "/admin/audit/export"},
	} {
		want(t, "scanner: "+c[1], r.call(c[0], c[1], scanner.access, obj{}).status, 403)
		want(t, "nobody: "+c[1], r.call(c[0], c[1], "", obj{}).status, 401)
	}
	want(t, "admin", admin.get("/admin/dashboard").status, 200)
	r.exec("UPDATE organisers SET is_admin = 0", nil)
	want(t, "removed admin, next request", admin.get("/admin/dashboard").status, 403)
}

func TestNightsAndReadmit(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	admin := r.organiser("B22AD0001", true, false, true)
	p := r.login(outsider("a@example.com", "Imperial Gold", true))
	active := func() any { return admin.get("/scan/state").body["active_night_id"] }

	want(t, "unknown night", admin.post("/admin/nights/NOPE/open", nil).status, 404)
	admin.post("/admin/nights/PRONITE/open", nil)
	admin.post("/admin/nights/EDM/open", nil)
	want(t, "opening one closes the other", []any{active(), r.count("SELECT count(*) FROM nights WHERE is_open")}, []any{"EDM", 1})
	admin.scan(p.qr(r.s.now()), "L-GOLD")
	want(t, "the participant sees it", p.get("/me").body["nights"].([]any)[0].(map[string]any)["admitted_at"], stamp(r.s.now()))
	list := admin.list("/admin/nights/EDM/admissions?q=A", "admissions")
	want(t, "in the list", list[0].(map[string]any)["admitted_nights"], []string{"EDM"})

	// A phone that was offline scanned them at 20:05. The admin re-admits at 20:10. The phone syncs at 20:15.
	r.wait(5 * time.Minute)
	late := p.offlineScan("EDM", "L-HELP", r.s.now())
	r.wait(5 * time.Minute)
	want(t, "no reason", admin.post("/admin/nights/EDM/readmit", obj{"person_id": p.id()}).status, 400)
	want(t, "re-admit", admin.post("/admin/nights/EDM/readmit", obj{"person_id": p.id(), "reason": "Went to the medical tent"}).status, 200)
	want(t, "only once", admin.post("/admin/nights/EDM/readmit", obj{"person_id": p.id(), "reason": "again"}).status, 404)
	r.wait(5 * time.Minute)
	admin, p = r.login(outsider("b22ad0001@iitj.ac.in", "", false)), r.login(outsider("a@example.com", "Imperial Gold", true))
	want(t, "late offline entry", admin.send(late), []string{duplicate})
	want(t, "they can still use the re-admission", admin.scan(p.qr(r.s.now()), "L-GOLD").body["result"], "ADMITTED")
	want(t, "changes for the phones", fmt.Sprint(func() (out []any) {
		for _, c := range admin.list("/scan/entries", "changes") {
			out = append(out, c.(map[string]any)["type"])
		}
		return
	}()), "[in out in]")

	d := admin.get("/admin/dashboard").body
	double := d["double_entries"].([]any)[0].(map[string]any)
	want(t, "double entry is shown with both lanes", []any{double["person_id"], len(double["entries"].([]any)), double["entries"].([]any)[0].(map[string]any)["lane_id"]}, []any{p.id(), 2, "L-GOLD"})
	want(t, "re-admission is shown", d["readmits"].([]any)[0].(map[string]any)["reason"], "Went to the medical tent")
	edm := d["nights"].([]any)[0].(map[string]any)
	want(t, "counts", []any{edm["admitted"], edm["by_lane"], edm["refused"]}, []any{1, obj{"GOLD": 1}, 1})

	want(t, "VIP single entry", admin.patch("/admin/nights/EDM", obj{"vip_single_entry": true}).status, 200)
	want(t, "saved", admin.list("/scan/state", "nights")[0].(map[string]any)["vip_single_entry"], true)
	want(t, "nothing to change", admin.patch("/admin/nights/EDM", obj{"is_open": false}).status, 400)
	admin.post("/admin/nights/EDM/close", nil)
	want(t, "closed", active(), nil)
	want(t, "in the audit log", lastAudit(admin)["action"], "Closed scanning")

	before := admin.get("/scan/entries").body["cursor"].(string)
	if err := renameDatabase(r.s.app); err != nil {
		t.Fatal(err)
	}
	want(t, "after a restore, phones start again", admin.get("/scan/entries?since=" + before).body["reset"], true)
}

func TestTeam(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	admin := r.organiser("B22AD0001", true, true, true)
	member := obj{"name": "Diya Verma", "roll_no": "b24 ee1012", "phone": "", "team": "Hospitality", "vip_lane": true, "can_scan": true, "is_admin": false}
	want(t, "add", admin.post("/admin/team", member).status, 200)
	want(t, "twice", admin.post("/admin/team", member).status, 409)
	want(t, "bad roll number", admin.post("/admin/team", obj{"name": "X", "roll_no": "a@b"}).status, 400)
	diya := r.login(outsider("b24ee1012@iitj.ac.in", "", false))
	want(t, "she can scan", diya.get("/scan/state").status, 200)
	want(t, "VIP", diya.get("/me").body["lane"], "VIP")

	find := func(roll string) map[string]any {
		for _, m := range admin.list("/admin/team", "members") {
			if m.(map[string]any)["roll_no"] == roll {
				return m.(map[string]any)
			}
		}
		return nil
	}
	want(t, "has an account", find("B24EE1012")["has_account"], true)
	id := find("B24EE1012")["id"].(string)
	want(t, "turn off", admin.patch("/admin/team/"+id, obj{"active": false}).status, 200)
	want(t, "she can't scan", diya.get("/scan/state").status, 403)
	want(t, "back to a normal student", diya.get("/me").body["lane"], "GOLD")
	want(t, "someone else's roll number", admin.patch("/admin/team/"+id, obj{"roll_no": "B22AD0001"}).status, 409)

	me := find("B22AD0001")["id"].(string)
	for _, own := range []obj{{"is_admin": false}, {"active": false}, {"roll_no": "B99ZZ0000"}} {
		want(t, "own access", admin.patch("/admin/team/"+me, own).status, 409)
	}
	want(t, "own team name", admin.patch("/admin/team/"+me, obj{"team": "Security"}).status, 200)

	rows := []obj{{"name": "Diya V", "roll_no": "B24EE1012", "team": "Pronite", "vip_lane": false, "can_scan": true, "is_admin": false}, {"name": "Me", "roll_no": "B22AD0001", "is_admin": false}, {"name": "New", "roll_no": "B25NW0001"}}
	want(t, "one bad row stops the import", admin.post("/admin/team/import", obj{"members": append(rows, obj{"name": "", "roll_no": "B25NW0002"}), "file_name": "t.csv"}).status, 400)
	want(t, "nothing imported", find("B25NW0001") == nil, true)
	want(t, "import", admin.post("/admin/team/import", obj{"members": rows, "file_name": "t.csv"}).status, 200)
	d := find("B24EE1012")
	want(t, "updated and active again", []any{d["name"], d["team"], d["active"], d["vip_lane"]}, []any{"Diya V", "Pronite", true, false})
	want(t, "the file didn't lock me out", admin.get("/admin/team").status, 200)
	want(t, "source", find("B25NW0001")["source"], "CSV:t.csv")

	if err := addAdmin(r.s.app, "b20fa0001", "First Admin", r.s.now()); err != nil {
		t.Fatal(err)
	}
	want(t, "add-admin command", r.login(outsider("b20fa0001@iitj.ac.in", "", false)).get("/admin/team").status, 200)
}

func TestPeopleAndGuests(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.open("EDM")
	admin := r.organiser("B22AD0001", false, true, true)
	p := r.login(outsider("buyer@example.com", "Royal Gold", true))
	noPass := r.login(outsider("plain@example.com", "", false))
	noIDs := outsider("noid@example.com", "Royal Gold", true)
	noIDs.HasCollegeID = false
	missing := r.login(noIDs)
	counts := func() any { return admin.get("/admin/people?filter=blocked").body["counts"] }
	want(t, "counts", counts(), obj{"ids_to_check": 2, "ids_checked": 0, "pass_active": 3, "pass_pending": 1, "guests": 0, "blocked": 0})
	want(t, "unknown filter", admin.get("/admin/people?filter=all").status, 400)
	want(t, "check", admin.post("/admin/people/"+p.id()+"/id-check", obj{"checked": true}).status, 200)
	want(t, "nothing uploaded", admin.post("/admin/people/"+missing.id()+"/id-check", obj{"checked": true}).status, 409)
	want(t, "checked", len(admin.list("/admin/people?filter=ids_checked&q=BUYER", "people")), 1)

	want(t, "block needs a reason", admin.post("/admin/people/"+p.id()+"/block", obj{"blocked": true}).status, 400)
	want(t, "block", admin.post("/admin/people/"+p.id()+"/block", obj{"blocked": true, "reason": "Refunded"}).status, 200)
	want(t, "blocked", []any{p.get("/me").body["lane"], p.get("/me").body["pass"].(map[string]any)["status"]}, []any{nil, "REVOKED"})
	want(t, "still blocked after a website update", func() any {
		p.post("/me/sync", obj{"website_access_token": "web-buyer@example.com"})
		return p.get("/me").body["lane"]
	}(), nil)
	admin.post("/admin/people/"+p.id()+"/block", obj{"blocked": false})
	want(t, "unblock", p.get("/me").body["lane"], "GOLD")

	guest := func(email string, more obj) answer {
		in := obj{"request_id": newScanID(), "name": "Guest " + email, "email": email, "phone": "", "lane": "VIP", "nights": []string{"EDM"}, "reason": "Artist's family"}
		for k, v := range more {
			in[k] = v
		}
		return admin.post("/admin/guest-passes", in)
	}
	for name, a := range map[string]answer{
		"has a pass": guest("buyer@example.com", nil), "IITJ": guest("b23cs0001@iitj.ac.in", nil),
	} {
		want(t, name, a.status, 409)
	}
	for name, a := range map[string]answer{
		"no reason": guest("", obj{"reason": " "}), "no night": guest("", obj{"nights": []string{"NOPE"}}), "bad lane": guest("", obj{"lane": "ANY"}), "bad email": guest("not an email", nil),
	} {
		want(t, name, a.status, 400)
	}

	again := obj{"request_id": newScanID(), "email": "new@example.com"}
	first := guest("new@example.com", again)
	want(t, "guest", first.status, 200)
	want(t, "same request twice", guest("new@example.com", again).raw, first.raw)
	want(t, "a second pass", guest("new@example.com", nil).status, 409)
	want(t, "one pass", r.count("SELECT count(*) FROM guest_passes"), 1)
	want(t, "who, why, what", lastAudit(admin)["action"], "Gave guest pass: VIP lane, EDM Night (Artist's family)")
	found := admin.list("/scan/lookup?q="+url.QueryEscape("GUEST-0001"), "people")
	want(t, "found at the gate before signing up", found[0].(map[string]any)["lane"], "VIP")
	want(t, "manual entry", admin.post("/scan/admit", obj{"person_id": first.body["id"], "lane_id": "L-VIP", "scan_id": newScanID()}).body["message"], "EDM Night · guest")
	g := r.login(outsider("New@example.com", "", false))
	want(t, "linked to their account", []any{g.id(), g.get("/me").body["entitlements"].(map[string]any)["nights"]}, []any{first.body["id"], []string{"EDM"}})
	want(t, "and gets a QR", g.get("/me/qr-secret").status, 200)
	want(t, "no email", guest("", nil).status, 200)
	want(t, "another without email", guest("", nil).status, 200)
	want(t, "existing person without a pass", guest("plain@example.com", nil).body["id"], noPass.id())
	want(t, "guests", counts().(map[string]any)["guests"], 4)
}

func TestAuditExport(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	admin := r.organiser("B22AD0001", false, false, true)
	if err := addAudit(r.s.app, r.s.now(), "A", "Blocked pass (x, y)", "=HYPERLINK(1)"); err != nil {
		t.Fatal(err)
	}
	try := func(password string) answer { return admin.post("/admin/audit/export", obj{"password": password}) }
	want(t, "wrong password", try("nope").status, 403)
	a := try("export-password")
	want(t, "export", []any{a.status, strings.Contains(a.raw, `2027-01-30 20:00:00,A,"Blocked pass (x, y)",'=HYPERLINK(1)`)}, []any{200, true})
	want(t, "the export is logged", lastAudit(admin)["action"], "Exported audit log")
	for range 4 {
		try("nope")
	}
	want(t, "after 5 wrong tries, even the right one waits", try("export-password").status, 429)
	r.wait(14 * time.Minute)
	want(t, "14 minutes later", try("export-password").status, 429)
	r.wait(2 * time.Minute)
	admin = r.login(outsider("b22ad0001@iitj.ac.in", "", false))
	want(t, "16 minutes later", try("export-password").status, 200)
}
