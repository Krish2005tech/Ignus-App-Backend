package main

import (
	"fmt"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
)

// Tables and starting rows. This runs once, on the first start.
// To change tables later, add another m.Register with a later name. Never edit this one after
// real data exists.
func init() {
	m.Register(createTables, nil, "1766400000_create_tables.go")
	m.Register(createEvents, nil, "1766500000_create_events.go")
	m.Register(oneRulebook, nil, "1766600000_one_rulebook.go")
}

func text(names ...string) (out []core.Field) {
	for _, n := range names {
		out = append(out, &core.TextField{Name: n, Max: 5000})
	}
	return
}
func required(names ...string) (out []core.Field) {
	for _, n := range names {
		out = append(out, &core.TextField{Name: n, Max: 5000, Required: true, Presentable: true})
	}
	return
}
func flags(names ...string) (out []core.Field) {
	for _, n := range names {
		out = append(out, &core.BoolField{Name: n})
	}
	return
}
func numbers(names ...string) (out []core.Field) {
	for _, n := range names {
		out = append(out, &core.NumberField{Name: n, OnlyInt: true})
	}
	return
}

// Times an admin types by hand, in India time.
func typed(isRequired bool, names ...string) (out []core.Field) {
	for _, n := range names {
		out = append(out, &core.TextField{Name: n, Required: isRequired, Pattern: `^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$`, Help: "India time, like 2027-01-29 08:00"})
	}
	return
}

func createTables(app core.App) error {
	// PocketBase makes a "users" table that anyone may sign up to. We don't use it.
	if users, err := app.FindCollectionByNameOrId("users"); err == nil {
		if err := app.Delete(users); err != nil {
			return err
		}
	}

	// No access rules are set, so every table is closed to PocketBase's own API.
	type index struct {
		unique        bool
		columns, when string
	}
	save := func(name string, indexes []index, groups ...[]core.Field) error {
		c := core.NewBaseCollection(name)
		for _, g := range groups {
			c.Fields.Add(g...)
		}
		for i, x := range indexes {
			c.AddIndex(fmt.Sprintf("idx_%s_%d", name, i+1), x.unique, x.columns, x.when)
		}
		if err := app.Save(c); err != nil {
			return fmt.Errorf("table %s: %w", name, err)
		}
		return nil
	}
	uniq := func(columns string, when ...string) index { return index{true, columns, strings.Join(when, "")} }
	plain := func(columns string) index { return index{false, columns, ""} }

	steps := []error{
		// --- people and access
		save("people", []index{uniq("email", "email != ''"), plain("ignus_id"), plain("phone")},
			text("email", "name", "ignus_id", "phone", "college", "pass_name"), flags("pass_paid", "pass_gold", "has_govt_id", "has_college_id"),
			flags("id_checked", "blocked"), text("blocked_reason"), numbers("qr_version"), flags("in_website"), numbers("missed_lists"), text("synced_at")),
		save("sessions", []index{plain("person")}, required("person"), numbers("number", "rotated_at", "expires_at")),
		save("organisers", []index{uniq("roll_no"), uniq("email")},
			required("name", "roll_no", "email"), text("phone", "team"), flags("vip_lane", "can_scan", "is_admin", "active"), text("source", "added_at")),
		save("guest_passes", []index{uniq("person"), uniq("request_id")}, required("person", "request_id", "lane", "nights", "reason"), text("given_by", "given_at")),

		// --- Wi-Fi and meals
		save("wifi_logins", []index{uniq("ssid, username, password"), uniq("person", "person != '' AND faulty = 0"), plain("person, position")},
			text("ssid", "username"), required("password"), numbers("position"), text("person", "assigned_at"), flags("faulty")),
		save("meals", []index{uniq("key")}, required("key", "label"), typed(true, "starts_at", "ends_at"), text("venue"), numbers("position")),
		save("mess_codes", []index{uniq("meal, code"), uniq("person, meal", "person != '' AND faulty = 0"), plain("person, meal, position")},
			required("meal", "code"), numbers("position"), text("person", "assigned_at"), flags("faulty")),

		// --- nights and scanning
		save("nights", []index{uniq("key")}, required("key", "name"), text("subtitle"), typed(true, "starts_at", "ends_at"),
			[]core.Field{&core.TextField{Name: "tiers", Required: true, Help: "Passes that include this night, separated by commas: IMPERIAL,EXECUTIVE,ROYAL,PRONITE,INSTITUTE"}},
			flags("vip_single_entry", "is_open"), numbers("position")),
		save("admissions", []index{uniq("person, night"), plain("night, at")}, required("person", "night"), text("lane", "lane_id", "at", "scan_id")),
		save("entry_changes", []index{uniq("number")}, numbers("number"), required("type", "person", "night"), text("lane_id", "at")),
		save("scans", []index{uniq("scan_id"), plain("scanned_by, at"), plain("night, result"), plain("sync_status"), plain("at")},
			required("scan_id"), text("person", "night", "lane", "lane_id", "result", "message", "via", "scanned_by", "scanned_by_name", "at", "first_at", "first_lane_id"),
			flags("offline"), text("sync_status", "input", "details")),
		save("readmits", []index{plain("person, night")}, required("person", "night", "reason"), text("by", "at")),

		// --- content, edited in the dashboard
		save("contacts", nil, required("name", "role", "phone"), numbers("position")),
		save("faqs", nil, text("category"), required("question", "answer"), numbers("position")),
		save("rules", nil, required("rule"), numbers("position")),
		save("gate_timings", nil, required("gate", "timing"), numbers("position")),
		save("extra_events", nil, required("title"), text("category"), typed(true, "starts_at", "ends_at"), text("venue", "description"), numbers("position")),
		save("event_notices", []index{uniq("event_id")}, required("event_id"),
			[]core.Field{&core.SelectField{Name: "status", Required: true, MaxSelect: 1, Values: []string{"ON_TIME", "MOVED", "CANCELLED"}}},
			text("note", "venue"), typed(false, "starts_at", "ends_at")),
		save("settings", nil, text("website_url", "maps_url", "min_app_version"),
			[]core.Field{&core.TextField{Name: "wifi_guide", Max: 5000, Help: "How to connect to the Wi-Fi, one step per line. Never put a password here."}}),

		// --- records
		save("audit", []index{plain("at")}, text("at", "actor", "action", "target")),
		save("server_state", []index{uniq("key")}, required("key"), text("value")),
	}
	for _, err := range steps {
		if err != nil {
			return err
		}
	}
	return addStartingRows(app)
}

// The competition schedule. It starts empty: sync-content fills it from content/events.json.
// Ceremonies and concert nights stay in extra_events.
func createEvents(app core.App) error {
	c := core.NewBaseCollection("events")
	for _, g := range [][]core.Field{required("key", "title"), text("category"), typed(false, "starts_at", "ends_at"),
		text("venue", "team_size", "description", "rulebook_url"), numbers("position")} {
		c.Fields.Add(g...)
	}
	c.AddIndex("idx_events_1", true, "key", "")
	return app.Save(c)
}

// There is one rulebook for the whole fest, so its link is a setting and not part of each event.
func oneRulebook(app core.App) error {
	events, err := app.FindCollectionByNameOrId("events")
	if err != nil {
		return err
	}
	events.Fields.RemoveByName("rulebook_url")
	if err := app.Save(events); err != nil {
		return err
	}
	settings, err := app.FindCollectionByNameOrId("settings")
	if err != nil {
		return err
	}
	settings.Fields.Add(text("rulebook_url")...)
	return app.Save(settings)
}

func addStartingRows(app core.App) error {
	add := func(table string, values map[string]any) error {
		c, err := app.FindCollectionByNameOrId(table)
		if err != nil {
			return err
		}
		r := core.NewRecord(c)
		r.Load(values)
		if err := app.Save(r); err != nil {
			return fmt.Errorf("starting row in %s: %w", table, err)
		}
		return nil
	}

	all := "IMPERIAL,EXECUTIVE,ROYAL,INSTITUTE"
	rows := []struct {
		table  string
		values map[string]any
	}{
		{"nights", map[string]any{"key": "EDM", "name": "EDM Night", "subtitle": "Artist TBA", "starts_at": "2027-01-30 19:30", "ends_at": "2027-01-30 22:30", "tiers": all, "position": 1}},
		{"nights", map[string]any{"key": "PRONITE", "name": "Pronite", "subtitle": "Artist TBA", "starts_at": "2027-01-31 19:30", "ends_at": "2027-01-31 22:30", "tiers": all + ",PRONITE", "position": 2}},
		{"extra_events", map[string]any{"title": "Opening Ceremony", "category": "Ceremony", "starts_at": "2027-01-28 18:30", "ends_at": "2027-01-28 21:00", "venue": "Venue TBA", "description": "Ignus 2027 opens."}},
		{"settings", map[string]any{"website_url": "https://ignus.iitj-gymkhana.in", "maps_url": "https://iitj-maps.vercel.app", "wifi_guide": strings.Join([]string{
			"Open your phone’s Settings and tap Wi-Fi.",
			"Turn Wi-Fi on and pick the network name shown above.",
			"Enter your own username and password using the Copy buttons above, then connect.",
			"If a login page opens, use the same details there. If nothing loads, ask at the Help Desk.",
		}, "\n")}},
		{"server_state", map[string]any{"key": "database_label", "value": newDatabaseLabel()}},
	}

	// Meal times are placeholders: change them in the dashboard.
	meal := func(n int, key, label, date, from, to string) {
		rows = append(rows, struct {
			table  string
			values map[string]any
		}{"meals", map[string]any{"key": key, "label": label, "starts_at": date + " " + from, "ends_at": date + " " + to, "venue": "Central Mess", "position": n}})
	}
	meal(1, "day0-dinner", "Dinner", "2027-01-28", "19:30", "22:00")
	for i, date := range []string{"2027-01-29", "2027-01-30", "2027-01-31"} {
		meal(2+i*2, fmt.Sprintf("day%d-breakfast", i+1), "Breakfast", date, "08:00", "10:00")
		meal(3+i*2, fmt.Sprintf("day%d-lunch", i+1), "Lunch", date, "12:30", "15:00")
	}
	meal(8, "day4-breakfast", "Breakfast", "2027-02-01", "08:00", "10:00")

	for _, r := range rows {
		if err := add(r.table, r.values); err != nil {
			return err
		}
	}
	return nil
}

// The label is part of the scanners' cursor. A new one makes every phone download all entries again.
func newDatabaseLabel() string { return security.RandomString(10) }

// checkTypedTimes refuses impossible dates, and an end that isn't after the start.
func checkTypedTimes(app core.App) {
	app.OnRecordValidate("meals", "nights", "events", "extra_events", "event_notices").BindFunc(func(e *core.RecordEvent) error {
		from, to := e.Record.GetString("starts_at"), e.Record.GetString("ends_at")
		if from != "" || to != "" {
			a, errA := parseIST(from)
			b, errB := parseIST(to)
			if errA != nil || errB != nil {
				return fmt.Errorf("starts_at and ends_at must both be real times like 2027-01-29 08:00")
			}
			if !b.After(a) {
				return fmt.Errorf("ends_at must be after starts_at")
			}
		}
		return e.Next()
	})
}

type params = dbx.Params
