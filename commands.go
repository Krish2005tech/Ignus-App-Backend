package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/spf13/cobra"
)

// Commands to run on the server, next to `server2 serve`. They are safe to run while it is serving.
func addCommands(pb *pocketbase.PocketBase) {
	add := func(use, short string, args cobra.PositionalArgs, run func(args []string) error) *cobra.Command {
		c := &cobra.Command{Use: use, Short: short, Args: args, SilenceUsage: true, SilenceErrors: true, RunE: func(_ *cobra.Command, a []string) error {
			if err := pb.RunAllMigrations(); err != nil {
				return err
			}
			return run(a)
		}}
		pb.RootCmd.AddCommand(c)
		return c
	}

	add("new-key", "Print a new random SERVER_KEY for .env", cobra.NoArgs, func([]string) error {
		fmt.Println(security.RandomString(48))
		return nil
	})

	var dryWifi, dryMess bool
	settings := func() (*importSettings, error) { return readImportSettings("import.json") }
	c := add("import-wifi <file>", "Import the Wi-Fi list (.xlsx or .csv)", cobra.ExactArgs(1), func(a []string) error {
		set, err := settings()
		if err != nil {
			return err
		}
		return importWifi(pb, set, a[0], dryWifi, os.Stdout)
	})
	c.Flags().BoolVar(&dryWifi, "dry-run", false, "only check the file")
	c = add("import-mess <file>", "Import the mess codes (.xlsx, one tab per meal)", cobra.ExactArgs(1), func(a []string) error {
		set, err := settings()
		if err != nil {
			return err
		}
		return importMess(pb, set, a[0], dryMess, os.Stdout)
	})
	c.Flags().BoolVar(&dryMess, "dry-run", false, "only check the file")

	var drySync bool
	c = add("sync-content", "Make rules, meals, contacts and other content equal to the files in content/", cobra.NoArgs, func([]string) error {
		return syncContent(pb, "content", drySync, time.Now(), os.Stdout)
	})
	c.Flags().BoolVar(&drySync, "dry-run", false, "only check the files and show what would change")

	add("stock", "Show how many Wi-Fi logins and mess codes are left", cobra.NoArgs, func([]string) error {
		return printStock(pb, os.Stdout)
	})
	add("replace-wifi <email>", "Give someone a new Wi-Fi login because theirs doesn't work", cobra.ExactArgs(1), func(a []string) error {
		return replaceCommand(pb, "wifi_logins", a[0], "")
	})
	add("replace-mess <email> <meal>", "Give someone a new code for one meal, e.g. day1-lunch", cobra.ExactArgs(2), func(a []string) error {
		return replaceCommand(pb, "mess_codes", a[0], a[1])
	})
	add("export-assignments", "Write who has which Wi-Fi username and mess code to lists/", cobra.NoArgs, func([]string) error {
		return exportAssignments(pb, "lists")
	})
	add("after-restore", "Run once after restoring a backup: every phone downloads all entries again", cobra.NoArgs, func([]string) error {
		if err := renameDatabase(pb); err != nil {
			return err
		}
		fmt.Println("Done. Scanner phones download the full list of entries at their next update.")
		return nil
	})
	add("add-admin <roll number> <name>", "Add the first admin", cobra.ExactArgs(2), func(a []string) error {
		return addAdmin(pb, a[0], a[1], time.Now())
	})
}

func renameDatabase(app core.App) error {
	_, err := app.NonconcurrentDB().Update("server_state", dbx.Params{"value": newDatabaseLabel()}, dbx.HashExp{"key": "database_label"}).Execute()
	return err
}

func printStock(app core.App, w io.Writer) error {
	type row struct {
		Name   string `db:"name"`
		Free   int    `db:"free"`
		Used   int    `db:"used"`
		Faulty int    `db:"faulty"`
	}
	const counts = "COALESCE(SUM(person = '' AND faulty = 0), 0) free, COALESCE(SUM(person != '' AND faulty = 0), 0) used, COALESCE(SUM(faulty), 0) faulty"
	var rows, meals []row
	if err := app.DB().NewQuery("SELECT 'Wi-Fi' name, " + counts + " FROM wifi_logins").All(&rows); err != nil {
		return err
	}
	if err := app.DB().NewQuery("SELECT m.key name, " + strings.NewReplacer("person", "c.person", "SUM(faulty)", "SUM(c.faulty)", "AND faulty", "AND c.faulty").Replace(counts) +
		" FROM meals m LEFT JOIN mess_codes c ON c.meal = m.key GROUP BY m.key ORDER BY m.position").All(&meals); err != nil {
		return err
	}
	fmt.Fprintf(w, "%-16s %7s %7s %7s\n", "", "free", "used", "faulty")
	for _, r := range append(rows, meals...) {
		fmt.Fprintf(w, "%-16s %7d %7d %7d\n", r.Name, r.Free, r.Used, r.Faulty)
	}
	return nil
}

func replaceCommand(app core.App, table, email, meal string) error {
	p, err := one[Person](app.DB().Select("*").From("people").Where(dbx.HashExp{"email": cleanEmail(email)}))
	if err != nil {
		return err
	}
	if p == nil {
		return errors.New("nobody with that email has logged in")
	}
	only, what := dbx.HashExp{}, "Wi-Fi login"
	if meal != "" {
		only, what = dbx.HashExp{"meal": meal}, "mess code for "+meal
	}
	if err := replaceFaulty(app, table, only, p.ID, time.Now()); err != nil {
		return err
	}
	fmt.Println("Done. They see it after a refresh in the app.")
	return addAudit(app, time.Now(), "Server command", "Replaced "+what, p.Name)
}

// safeCell stops a name like "=cmd()" from running as a formula in Excel.
func safeCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func exportAssignments(app core.App, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	write := func(name, sql string, header ...string) error {
		var rows []dbx.NullStringMap
		if err := app.DB().NewQuery(sql).All(&rows); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		w := csv.NewWriter(f)
		w.Write(header)
		for _, r := range rows {
			line := make([]string, len(header))
			for i, h := range header {
				line[i] = safeCell(r[h].String)
			}
			w.Write(line)
		}
		w.Flush()
		fmt.Printf("%s: %d rows\n", filepath.Join(dir, name), len(rows))
		return w.Error()
	}
	who := "p.name, p.email, p.ignus_id, p.phone"
	return errors.Join(
		write("assigned-wifi.csv", "SELECT "+who+", w.ssid, w.username, w.assigned_at, CASE w.faulty WHEN 1 THEN 'yes' ELSE '' END faulty FROM wifi_logins w JOIN people p ON p.id = w.person ORDER BY w.position",
			"name", "email", "ignus_id", "phone", "ssid", "username", "assigned_at", "faulty"),
		write("assigned-mess.csv", "SELECT "+who+", c.meal, c.code, c.assigned_at, CASE c.faulty WHEN 1 THEN 'yes' ELSE '' END faulty FROM mess_codes c JOIN people p ON p.id = c.person ORDER BY c.position",
			"name", "email", "ignus_id", "phone", "meal", "code", "assigned_at", "faulty"))
}

var rollPattern = regexp.MustCompile(`^[A-Z0-9]{5,12}$`)

func addAdmin(app core.App, roll, name string, now time.Time) error {
	roll, name = strings.ToUpper(strings.TrimSpace(roll)), strings.TrimSpace(name)
	if !rollPattern.MatchString(roll) || name == "" {
		return errors.New(`use: server2 add-admin B22XX0000 "Full Name"`)
	}
	_, err := app.NonconcurrentDB().NewQuery(`INSERT INTO organisers (id, name, roll_no, email, phone, team, vip_lane, can_scan, is_admin, active, source, added_at)
		VALUES ({:id}, {:name}, {:roll}, {:email}, '', 'Core', 0, 1, 1, 1, 'COMMAND', {:at})
		ON CONFLICT (roll_no) DO UPDATE SET is_admin = 1, active = 1`).Bind(dbx.Params{
		"id": core.GenerateDefaultRandomId(), "name": name, "roll": roll, "email": strings.ToLower(roll) + instiDomain, "at": stamp(now)}).Execute()
	if err != nil {
		return err
	}
	fmt.Println(roll, "is now an admin. They log in with", strings.ToLower(roll)+instiDomain)
	return addAudit(app, now, "Server command", "Made admin", name)
}
