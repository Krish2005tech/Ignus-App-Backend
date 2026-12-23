package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// Makes the content tables equal to the JSON files in content/. The order in a file is the order in
// the app. Either every file is taken over, or nothing changes.

type contentTable struct {
	name   string   // the table, and the file without .json
	key    string   // tells rows apart, so a changed row keeps its id. "" means the table has one row
	fields []string // every one must be in the file
	fixed  bool     // other tables use these keys, so rows can be changed but not added or removed
}

// is_open and vip_single_entry of a night are left out on purpose: the app's admin screens set them.
var contentTables = []contentTable{
	{"rules", "rule", []string{"rule"}, false},
	{"gate_timings", "gate", []string{"gate", "timing"}, false},
	{"contacts", "name", []string{"name", "role", "phone"}, false},
	{"faqs", "question", []string{"category", "question", "answer"}, false},
	{"events", "key", []string{"key", "title", "category", "starts_at", "ends_at", "venue", "team_size", "description"}, false},
	{"extra_events", "title", []string{"title", "category", "starts_at", "ends_at", "venue", "description"}, false},
	{"meals", "key", []string{"key", "label", "starts_at", "ends_at", "venue"}, true},
	{"nights", "key", []string{"key", "name", "subtitle", "starts_at", "ends_at", "tiers"}, true},
	{"settings", "", []string{"website_url", "maps_url", "min_app_version", "rulebook_url", "wifi_guide"}, false},
}

// Fields written as a list in the file, and what joins them in the database.
var listFields = map[string]string{"tiers": ",", "wifi_guide": "\n"}

func readContent(dir string, t contentTable, bad *problems) (rows []map[string]string) {
	file := t.name + ".json"
	data, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		bad.add("%s can't be read: %v", file, err)
		return nil
	}
	data = bytes.TrimPrefix(data, []byte("\ufeff"))

	var items []map[string]any
	switch t.name {
	case "rules": // just a list of texts
		var list []any
		err = json.Unmarshal(data, &list)
		for _, x := range list {
			items = append(items, map[string]any{"rule": x})
		}
	case "settings": // just one item
		items = make([]map[string]any, 1)
		err = json.Unmarshal(data, &items[0])
	default:
		err = json.Unmarshal(data, &items)
	}
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		line := 1 + bytes.Count(data[:min(int(syntax.Offset), len(data))], []byte("\n"))
		bad.add("%s, near line %d: %v. Often a comma is missing, or there is one too many", file, line, err)
		return nil
	}
	if err != nil || items == nil {
		bad.add("%s doesn't have the expected form. Compare it with the version in Git", file)
		return nil
	}

	seen := map[string]bool{}
	for i, item := range items {
		where, row := fmt.Sprintf("%s, item %d", file, i+1), map[string]string{}
		for name := range item {
			if !slices.Contains(t.fields, name) {
				bad.add("%s: there is no field %q", where, name)
			}
		}
		for _, name := range t.fields {
			value, there := item[name]
			text, ok := contentText(name, value)
			switch {
			case !there:
				bad.add("%s: %s is missing", where, name)
			case !ok && listFields[name] != "":
				bad.add(`%s: %s must be a list, like ["A", "B"]`, where, name)
			case !ok:
				bad.add("%s: %s must be text in quotes", where, name)
			}
			row[name] = text
		}
		for _, tier := range splitList(row["tiers"]) {
			if tier != "INSTITUTE" && !slices.Contains(passTiers, tier) {
				bad.add("%s: there is no pass tier %q", where, tier)
			}
		}
		if key := row[t.key]; t.key != "" && key != "" {
			if seen[key] {
				bad.add("%s: %q is in the file twice", where, key)
			}
			seen[key] = true
		}
		rows = append(rows, row)
	}
	return rows
}

func contentText(field string, value any) (string, bool) {
	join, isList := listFields[field]
	if !isList {
		s, ok := value.(string)
		return strings.TrimSpace(s), ok
	}
	list, ok := value.([]any)
	parts := []string{}
	for _, x := range list {
		s, isText := x.(string)
		ok = ok && isText
		parts = append(parts, strings.TrimSpace(s))
	}
	return strings.Join(parts, join), ok
}

func syncContent(app core.App, dir string, dryRun bool, now time.Time, say io.Writer) error {
	var bad problems
	files := map[string][]map[string]string{}
	for _, t := range contentTables {
		files[t.name] = readContent(dir, t, &bad)
	}
	if err := bad.errAs("nothing was changed"); err != nil {
		return err
	}

	var details, totals, changedTables []string
	err := app.RunInTransaction(func(tx core.App) error {
		for _, t := range contentTables {
			before := len(details)
			total, err := syncTable(tx, t, files[t.name], &details, &bad)
			if err != nil {
				return err
			}
			totals = append(totals, total)
			if len(details) > before {
				changedTables = append(changedTables, t.name)
			}
		}
		if err := bad.errAs("nothing was changed"); err != nil {
			return err
		}
		if dryRun {
			return errDryRun
		}
		if len(changedTables) == 0 {
			return nil
		}
		return addAudit(tx, now, "Server command", "Synced content", strings.Join(changedTables, ", "))
	})
	if err != nil && !errors.Is(err, errDryRun) {
		return err
	}
	// Old values are printed too, so an edit made in the dashboard can be found again.
	for _, line := range append(details, totals...) {
		fmt.Fprintln(say, line)
	}
	if dryRun {
		fmt.Fprintln(say, "Dry run: the files are fine and nothing was saved.")
	} else {
		fmt.Fprintln(say, "Synced.")
	}
	return nil
}

func syncTable(tx core.App, t contentTable, rows []map[string]string, details *[]string, bad *problems) (string, error) {
	old, err := rowsOf(tx, t.name, "id")
	if err != nil {
		return "", err
	}
	table, err := tx.FindCollectionByNameOrId(t.name)
	if err != nil {
		return "", err
	}
	note := func(format string, a ...any) {
		*details = append(*details, t.name+": "+fmt.Sprintf(format, a...))
	}
	added, changed, removed := 0, 0, 0
	for i, row := range rows {
		name := row[t.key] // "" for settings
		at := slices.IndexFunc(old, func(r *core.Record) bool { return t.key == "" || r.GetString(t.key) == name })
		var r *core.Record
		var edits []string
		switch {
		case at >= 0:
			r = old[at]
			old = slices.Delete(old, at, at+1)
		case t.fixed:
			bad.add("%s.json: %q is not one of the existing keys", t.name, name)
			continue
		default:
			r = core.NewRecord(table)
		}
		for _, f := range t.fields {
			if was := r.GetString(f); was != row[f] {
				edits = append(edits, fmt.Sprintf("%s %q -> %q", f, was, row[f]))
				r.Set(f, row[f])
			}
		}
		if t.key != "" && r.GetInt("position") != i+1 {
			edits = append(edits, fmt.Sprintf("position %d -> %d", r.GetInt("position"), i+1))
			r.Set("position", i+1)
		}
		switch {
		case r.IsNew():
			added++
			note("new %q", name)
		case len(edits) == 0:
			continue
		default:
			changed++
			note("%s", strings.TrimSpace(name+" "+strings.Join(edits, ", ")))
		}
		if err := tx.Save(r); err != nil {
			bad.add("%s.json, item %d: %v", t.name, i+1, err)
		}
	}
	for _, r := range old {
		if t.fixed {
			bad.add("%s.json: %q is missing. Other data uses it, so it can't be removed", t.name, r.GetString(t.key))
			continue
		}
		removed++
		values := []string{}
		for _, f := range t.fields {
			values = append(values, fmt.Sprintf("%s %q", f, r.GetString(f)))
		}
		note("removed %s", strings.Join(values, ", "))
		if err := tx.Delete(r); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%-13s %3d in the file: %d new, %d changed, %d removed", t.name, len(rows), added, changed, removed), nil
}
