package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
)

// qr makes this person's QR for a time, like their phone does.
func (u *user) qr(at time.Time) string {
	u.r.t.Helper()
	a := u.get("/me/qr-secret")
	if a.status != 200 {
		u.r.t.Fatalf("qr-secret: %s", a.raw)
	}
	seed, _ := base64.StdEncoding.DecodeString(a.body["secret"].(string))
	return makeQR(a.body["id"].(string), at.Unix()/15, ed25519.NewKeyFromSeed(seed))
}

func makeQR(id string, window int64, key ed25519.PrivateKey) string {
	return fmt.Sprintf("IG2.%s.%d.%s", id, window, b32.EncodeToString(ed25519.Sign(key, fmt.Appendf(nil, "IG2|%s|%d", id, window))))
}

var scanNumber int
var scanLock sync.Mutex

func newScanID() string {
	scanLock.Lock()
	defer scanLock.Unlock()
	scanNumber++
	return fmt.Sprintf("SCAN-%06d", scanNumber)
}

func (r *rig) open(night string) {
	r.exec("UPDATE nights SET is_open = (key = {:k})", dbx.Params{"k": night})
}

func (u *user) scan(token, lane string) answer {
	return u.post("/scan/validate", obj{"token": token, "lane_id": lane, "scan_id": newScanID()})
}

func TestScanResults(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	gate := r.organiser("B23EE1002", true, true, false)
	now := r.s.now
	gold := r.login(outsider("gold@example.com", "Imperial Gold", true))
	silver := r.login(outsider("silver@example.com", "Royal Silver", false))
	last := r.login(outsider("pronite@example.com", "Gold Pronite Pass", true))
	vip := r.organiser("B23ME0009", true, false, false)
	iitj := r.login(outsider("b23cs0009@iitj.ac.in", "", false))
	expect := func(name, token, lane, result string) map[string]any {
		t.Helper()
		a := gate.scan(token, lane)
		want(t, name, a.body["result"], result)
		want(t, name+" status", a.status, 200)
		return a.body
	}

	expect("no night open", gold.qr(now()), "L-GOLD", "NO_ACTIVE_PRONITE")
	r.open("PRONITE")
	expect("wrong day", gold.qr(now()), "L-GOLD", "GATES_CLOSED")
	r.open("EDM")
	want(t, "unknown lane", gate.scan(gold.qr(now()), "L-NOPE").status, 400)
	expect("not our QR", "https://example.com", "L-GOLD", "INVALID")
	expect("old screenshot", gold.qr(now().Add(-31*time.Second)), "L-GOLD", "EXPIRED")
	expect("from the future", gold.qr(now().Add(31*time.Second)), "L-GOLD", "EXPIRED")
	_, wrong, _ := ed25519.GenerateKey(nil)
	expect("forged", makeQR(gold.id(), now().Unix()/15, wrong), "L-GOLD", "INVALID")
	expect("unknown person", makeQR("AAAAAAAAAAAAAAA", now().Unix()/15, wrong), "L-GOLD", "INVALID")
	mine := gold.qr(now())
	expect("changed last letter", mine[:len(mine)-1]+map[bool]string{true: "B", false: "A"}[mine[len(mine)-1] == 'A'], "L-GOLD", "INVALID")
	expect("someone else's id", strings.Replace(mine, gold.id(), silver.id(), 1), "L-SILVER", "INVALID")
	want(t, "none of that used an entry", r.count("SELECT count(*) FROM admissions"), 0)

	expect("wrong lane", gold.qr(now()), "L-SILVER", "WRONG_LANE")
	first := expect("right lane", gold.qr(now()), "L-GOLD", "ADMITTED")
	r.wait(time.Minute)
	again := expect("second time", gold.qr(now()), "L-HELP", "ALREADY_ADMITTED")
	want(t, "first time shown", []any{again["first_at"], again["first_lane_id"]}, []any{first["at"], "L-GOLD"})
	expect("Pronite pass on EDM night", last.qr(now()), "L-GOLD", "NOT_ENTITLED")
	expect("IITJ", iitj.qr(now()), "L-GOLD", "ADMITTED")
	expect("silver at Help Desk", silver.qr(now()), "L-HELP", "ADMITTED")
	expect("VIP", vip.qr(now()), "L-VIP", "VIP_ADMITTED")
	expect("VIP again", vip.qr(now()), "L-VIP", "VIP_ADMITTED")
	r.exec("UPDATE nights SET vip_single_entry = 1", nil)
	expect("VIP single entry", vip.qr(now()), "L-VIP", "ALREADY_ADMITTED")
	want(t, "one entry each", r.count("SELECT count(*) FROM admissions"), 4)
	want(t, "one change each", r.count("SELECT count(*) FROM entry_changes"), 4)

	blocked := silver.qr(now())
	r.exec("UPDATE people SET blocked = 1 WHERE email = 'silver@example.com'", nil)
	expect("blocked", blocked, "L-SILVER", "PASS_INACTIVE")
	want(t, "blocked: no more QR", silver.get("/me/qr-secret").status, 403)

	want(t, "leaked key: old QR", func() any {
		old := iitj.qr(now())
		r.exec("UPDATE people SET qr_version = 1 WHERE email = 'b23cs0009@iitj.ac.in'", nil)
		return gate.scan(old, "L-GOLD").body["result"]
	}(), "INVALID")

	// After midnight it is still the same night. The next evening it isn't.
	r.wait(5 * time.Hour)
	gate = r.login(outsider("b23ee1002@iitj.ac.in", "", false))
	expect("1 in the morning", last.r.login(outsider("late@example.com", "Royal Gold", true)).qr(now()), "L-GOLD", "ADMITTED")
	r.setClock("2027-01-31 20:00")
	gate = r.login(outsider("b23ee1002@iitj.ac.in", "", false))
	last = r.login(outsider("pronite@example.com", "Gold Pronite Pass", true))
	expect("yesterday's night still open", last.qr(now()), "L-GOLD", "GATES_CLOSED")
	r.open("PRONITE")
	expect("Pronite pass on 31 Jan", last.qr(now()), "L-GOLD", "ADMITTED")

	want(t, "history is newest first", gate.get("/scan/history").body["scans"].([]any)[0].(map[string]any)["result"], "ADMITTED")
	r.setClock("2027-02-02 00:01")
	last = r.login(outsider("pronite@example.com", "Gold Pronite Pass", true))
	want(t, "no QR after the fest", last.get("/me/qr-secret").status, 403)
}

func TestTwoGatesAtOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.open("EDM")
	gates := []*user{r.organiser("B23EE1001", false, true, false), r.organiser("B23EE1002", false, false, true)}
	for i := range 10 {
		p := r.login(outsider(fmt.Sprintf("p%d@example.com", i), "Imperial Gold", true))
		token := p.qr(r.s.now())
		id := p.id()
		var wg sync.WaitGroup
		results := make([]string, 6)
		for n := range results {
			wg.Go(func() {
				g := gates[n%2]
				if n == 5 { // someone also uses manual lookup
					results[n], _ = g.post("/scan/admit", obj{"person_id": id, "lane_id": "L-HELP", "scan_id": newScanID()}).body["result"].(string)
					return
				}
				results[n], _ = g.scan(token, "L-GOLD").body["result"].(string)
			})
		}
		wg.Wait()
		in := 0
		for _, x := range results {
			if x == "ADMITTED" {
				in++
			} else {
				want(t, "the others", x, "ALREADY_ADMITTED")
			}
		}
		want(t, "exactly one gate lets them in", in, 1)
	}
	want(t, "changes are numbered without gaps", r.count("SELECT count(*) = max(number) FROM entry_changes"), 1)
}

func TestLostReplyAndRights(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.open("EDM")
	gate := r.organiser("B23EE1002", false, true, false)
	p := r.login(outsider("a@example.com", "Imperial Gold", true))
	in := obj{"token": p.qr(r.s.now()), "lane_id": "L-GOLD", "scan_id": newScanID()}
	first := gate.post("/scan/validate", in)
	want(t, "admitted", first.body["result"], "ADMITTED")
	want(t, "same scan again gives the same answer", gate.post("/scan/validate", in).raw, first.raw)
	in["token"] = r.login(outsider("b@example.com", "Imperial Gold", true)).qr(r.s.now())
	want(t, "same scan id for someone else", gate.post("/scan/validate", in).status, 409)

	for _, path := range []string{"/scan/state", "/scan/lookup?q=abc", "/scan/history", "/scan/offline-list", "/scan/entries"} {
		want(t, "participant opens "+path, p.get(path).status, 403)
		want(t, "scanner opens "+path, gate.get(path).status, 200)
	}
	r.exec("UPDATE organisers SET can_scan = 0", nil)
	want(t, "removed scanner, next request", gate.get("/scan/state").status, 403)
	r.exec("UPDATE organisers SET can_scan = 1, active = 0", nil)
	want(t, "turned off, next request", gate.get("/scan/state").status, 403)
}

func TestLookup(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	gate := r.organiser("B23EE1002", false, true, false)
	asha := outsider("asha@example.com", "Imperial Gold", true)
	asha.FirstName, asha.LastName, asha.Phone, asha.IgnusID = "Asha", "100%_Real", "9876543210", "IG-ASH-3155"
	r.login(asha)
	for i := range 25 {
		r.login(outsider(fmt.Sprintf("many%02d@example.com", i), "", false))
	}
	find := func(q string) int { return len(gate.get("/scan/lookup?q=" + q).body["people"].([]any)) }
	for _, q := range []string{"asha", "ASHA", "IG-ASH-3155", "98765", "%2B91%2098765%2043210", "asha@example.com", "100%25_"} {
		want(t, "find by "+q, find(q), 1)
	}
	want(t, "at most 20", find("many"), 20)
	want(t, "% is not a wildcard", find("%25%25"), 0)
	want(t, "roll number", find("b23ee1002"), 1)
	want(t, "one letter is too little", find("a"), 0)
}

func (u *user) send(entries ...obj) []string {
	u.r.t.Helper()
	a := u.post("/scan/offline-entries", obj{"entries": entries})
	if a.status != 200 {
		u.r.t.Fatalf("offline-entries: %d %s", a.status, a.raw)
	}
	out := []string{}
	for i, x := range a.body["results"].([]any) {
		want(u.r.t, "answers in order", x.(map[string]any)["scan_id"], entries[i]["scan_id"])
		out = append(out, x.(map[string]any)["status"].(string))
	}
	return out
}

func (u *user) offlineScan(night, lane string, at time.Time) obj {
	return obj{"scan_id": newScanID(), "person_id": u.id(), "night_id": night, "lane_id": lane, "at": stamp(at), "via": "QR", "token": u.qr(at)}
}

func TestOfflineEntries(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.open("EDM")
	gate := r.organiser("B23EE1002", true, true, false)
	person := func(name string) *user { return r.login(outsider(name+"@example.com", "Imperial Gold", true)) }
	entries := func() int { return r.count("SELECT count(*) FROM admissions") }
	now := r.s.now()

	a := person("a").offlineScan("EDM", "L-GOLD", now.Add(-10*time.Minute))
	want(t, "valid", gate.send(a), []string{accepted})
	want(t, "sent twice", gate.send(a, a), []string{accepted, accepted})
	want(t, "one entry", entries(), 1)

	b := person("b")
	scan := newScanID()
	token := b.qr(now)
	want(t, "online first", gate.post("/scan/validate", obj{"token": token, "lane_id": "L-GOLD", "scan_id": scan}).body["result"], "ADMITTED")
	same := obj{"scan_id": scan, "person_id": b.id(), "night_id": "EDM", "lane_id": "L-GOLD", "at": stamp(now), "via": "QR", "token": token}
	want(t, "online reply was lost: not a double entry", gate.send(same), []string{accepted})
	other := b.offlineScan("EDM", "L-HELP", now)
	want(t, "real double entry", gate.send(other), []string{duplicate})
	want(t, "and again", gate.send(other), []string{duplicate})
	want(t, "still one entry each", entries(), 2)

	// Offline first, then the slow online request arrives.
	c := person("c").offlineScan("EDM", "L-GOLD", now)
	want(t, "offline first", gate.send(c), []string{accepted})
	want(t, "late online request changes nothing", gate.post("/scan/validate", obj{"token": c["token"], "lane_id": "L-GOLD", "scan_id": c["scan_id"]}).body["result"], "ADMITTED")
	want(t, "entries", entries(), 3)

	// Online said "already entered", the reply got lost, and the offline phone let them in.
	scan = newScanID()
	late := b.offlineScan("EDM", "L-GOLD", now)
	late["scan_id"] = scan
	want(t, "online refusal", gate.post("/scan/validate", obj{"token": late["token"], "lane_id": "L-GOLD", "scan_id": scan}).body["result"], "ALREADY_ADMITTED")
	want(t, "is still reported", gate.send(late), []string{duplicate})

	d := person("d").offlineScan("EDM", "L-GOLD", now)
	r.exec("UPDATE people SET blocked = 1 WHERE email = 'd@example.com'", nil)
	want(t, "blocked meanwhile", gate.send(d), []string{rejected})
	want(t, "but they are inside", entries(), 4)

	vip := gate.offlineScan("EDM", "L-VIP", now)
	back := gate.offlineScan("EDM", "L-VIP", now)
	want(t, "VIP twice", gate.send(vip, back), []string{accepted, accepted})
	want(t, "entries with VIP", entries(), 5)

	e := person("e")
	forged := e.offlineScan("EDM", "L-GOLD", now)
	forged["token"] = b.qr(now)
	oldCode := e.offlineScan("EDM", "L-GOLD", now)
	oldCode["at"] = stamp(now.Add(-5 * time.Minute))
	future := e.offlineScan("EDM", "L-GOLD", now.Add(time.Hour))
	unknown := e.offlineScan("EDM", "L-GOLD", now)
	unknown["person_id"], unknown["token"] = "NOBODY", nil
	noNight := e.offlineScan("NOPE", "L-GOLD", now)
	noTime := e.offlineScan("EDM", "L-GOLD", now)
	noTime["at"] = "yesterday"
	want(t, "not real", gate.send(forged, oldCode, future, unknown, noNight, noTime), []string{rejected, rejected, rejected, rejected, rejected, rejected})
	want(t, "saves no entry", entries(), 5)

	r.exec("UPDATE nights SET is_open = 0", nil)
	r.setClock("2027-02-05 12:00")
	gate = r.login(outsider("b23ee1002@iitj.ac.in", "", false))
	manual := obj{"scan_id": newScanID(), "person_id": e.r.login(outsider("e@example.com", "Imperial Gold", true)).id(), "night_id": "EDM", "lane_id": "L-HELP", "at": stamp(now), "via": "LOOKUP", "token": nil}
	want(t, "days later, manual", gate.send(manual), []string{accepted})
	want(t, "too many", gate.post("/scan/offline-entries", obj{"entries": make([]obj, 101)}).status, 400)
}

func TestOfflineListAndChanges(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.open("EDM")
	gate := r.organiser("B23EE1002", true, true, false)
	a := r.login(outsider("a@example.com", "Royal Silver", false))
	r.login(outsider("nopass@example.com", "", false))
	noName := outsider("noname@example.com", "Royal Gold", true)
	noName.FirstName, noName.LastName = "", ""
	r.login(noName)

	l := gate.get("/scan/offline-list")
	want(t, "only people with a lane", len(l.body["people"].([]any)), 3)
	for _, secret := range []string{"@", "9000000001", "secret"} {
		if strings.Contains(l.raw, secret) {
			t.Errorf("the offline list contains %q", secret)
		}
	}
	want(t, "unchanged", gate.get("/scan/offline-list?since=" + l.body["version"].(string)).body["unchanged"], true)
	for _, x := range l.body["people"].([]any) {
		p := x.(map[string]any)
		if p["id"] == a.id() {
			key, _ := base64.StdEncoding.DecodeString(p["key"].(string))
			q := parseQR(a.qr(r.s.now()))
			want(t, "public key checks their QR", q.signedBy(key), true)
			want(t, "nights", p["nights"], []string{"EDM", "PRONITE"})
		}
	}
	r.exec("UPDATE people SET blocked = 1 WHERE email = 'a@example.com'", nil)
	r.wait(listEvery)
	want(t, "blocked people leave the list", len(gate.get("/scan/offline-list?since=" + l.body["version"].(string)).body["people"].([]any)), 2)
	r.exec("UPDATE people SET blocked = 0", nil)

	first := gate.get("/scan/entries").body
	want(t, "first time", []any{first["reset"], len(first["changes"].([]any))}, []any{true, 0})
	gate.scan(a.qr(r.s.now()), "L-SILVER")
	next := gate.get("/scan/entries?since=" + first["cursor"].(string)).body
	want(t, "one new change", []any{next["reset"], len(next["changes"].([]any))}, []any{false, 1})
	want(t, "who", next["changes"].([]any)[0].(map[string]any)["person_id"], a.id())
	none := gate.get("/scan/entries?since=" + next["cursor"].(string)).body
	want(t, "nothing new", []any{none["reset"], len(none["changes"].([]any)), none["cursor"]}, []any{false, 0, next["cursor"]})
	for _, c := range []string{"other:1", "x", strings.Split(next["cursor"].(string), ":")[0] + ":99", strings.Split(next["cursor"].(string), ":")[0] + ":-1"} {
		x := gate.get("/scan/entries?since=" + c).body
		want(t, "unknown cursor "+c, []any{x["reset"], len(x["changes"].([]any))}, []any{true, 1})
	}
	r.setClock("2027-02-02 00:01")
	gate = r.login(outsider("b23ee1002@iitj.ac.in", "", false))
	want(t, "no list after the fest", gate.get("/scan/offline-list").status, 403)
}

// The app's own code (frontend/src/lib/qr.js) and this server must agree on every QR.
func TestAppQRCode(t *testing.T) {
	t.Parallel()
	const file = "../frontend/src/lib/qr.js"
	if _, err := os.Stat(file); err != nil {
		t.Skip("the app's code isn't next to this folder")
	}
	r := newRig(t)
	r.open("EDM")
	gate := r.organiser("B23EE1002", false, true, false)
	p := r.login(outsider("a@example.com", "Imperial Gold", true))
	secret := p.get("/me/qr-secret").body
	in, _ := json.Marshal(obj{"id": secret["id"], "secret": secret["secret"], "window": r.s.now().Unix() / 15, "go": p.qr(r.s.now())})
	cmd := exec.Command("node", "--input-type=module", "-e", `
		import { passToken, parsePassToken, verifyToken, fromBase64, publicKeyOf } from '`+file+`';
		const x = JSON.parse(process.argv[1]), secret = fromBase64(x.secret);
		console.log(JSON.stringify({ token: passToken({ id: x.id, secret }, x.window), ok: verifyToken(parsePassToken(x.go), publicKeyOf(secret)) }));`, string(in))
	out, err := cmd.Output()
	if err != nil {
		t.Skip("node could not run the app's code: ", err)
	}
	var js struct {
		Token string
		OK    bool
	}
	if err := json.Unmarshal(out, &js); err != nil {
		t.Fatal(err)
	}
	want(t, "the app accepts our QR", js.OK, true)
	want(t, "we accept the app's QR", gate.scan(js.Token, "L-GOLD").body["result"], "ADMITTED")
}
