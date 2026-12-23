package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/xuri/excelize/v2"
)

// Reads the Wi-Fi and mess lists. Messages give tab and row numbers only, never a password or code.

type importSettings struct {
	Wifi struct {
		Tab      string `json:"tab"`
		SSID     string `json:"ssid_column"`
		Username string `json:"username_column"`
		Password string `json:"password_column"`
		SameSSID string `json:"same_ssid_for_all"`
	} `json:"wifi"`
	Mess struct {
		Code string            `json:"code_column"`
		Tabs map[string]string `json:"tabs"`
	} `json:"mess"`
}

func readImportSettings(path string) (*importSettings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s importSettings
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return nil, fmt.Errorf("import.json: %w", err)
	}
	return &s, nil
}

// tidy makes "  Day 0  dinner" and "Day 0 Dinner" equal.
func tidy(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// problems collects every mistake, so a file can be fixed in one go.
type problems []string

func (p *problems) add(format string, a ...any) { *p = append(*p, fmt.Sprintf(format, a...)) }
func (p problems) err() error                   { return p.errAs("nothing was imported") }
func (p problems) errAs(result string) error {
	if len(p) == 0 {
		return nil
	}
	shown := p
	if len(shown) > 20 {
		shown = append(append(problems{}, p[:20]...), fmt.Sprintf("… and %d more", len(p)-20))
	}
	return errors.New(result + ". Problems:\n  - " + strings.Join(shown, "\n  - "))
}

type cell struct {
	value  string
	bad    string // why this cell can't be trusted
	number bool   // stored as a number, so leading zeros may be gone
}

type sheet struct {
	name string
	rows [][]cell
}

var (
	allDigits = regexp.MustCompile(`^\d+$`)
	damaged   = regexp.MustCompile(`^\d+(\.\d+)?[eE]\+\d+$`) // 1.23457E+17
)

const damagedNumber = "Excel changed a long number. Format the column as Text and get a fresh copy"

func textCell(s string) cell {
	s = strings.TrimSpace(s)
	if damaged.MatchString(s) {
		return cell{value: s, bad: damagedNumber}
	}
	return cell{value: s}
}

// numberCell accepts only numbers that Excel can hold exactly.
func numberCell(raw, shown string) cell {
	raw, shown = strings.TrimSpace(raw), strings.TrimSpace(shown)
	switch {
	case raw == "" && shown == "":
		return cell{}
	case !allDigits.MatchString(raw) || len(raw) > 15:
		return cell{value: raw, bad: damagedNumber}
	case allDigits.MatchString(shown):
		return cell{value: shown, number: true} // keeps zeros added by a format like 0000
	case damaged.MatchString(shown):
		return cell{value: raw, number: true}
	}
	return cell{value: raw, bad: "Excel turned this into a date or formatted number. Format the column as Text and get a fresh copy"}
}

func readSheets(path string) ([]sheet, error) {
	if strings.EqualFold(filepath.Ext(path), ".csv") {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(data, []byte("\ufeff"))))
		r.FieldsPerRecord = -1
		s := sheet{name: filepath.Base(path)}
		for {
			row, err := r.Read()
			if errors.Is(err, io.EOF) {
				return []sheet{s}, nil
			}
			if err != nil {
				var pe *csv.ParseError
				if errors.As(err, &pe) {
					return nil, fmt.Errorf("the CSV is broken at line %d", pe.Line)
				}
				return nil, err
			}
			line, _ := r.FieldPos(0)
			for len(s.rows) < line-1 { // keep row numbers equal to line numbers
				s.rows = append(s.rows, nil)
			}
			cells := make([]cell, len(row))
			for i, v := range row {
				cells[i] = textCell(v)
			}
			s.rows = append(s.rows, cells)
		}
	}

	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot open %s as Excel (.xlsx) or .csv: %w", filepath.Base(path), err)
	}
	defer f.Close()
	var out []sheet
	for _, name := range f.GetSheetList() {
		shown, err := f.GetRows(name)
		if err != nil {
			return nil, err
		}
		raw, err := f.GetRows(name, excelize.Options{RawCellValue: true})
		if err != nil {
			return nil, err
		}
		s := sheet{name: name}
		for y := range raw {
			cells := make([]cell, len(raw[y]))
			for x := range raw[y] {
				display := ""
				if y < len(shown) && x < len(shown[y]) {
					display = shown[y][x]
				}
				at, err := excelize.CoordinatesToCellName(x+1, y+1)
				if err != nil {
					return nil, err
				}
				kind, err := f.GetCellType(name, at)
				if err != nil {
					return nil, err
				}
				switch kind {
				case excelize.CellTypeSharedString, excelize.CellTypeInlineString, excelize.CellTypeFormula:
					cells[x] = textCell(raw[y][x])
				case excelize.CellTypeUnset, excelize.CellTypeNumber:
					cells[x] = numberCell(raw[y][x], display)
				default: // error, true/false or date
					cells[x] = cell{value: raw[y][x], bad: "the cell holds an error, a date or true/false"}
				}
			}
			s.rows = append(s.rows, cells)
		}
		out = append(out, s)
	}
	return out, nil
}

func findSheet(sheets []sheet, name string) (*sheet, error) {
	var names []string
	for i := range sheets {
		if tidy(sheets[i].name) == tidy(name) {
			return &sheets[i], nil
		}
		names = append(names, `"`+sheets[i].name+`"`)
	}
	return nil, fmt.Errorf("there is no tab %q. The file has: %s", name, strings.Join(names, ", "))
}

type foundRow struct {
	number int // as shown in Excel
	cells  []cell
}

// columns finds the header row (within the first 10 rows) and returns the wanted columns of every
// row below it. Rows where all wanted cells are empty are skipped.
func (s *sheet) columns(names ...string) ([]foundRow, error) {
	header, places := -1, make([]int, len(names))
	for y := 0; y < len(s.rows) && y < 10 && header < 0; y++ {
		found := 0
		for i, n := range names {
			places[i] = -1
			for x, c := range s.rows[y] {
				if tidy(c.value) != tidy(n) {
					continue
				}
				if places[i] >= 0 {
					return nil, fmt.Errorf("tab %q has two columns named %q", s.name, n)
				}
				places[i] = x
				found++
			}
		}
		if found == len(names) {
			header = y
		}
	}
	if header < 0 {
		first := []string{}
		for _, row := range s.rows {
			for _, c := range row {
				if c.value != "" {
					first = append(first, `"`+c.value+`"`)
				}
			}
			if len(first) > 0 {
				break
			}
		}
		// The first row is normally the headings. If it isn't, it could hold real values.
		if len(s.rows) > 0 && len(first) > 0 && !looksLikeHeadings(s.rows) {
			first = []string{"(no heading row found)"}
		}
		return nil, fmt.Errorf("tab %q needs these columns: %s. Its first row has: %s", s.name, strings.Join(names, ", "), strings.Join(first, ", "))
	}
	var out []foundRow
	for y := header + 1; y < len(s.rows); y++ {
		r := foundRow{number: y + 1, cells: make([]cell, len(names))}
		empty := true
		for i, x := range places {
			if x < len(s.rows[y]) {
				r.cells[i] = s.rows[y][x]
			}
			empty = empty && r.cells[i].value == ""
		}
		if !empty {
			out = append(out, r)
		}
	}
	return out, nil
}

// looksLikeHeadings is careful on purpose: a first row with any digit might be a real login or code.
func looksLikeHeadings(rows [][]cell) bool {
	for _, row := range rows {
		seen := false
		for _, c := range row {
			if c.value == "" {
				continue
			}
			seen = true
			if strings.ContainsAny(c.value, "0123456789@#$%&*!") {
				return false
			}
		}
		if seen {
			return true
		}
	}
	return false
}

func mixedLengths(rows []foundRow, column int) bool {
	length := 0
	for _, r := range rows {
		if c := r.cells[column]; c.number {
			if length != 0 && length != len(c.value) {
				return true
			}
			length = len(c.value)
		}
	}
	return false
}

const zeroWarning = "note: %s has numbers of different lengths. If they should start with 0, Excel removed the zeros: format the column as Text and get a fresh copy.\n"

var errDryRun = errors.New("dry run")

func lastPosition(tx core.App, table string) (n int, err error) {
	err = tx.DB().Select("COALESCE(MAX(position), 0)").From(table).Row(&n)
	return
}

func importWifi(app core.App, set *importSettings, path string, dryRun bool, say io.Writer) error {
	sheets, err := readSheets(path)
	if err != nil {
		return err
	}
	w := set.Wifi
	var tab *sheet
	switch {
	case w.Tab != "":
		if tab, err = findSheet(sheets, w.Tab); err != nil {
			return err
		}
	case len(sheets) == 1:
		tab = &sheets[0]
	default:
		return fmt.Errorf(`the file has %d tabs: write the right one under "tab" in import.json`, len(sheets))
	}

	names, ssidAt, userAt := []string{w.Password}, -1, -1
	if w.Password == "" {
		return errors.New("import.json: password_column is empty")
	}
	if w.SameSSID == "" {
		if w.SSID == "" {
			return errors.New("import.json: fill in ssid_column or same_ssid_for_all")
		}
		ssidAt = len(names)
		names = append(names, w.SSID)
	}
	if w.Username != "" {
		userAt = len(names)
		names = append(names, w.Username)
	}
	rows, err := tab.columns(names...)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return errors.New("the list has no rows")
	}
	for i, n := range names {
		if mixedLengths(rows, i) {
			fmt.Fprintf(say, zeroWarning, "column "+n)
		}
	}

	var bad problems
	type login struct{ ssid, username, password string }
	list, seen := make([]login, 0, len(rows)), map[string]int{}
	key := func(l login) string {
		if l.username != "" {
			return l.ssid + "\x00u\x00" + l.username
		}
		return l.ssid + "\x00p\x00" + l.password
	}
	for _, r := range rows {
		ok := true
		for i, c := range r.cells {
			if c.value == "" {
				bad.add("row %d: %s is empty", r.number, names[i])
				ok = false
			} else if c.bad != "" {
				bad.add("row %d, %s: %s", r.number, names[i], c.bad)
				ok = false
			}
		}
		if !ok {
			continue
		}
		l := login{ssid: w.SameSSID, password: r.cells[0].value}
		if ssidAt >= 0 {
			l.ssid = r.cells[ssidAt].value
		}
		if userAt >= 0 {
			l.username = r.cells[userAt].value
		}
		if before, dup := seen[key(l)]; dup {
			bad.add("row %d repeats the login of row %d", r.number, before)
			continue
		}
		seen[key(l)] = r.number
		list = append(list, l)
	}

	added, known := 0, 0
	err = app.RunInTransaction(func(tx core.App) error {
		var old []wifiLogin
		if err := tx.DB().Select("id", "ssid", "username", "password").From("wifi_logins").All(&old); err != nil {
			return err
		}
		have := map[string]string{}
		for _, o := range old {
			have[key(login{o.SSID, o.Username, o.Password})] = o.Password
		}
		position, err := lastPosition(tx, "wifi_logins")
		if err != nil {
			return err
		}
		for _, l := range list {
			if password, exists := have[key(l)]; exists {
				if password != l.password {
					bad.add("row %d: this username was imported before with a different password", seen[key(l)])
				}
				known++
				continue
			}
			position++
			added++
			if _, err := tx.DB().Insert("wifi_logins", dbx.Params{"id": core.GenerateDefaultRandomId(), "ssid": l.ssid, "username": l.username, "password": l.password, "position": position, "person": "", "assigned_at": "", "faulty": false}).Execute(); err != nil {
				return errors.New("the database refused a row. Nothing was imported")
			}
		}
		if err := bad.err(); err != nil {
			return err
		}
		if dryRun {
			return errDryRun
		}
		return nil
	})
	return report(say, err, dryRun, fmt.Sprintf("Wi-Fi: %d new, %d already there", added, known))
}

func report(say io.Writer, err error, dryRun bool, line string) error {
	if err != nil && !errors.Is(err, errDryRun) {
		return err
	}
	fmt.Fprintln(say, line)
	if dryRun {
		fmt.Fprintln(say, "Dry run: the file is fine and nothing was saved.")
	} else {
		fmt.Fprintln(say, "Imported.")
	}
	return nil
}

func importMess(app core.App, set *importSettings, path string, dryRun bool, say io.Writer) error {
	sheets, err := readSheets(path)
	if err != nil {
		return err
	}
	if set.Mess.Code == "" {
		return errors.New("import.json: code_column is empty")
	}
	keys, err := mealKeys(app.DB())
	if err != nil {
		return err
	}
	var bad problems
	isMeal := map[string]bool{}
	for _, k := range keys {
		isMeal[k] = true
		if set.Mess.Tabs[k] == "" {
			bad.add("import.json has no tab for the meal %q", k)
		}
	}
	for k := range set.Mess.Tabs {
		if !isMeal[k] {
			bad.add("import.json has a tab for %q, but there is no such meal", k)
		}
	}

	type code struct {
		row   int
		value string
	}
	lists, usedTabs := map[string][]code{}, map[string]string{}
	for _, k := range keys {
		name := set.Mess.Tabs[k]
		if name == "" {
			continue
		}
		if other, used := usedTabs[tidy(name)]; used {
			bad.add("import.json uses tab %q for both %s and %s", name, other, k)
			continue
		}
		usedTabs[tidy(name)] = k
		tab, err := findSheet(sheets, name)
		if err != nil {
			bad.add("%v", err)
			continue
		}
		rows, err := tab.columns(set.Mess.Code)
		if err != nil {
			bad.add("%v", err)
			continue
		}
		if len(rows) == 0 {
			bad.add("tab %q has no codes", tab.name)
		}
		if mixedLengths(rows, 0) {
			fmt.Fprintf(say, zeroWarning, "tab "+tab.name)
		}
		seen := map[string]int{}
		for _, r := range rows {
			c := r.cells[0]
			if c.bad != "" {
				bad.add("tab %q, row %d: %s", tab.name, r.number, c.bad)
			} else if before, dup := seen[c.value]; dup {
				bad.add("tab %q, row %d repeats the code of row %d", tab.name, r.number, before)
			} else {
				seen[c.value] = r.number
				lists[k] = append(lists[k], code{r.number, c.value})
			}
		}
	}
	if err := bad.err(); err != nil {
		return err
	}

	var lines []string
	err = app.RunInTransaction(func(tx core.App) error {
		position, err := lastPosition(tx, "mess_codes")
		if err != nil {
			return err
		}
		for _, k := range keys {
			var old []string
			if err := tx.DB().Select("code").From("mess_codes").Where(dbx.HashExp{"meal": k}).Column(&old); err != nil {
				return err
			}
			have := map[string]bool{}
			for _, c := range old {
				have[c] = true
			}
			added, known := 0, 0
			for _, c := range lists[k] {
				if have[c.value] {
					known++
					continue
				}
				position++
				added++
				if _, err := tx.DB().Insert("mess_codes", dbx.Params{"id": core.GenerateDefaultRandomId(), "meal": k, "code": c.value, "position": position, "person": "", "assigned_at": "", "faulty": false}).Execute(); err != nil {
					return errors.New("the database refused a row. Nothing was imported")
				}
			}
			lines = append(lines, fmt.Sprintf("%-16s %d new, %d already there", k, added, known))
		}
		if dryRun {
			return errDryRun
		}
		return nil
	})
	return report(say, err, dryRun, strings.Join(lines, "\n"))
}
