package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/logger"
)

// Nothing secret may reach the logs, not even when requests fail.
func TestNoSecretsInLogs(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.s.app.Settings().Logs.MaxDays = 5 // as on the real server; the test setup turns logs off
	r.open("EDM")
	admin := r.organiser("B22AD0001", false, true, true)
	p := r.login(outsider("a@example.com", "Imperial Gold", true))
	r.exec("INSERT INTO wifi_logins (id, ssid, username, password, position, person, assigned_at, faulty) VALUES ('w1', 'S', 'wifi-user', 'wifi-secret', 1, '', '', 0)", nil)
	want(t, "Wi-Fi", p.get("/me/wifi").body["status"], "ASSIGNED")
	key := p.get("/me/qr-secret").body["secret"].(string)
	token := p.qr(r.s.now())
	p.get("/admin/dashboard")
	r.call("POST", "/session/refresh", "bad-token-value", obj{"refresh_token": p.refresh + "x"})
	r.call("POST", "/session", "", obj{"website_access_token": "website-token-value"})
	admin.post("/scan/validate", obj{"token": token, "lane_id": "BAD", "scan_id": newScanID()})
	admin.post("/admin/audit/export", obj{"password": "typed-password"})
	r.edit(func() { r.down = true })
	r.call("POST", "/session", "", obj{"website_access_token": "website-token-value"})
	r.exec("DROP TABLE wifi_logins", nil)
	want(t, "a real server error", p.get("/me/wifi").body, obj{"code": "INTERNAL", "error": "Something went wrong on the server. Try again."})

	// Log lines are handed over in the background, and PocketBase also writes them on its own timer.
	var logs []string
	for wait := time.Now().Add(20 * time.Second); len(logs) < 7 && time.Now().Before(wait); time.Sleep(200 * time.Millisecond) {
		if err := r.s.app.Logger().Handler().(*logger.BatchHandler).WriteAll(context.WithValue(context.Background(), logger.BlockKey, true)); err != nil {
			t.Fatal(err)
		}
		if err := r.s.app.AuxDB().NewQuery("SELECT message || ' ' || data FROM _logs").Column(&logs); err != nil {
			t.Fatal(err)
		}
	}
	r.s.app.Settings().Logs.MaxDays = 0
	all := strings.Join(logs, "\n")
	if len(logs) < 7 || !strings.Contains(all, "/me/wifi") {
		t.Fatalf("expected failed requests in the log, got %d lines", len(logs))
	}
	for _, secret := range []string{"wifi-secret", "wifi-user", key, token, p.access, p.refresh, "website-token-value", "typed-password", "bad-token-value", string(r.s.cfg.ServerKey), "export-password"} {
		if strings.Contains(all, secret) {
			t.Errorf("the log contains a secret (%.6s…)", secret)
		}
	}
}

// A concert night: 5,000 people, 30 scanner phones, 50 scans and 50 participant refreshes a second.
// Run it with LOAD_SECONDS=40. See how_to_run_on_vm.md for running it on the VM.
func TestLoad(t *testing.T) {
	seconds, _ := strconv.Atoi(os.Getenv("LOAD_SECONDS"))
	if seconds == 0 {
		t.Skip("set LOAD_SECONDS to run it")
	}
	const people, scanners, perSecond = 5000, 30, 50
	r := newRig(t)
	r.open("EDM")
	list := make([]websitePerson, people)
	for i := range list {
		list[i] = outsider(fmt.Sprintf("p%04d@example.com", i), "Imperial Gold", true)
	}
	if err := r.s.savePeople(list); err != nil {
		t.Fatal(err)
	}
	r.exec("INSERT INTO wifi_logins (id, ssid, username, password, position, person, assigned_at, faulty) SELECT 'w' || rowid, 'S', 'u' || rowid, 'p' || rowid, rowid, '', '', 0 FROM people", nil)
	r.exec("INSERT INTO mess_codes (id, meal, code, position, person, assigned_at, faulty) SELECT m.key || p.rowid, m.key, 'c' || p.rowid, p.rowid, '', '', 0 FROM people p, meals m", nil)
	started, base := time.Now(), r.s.now()
	r.s.now = func() time.Time { return base.Add(time.Since(started)) }

	var all []*Person
	if err := r.s.app.DB().Select("*").From("people").All(&all); err != nil {
		t.Fatal(err)
	}
	phones := make([]*user, 300)
	for i := range phones {
		phones[i] = r.login(list[i])
	}
	gates := make([]*user, scanners)
	for i := range gates {
		gates[i] = r.organiser(fmt.Sprintf("B23SC%04d", i), false, true, false)
	}
	web := httptest.NewServer(r.http)
	defer web.Close()
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 200}, Timeout: 20 * time.Second}

	var lock sync.Mutex
	took, failed := map[string][]time.Duration{}, map[string]int{}
	call := func(kind, method, path, token string, in any) map[string]any {
		data, _ := json.Marshal(in)
		q, _ := http.NewRequest(method, web.URL+"/api/v1"+path, bytes.NewReader(data))
		q.Header.Set("Authorization", "Bearer "+token)
		q.Header.Set("Content-Type", "application/json")
		start := time.Now()
		res, err := client.Do(q)
		var out map[string]any
		if err == nil {
			raw, _ := io.ReadAll(res.Body)
			res.Body.Close()
			json.Unmarshal(raw, &out)
		}
		lock.Lock()
		defer lock.Unlock()
		took[kind] = append(took[kind], time.Since(start))
		if err != nil || res.StatusCode != 200 {
			if failed[kind] == 0 {
				t.Logf("first failure of %s after %v: %v %v", kind, time.Since(start), err, out)
			}
			failed[kind]++
		}
		return out
	}

	var wg sync.WaitGroup
	end := time.Now().Add(time.Duration(seconds) * time.Second)
	for i, g := range gates { // each scanner phone keeps its offline copy up to date
		wg.Go(func() {
			cursor, version := "", ""
			time.Sleep(time.Duration(i) * 300 * time.Millisecond)
			for time.Now().Before(end) {
				call("scanner update", "GET", "/scan/state", g.access, nil)
				if x := call("scanner update", "GET", "/scan/entries?since="+cursor, g.access, nil); x != nil {
					cursor, _ = x["cursor"].(string)
				}
				if x := call("offline list", "GET", "/scan/offline-list?since="+version, g.access, nil); x != nil {
					version, _ = x["version"].(string)
				}
				time.Sleep(10 * time.Second)
			}
		})
	}
	admitted := map[string]int{}
	tick := time.NewTicker(time.Second / perSecond)
	defer tick.Stop()
	for n := 0; time.Now().Before(end); n++ {
		<-tick.C
		p, g := all[rand.IntN(len(all))], gates[n%scanners]
		wg.Go(func() {
			token := makeQR(publicID(p.ID), r.s.now().Unix()/15, r.s.privateKey(p))
			x := call("scan", "POST", "/scan/validate", g.access, obj{"token": token, "lane_id": "L-GOLD", "scan_id": fmt.Sprintf("LOAD-%08d", n)})
			lock.Lock()
			defer lock.Unlock()
			if x["result"] == "ADMITTED" {
				admitted[p.ID]++
			}
		})
		u, path := phones[n%len(phones)], []string{"/me", "/content", "/me/wifi", "/me/meals", "/me/qr-secret"}[n%5]
		wg.Go(func() { call("participant", "GET", path, u.access, nil) })
	}
	wg.Wait()

	for _, kind := range []string{"scan", "participant", "scanner update", "offline list"} {
		d := took[kind]
		slices.Sort(d)
		at := func(share float64) time.Duration { return d[int(float64(len(d)-1)*share)].Round(time.Millisecond) }
		fmt.Printf("%-15s %6d calls, %d failed   half under %v, 95%% under %v, 99%% under %v, slowest %v\n", kind, len(d), failed[kind], at(.5), at(.95), at(.99), at(1))
		if failed[kind] > 0 {
			t.Errorf("%s: %d failed", kind, failed[kind])
		}
		if kind == "scan" && at(.95) > 500*time.Millisecond {
			t.Error("scans are too slow: 95% must be under 500ms")
		}
	}
	for _, n := range admitted {
		if n > 1 {
			t.Error("someone was admitted twice")
		}
	}
	want(t, "every admission is saved", r.count("SELECT count(*) FROM admissions"), len(admitted))
}
