package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncContent(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("content")); err != nil {
		t.Fatal(err)
	}
	sync := func(dry bool) (string, error) {
		var out bytes.Buffer
		err := syncContent(r.s.app, dir, dry, r.s.now(), &out)
		return out.String(), err
	}
	replace := func(file, old, new string) {
		t.Helper()
		p := filepath.Join(dir, file)
		data, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(data), old) {
			t.Fatalf("%s doesn't contain %q (%v)", file, old, err)
		}
		if err := os.WriteFile(p, []byte(strings.Replace(string(data), old, new, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	version := func() any {
		c, err := buildContent(r.s.app)
		if err != nil {
			t.Fatal(err)
		}
		return c["version"]
	}

	start := version()
	if _, err := sync(true); err != nil {
		t.Fatal(err)
	}
	want(t, "a dry run changes nothing", version(), start)

	if _, err := sync(false); err != nil {
		t.Fatal(err)
	}
	first := version()
	audits := r.count("SELECT count(*) FROM audit WHERE action = 'Synced content'")
	want(t, "written to the audit log", audits, 1)
	if out, err := sync(false); err != nil || strings.Contains(out, "->") || strings.Contains(out, ": new") {
		t.Errorf("the second sync must find nothing to do: %v\n%s", err, out)
	}
	want(t, "same content", version(), first)
	want(t, "no second audit line", r.count("SELECT count(*) FROM audit WHERE action = 'Synced content'"), audits)

	// Change, add, remove and reorder. An open night stays open and ids stay the same.
	r.open("EDM")
	r.exec("UPDATE nights SET vip_single_entry = 1 WHERE key = 'EDM'", nil)
	event, err := r.s.app.FindFirstRecordByData("extra_events", "title", "Opening Ceremony")
	if err != nil {
		t.Fatal(err)
	}
	replace("nights.json", "Artist TBA", "DJ Test")
	replace("extra_events.json", "Venue TBA", "Main Stage")
	replace("settings.json", `"rulebook_url": "`, `"rulebook_url": "https://example.com/rules.pdf?`)
	if err := os.WriteFile(filepath.Join(dir, "rules.json"), []byte("\ufeff[\"Second\", \"First\"]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sync(false); err != nil {
		t.Fatal(err)
	}
	c, err := buildContent(r.s.app)
	if err != nil {
		t.Fatal(err)
	}
	want(t, "events from the file", len(c["events"].([]any)) > 0, true)
	quiz := func() obj {
		for _, x := range c["events"].([]any) {
			if e := x.(obj); e["id"] == "general-quiz" {
				return e
			}
		}
		return obj{}
	}()
	want(t, "no rulebook per event", quiz["rulebook_url"], nil)
	want(t, "one rulebook link", strings.HasPrefix(c["links"].(obj)["rulebook"].(string), "https://example.com/rules.pdf?"), true)
	want(t, "event time", quiz["starts_at"], "2027-01-29T17:30:00+05:30")
	for _, x := range c["extra_events"].([]any) {
		want(t, "extra events stay separate", r.count("SELECT count(*) FROM events WHERE title = '"+x.(obj)["title"].(string)+"'"), 0)
	}
	want(t, "rules in file order", c["rules"], []string{"Second", "First"})
	want(t, "the night", r.count("SELECT count(*) FROM nights WHERE key = 'EDM' AND subtitle = 'DJ Test' AND is_open = 1 AND vip_single_entry = 1"), 1)
	want(t, "the event keeps its id", r.count("SELECT count(*) FROM extra_events WHERE venue = 'Main Stage' AND id = '"+event.Id+"'"), 1)

	// One mistake anywhere: nothing is changed at all.
	good := version()
	for _, x := range []struct{ file, old, new, message string }{
		{"events.json", "2027-01-29 17:30", "2027-01-29 23:30", "ends_at must be after starts_at"},
		{"meals.json", "day1-lunch", "day9-lunch", `"day9-lunch" is not one of the existing keys`},
		{"meals.json", "2027-01-29 12:30", "2027-01-29 16:30", "ends_at must be after starts_at"},
		{"meals.json", "2027-01-29 12:30", "12:30", "starts_at"},
		{"nights.json", "IMPERIAL", "IMPERIEL", `no pass tier "IMPERIEL"`},
		{"contacts.json", `"0000000001"`, `1`, "phone must be text in quotes"},
		{"contacts.json", `"role"`, `"job"`, `no field "job"`},
		{"contacts.json", "Dummy Name 2", "Dummy Name 1", "in the file twice"},
		{"settings.json", `"",`, `""`, "near line 5"},
		{"settings.json", "{", "[{", "settings.json"},
	} {
		saved, _ := os.ReadFile(filepath.Join(dir, x.file))
		replace("rules.json", "Second", "Changed")
		replace(x.file, x.old, x.new)
		if _, err := sync(false); err == nil || !strings.Contains(err.Error(), x.message) || !strings.Contains(err.Error(), "nothing was changed") {
			t.Errorf("%s with %q: got %v", x.file, x.new, err)
		}
		want(t, "content after "+x.new, version(), good)
		os.WriteFile(filepath.Join(dir, x.file), saved, 0o600)
		replace("rules.json", "Changed", "Second")
	}
}
