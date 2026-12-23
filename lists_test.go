package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/xuri/excelize/v2"
)

func testSettings(t *testing.T) *importSettings {
	set, err := readImportSettings("import.json")
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func write(t *testing.T, name, text string) string {
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// messFile makes an 8-tab sheet with n codes per tab. change may damage it.
func messFile(t *testing.T, set *importSettings, n int, change func(f *excelize.File)) string {
	f := excelize.NewFile()
	defer f.Close()
	for key, tab := range set.Mess.Tabs {
		f.NewSheet(tab)
		f.SetCellStr(tab, "A1", "S.No")
		f.SetCellStr(tab, "B1", " CODE ")
		for i := range n {
			f.SetCellInt(tab, fmt.Sprintf("A%d", i+2), int64(i+1))
			f.SetCellStr(tab, fmt.Sprintf("B%d", i+2), fmt.Sprintf("secret-%s-%03d", key, i+1))
		}
	}
	f.DeleteSheet("Sheet1")
	if change != nil {
		change(f)
	}
	p := filepath.Join(t.TempDir(), "mess.xlsx")
	if err := f.SaveAs(p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWifiImport(t *testing.T) {
	t.Parallel()
	r, set := newRig(t), testSettings(t)
	run := func(text string, dry bool) (string, error) {
		var say bytes.Buffer
		err := importWifi(r.s.app, set, write(t, "wifi.csv", text), dry, &say)
		return say.String(), err
	}
	total := func() int { return r.count("SELECT count(*) FROM wifi_logins") }
	const head = "\ufeffssid , USERNAME,Password\n"

	if _, err := run(head+"IGNUS,u1,secret-1\nIGNUS,u2,secret-2\n", true); err != nil {
		t.Fatal(err)
	}
	want(t, "dry run saves nothing", total(), 0)
	for name, bad := range map[string]string{
		"repeated login":  head + "IGNUS,u1,secret-1\nIGNUS,u1,secret-9\n",
		"empty password":  head + "IGNUS,u1,secret-1\nIGNUS,u2,\n",
		"damaged number":  head + "IGNUS,u1,1.23457E+17\n",
		"missing column":  "ssid,user,password\nIGNUS,u1,secret-1\n",
		"no heading row":  "IGNUS,u1,secret-1\nIGNUS,u2,secret-2\n",
		"no rows":         head,
		"broken CSV text": head + "IGNUS,u1,\"secret-1\n",
	} {
		_, err := run(bad, false)
		if err == nil {
			t.Errorf("%s must be refused", name)
		} else if strings.Contains(err.Error(), "secret-") || strings.Contains(err.Error(), "1.23457") {
			t.Errorf("%s: the message shows a password: %v", name, err)
		}
		want(t, name+" saves nothing", total(), 0)
	}

	if _, err := run(head+"IGNUS,u1,secret-1\n\nIGNUS,u2,secret-2\n", false); err != nil {
		t.Fatal(err)
	}
	out, err := run(head+"IGNUS,u1,secret-1\nIGNUS,u2,secret-2\nIGNUS,u3,secret-3\n", false)
	if err != nil || !strings.Contains(out, "1 new, 2 already there") {
		t.Errorf("a longer file adds only the new row: %v %s", err, out)
	}
	if _, err := run(head+"IGNUS,u4,secret-4\nIGNUS,u1,secret-changed\n", false); err == nil || !strings.Contains(err.Error(), "row 3") {
		t.Errorf("changed password must be refused with its row: %v", err)
	}
	want(t, "total", total(), 3)

	set.Wifi.SameSSID, set.Wifi.Username = "ONE-NETWORK", ""
	if _, err := run("Password\nsecret-a\nsecret-b\n", false); err != nil {
		t.Errorf("only passwords: %v", err)
	}
}

func TestMessImport(t *testing.T) {
	t.Parallel()
	r, set := newRig(t), testSettings(t)
	lunch := set.Mess.Tabs["day1-lunch"]
	run := func(p string) (string, error) {
		var say bytes.Buffer
		err := importMess(r.s.app, set, p, false, &say)
		return say.String(), err
	}
	total := func() int { return r.count("SELECT count(*) FROM mess_codes") }

	for name, change := range map[string]func(f *excelize.File){
		"missing tab":   func(f *excelize.File) { f.DeleteSheet(lunch) },
		"repeated code": func(f *excelize.File) { f.SetCellStr(lunch, "B4", "secret-day1-lunch-001") },
		"empty tab": func(f *excelize.File) {
			for i := 2; i < 7; i++ {
				f.SetCellStr(lunch, fmt.Sprintf("B%d", i), "")
			}
		},
		"damaged number":   func(f *excelize.File) { f.SetCellValue(lunch, "B3", 123456789012345678) },
		"turned into date": func(f *excelize.File) { f.SetCellValue(lunch, "B3", time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)) },
	} {
		_, err := run(messFile(t, set, 5, change))
		if err == nil {
			t.Errorf("%s must be refused", name)
		} else if strings.Contains(err.Error(), "secret-") || strings.Contains(err.Error(), "12345") {
			t.Errorf("%s: the message shows a code: %v", name, err)
		}
		want(t, name+" saves nothing", total(), 0)
	}

	if out, err := run(messFile(t, set, 3, nil)); err != nil || !strings.Contains(out, "3 new, 0 already there") {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := run(messFile(t, set, 5, nil)); err != nil || !strings.Contains(out, "2 new, 3 already there") {
		t.Fatalf("%v %s", err, out)
	}
	want(t, "8 tabs with 5 codes", total(), 40)

	// Codes stored as numbers, and numbers shown with zeros in front.
	out, err := run(messFile(t, set, 5, func(f *excelize.File) {
		zeros, _ := f.NewStyle(&excelize.Style{CustomNumFmt: func() *string { s := "000000"; return &s }()})
		f.SetCellValue(lunch, "B7", 4210)
		f.SetCellStyle(lunch, "B7", "B7", zeros)
		f.SetCellValue(lunch, "B8", 123456789012)
	}))
	if err != nil {
		t.Fatal(err)
	}
	want(t, "number codes", r.count("SELECT count(*) FROM mess_codes WHERE code IN ('004210', '123456789012')"), 2)
	if !strings.Contains(out, "different lengths") {
		t.Error("a warning about lost zeros is expected")
	}
}

func TestAssignment(t *testing.T) {
	t.Parallel()
	r, set := newRig(t), testSettings(t)
	wifi := "SSID,Username,Password\n"
	for i := range 50 {
		wifi += fmt.Sprintf("IGNUS,u%03d,secret-%03d\n", i, i)
	}
	if err := importWifi(r.s.app, set, write(t, "w.csv", wifi), false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if err := importMess(r.s.app, set, messFile(t, set, 50, nil), false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	users := make([]*user, 100)
	for i := range users {
		users[i] = r.login(outsider(fmt.Sprintf("p%03d@example.com", i), "Imperial Gold", true))
	}
	// 100 people, each on two phones at once, want the last 50 logins and codes.
	var wg sync.WaitGroup
	got := make([]string, len(users)*2)
	meals := make([]string, len(users)*2)
	for i := range got {
		wg.Go(func() {
			got[i] = users[i/2].get("/me/wifi").raw
			meals[i] = users[i/2].get("/me/meals").raw
		})
	}
	wg.Wait()
	logins, codes, none := map[string]bool{}, map[string]bool{}, 0
	for i := 0; i < len(got); i += 2 {
		if got[i] != got[i+1] || meals[i] != meals[i+1] {
			t.Errorf("two phones of one person differ: %s / %s", got[i], got[i+1])
		}
		if strings.Contains(got[i], "NONE_LEFT") {
			none++
		} else {
			logins[got[i]] = true
		}
		if n := strings.Count(meals[i], "secret-"); n == 8 {
			codes[meals[i]] = true
		} else if n != 0 {
			t.Errorf("someone got %d codes", n)
		}
	}
	want(t, "different logins given", len(logins), 50)
	want(t, "told that none are left", none, 50)
	want(t, "different code sets given", len(codes), 50)

	// More rows arrive: the rest is served without changing anyone's.
	if err := importWifi(r.s.app, set, write(t, "w.csv", wifi+"IGNUS,late,secret-late\nIGNUS,late2,secret-late2\n"), false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	extra := r.login(outsider("late@example.com", "Royal Silver", false))
	first := extra.get("/me/wifi")
	want(t, "after a new import", first.body["status"], "ASSIGNED")
	want(t, "Royal has no meals", extra.get("/me/meals").body["meals"], []any{})
	want(t, "from another phone", r.login(outsider("late@example.com", "Royal Silver", false)).get("/me/wifi").raw, first.raw)

	// Faulty login.
	if err := replaceCommand(r.s.app, "wifi_logins", "late@example.com", ""); err != nil {
		t.Fatal(err)
	}
	second := extra.get("/me/wifi")
	if second.raw == first.raw || second.body["status"] != "ASSIGNED" {
		t.Errorf("replacement: %s", second.raw)
	}
	if err := replaceCommand(r.s.app, "wifi_logins", "late@example.com", ""); err == nil {
		t.Error("replacing with an empty list must fail")
	}
	want(t, "and then they keep what they have", extra.get("/me/wifi").raw, second.raw)

	// Who may not have one.
	noIDs := outsider("noid@example.com", "Imperial Gold", true)
	noIDs.HasGovtID = false
	u := r.login(noIDs)
	want(t, "no IDs", u.get("/me/wifi").body, obj{"status": "DOCS_REQUIRED", "wifi": nil})
	want(t, "no IDs, meals", u.get("/me/meals").body["meals"], []any{})
	want(t, "IITJ", r.login(outsider("b1@iitj.ac.in", "", false)).get("/me/wifi").body["status"], "NOT_ELIGIBLE")
	r.exec("UPDATE people SET blocked = 1 WHERE email = {:e}", dbx.Params{"e": "late@example.com"})
	want(t, "blocked people no longer see it", extra.get("/me/wifi").body, obj{"status": "NO_PASS", "wifi": nil})
	want(t, "but it stays reserved", r.count("SELECT count(*) FROM wifi_logins w JOIN people p ON p.id = w.person WHERE p.email = 'late@example.com' AND w.faulty = 0"), 1)
	var stock bytes.Buffer
	if err := printStock(r.s.app, &stock); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stock.String(), "Wi-Fi                  0      51       1") {
		t.Errorf("stock:\n%s", stock.String())
	}
}

func TestContent(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	u := r.login(outsider("a@example.com", "", false))
	c := u.get("/content").body
	want(t, "content needs no login", r.call("GET", "/content", "", nil).body, c)
	want(t, "an old login doesn't matter", r.call("GET", "/content", "expired", nil).status, 200)
	for _, path := range []string{"/me", "/me/wifi", "/me/meals", "/me/qr-secret", "/scan/state", "/scan/offline-list", "/admin/people"} {
		want(t, path+" needs a login", r.call("GET", path, "", nil).status, 401)
	}
	meals := c["meals"].([]any)
	want(t, "8 meals", len(meals), 8)
	want(t, "first meal", meals[0], obj{"id": "day0-dinner", "label": "Dinner", "starts_at": "2027-01-28T19:30:00+05:30", "ends_at": "2027-01-28T22:00:00+05:30", "venue": "Central Mess"})
	want(t, "last meal", meals[7].(map[string]any)["id"], "day4-breakfast")
	want(t, "unchanged", u.get("/content?since=" + c["version"].(string)).body["unchanged"], true)

	app := r.s.app
	lunch, err := app.FindFirstRecordByData("meals", "key", "day1-lunch")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][2]string{{"2027-01-29 15:00", "2027-01-29 12:30"}, {"2027-02-30 12:00", "2027-02-30 13:00"}, {"12:30", "15:00"}, {"2027-01-29 25:00", "2027-01-29 26:00"}} {
		lunch.Set("starts_at", bad[0])
		lunch.Set("ends_at", bad[1])
		if app.Save(lunch) == nil {
			t.Errorf("times %v must be refused", bad)
		}
	}
	lunch.Set("starts_at", "2027-01-29 13:00")
	lunch.Set("ends_at", "2027-01-29 15:30")
	if err := app.Save(lunch); err != nil {
		t.Fatal(err)
	}
	after := u.get("/content?since=" + c["version"].(string)).body
	want(t, "new time reaches the app", after["meals"].([]any)[2].(map[string]any)["starts_at"], "2027-01-29T13:00:00+05:30")
}
