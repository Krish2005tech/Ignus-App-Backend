# Ignus 2027: Server 2

The app's own backend. It handles passes at the gate, QR codes, scanning, visitor Wi-Fi logins, mess codes, meal times and the admin screens. Accounts, payments and ID files stay on the website.

Go, with PocketBase v0.43.3 as a library. One program and one SQLite database.

| Document | For |
|---|---|
| `how_to_run_on_vm.md` | Putting it on the server, backups, concert-day checklist |
| `tasks_to_be_done_by_me.md` | What you still have to do, in order |
| `website_changes_need.md` | What the website team has to build |
| `../plan_server2.md` | The design and all the rules |
| `../frontend/API.md` | Every request and reply |

## Run it on your computer

You need Go. It downloads the right version by itself the first time.

1. Copy `.env.example` to `.env`. Run `go run . new-key` and paste the result after `SERVER_KEY=`. Choose an `AUDIT_EXPORT_PASSWORD`. Set `DEV_NOW=2027-01-30 20:00` to pretend it is EDM Night.
2. Make the mock website's admin an admin here too: `go run . add-admin B22AD0001 "Aditi Admin"`
3. Start three terminals (PowerShell):

```
# 1. in frontend: the mock website on 8080. Its own mock Server 2 moves to 8099.
$env:MOCK_PORTS="8080,8099"; npm run mock

# 2. in backend: this server
go run . serve --http 127.0.0.1:8090

# 3. in frontend: the app
npm run dev:mock
```

Open `http://localhost:5173`, switch the debug overlay to **Live** and log in.

To start again from nothing, stop the server and delete the `pb_data` folder.

## Commands

On the VM, write `./server2` instead of `go run .`

| Command | What it does |
|---|---|
| `serve` | Runs the server |
| `new-key` | Prints a new `SERVER_KEY` |
| `add-admin <roll number> "<name>"` | Adds the first admin. Add the rest in the app |
| `import-wifi <file> --dry-run` | Checks a Wi-Fi list. Without `--dry-run` it is imported |
| `import-mess <file> --dry-run` | Same for the mess sheet with 8 tabs |
| `sync-content --dry-run` | Shows what the files in `content/` would change. Without `--dry-run` it is saved |
| `stock` | How many logins and codes are left |
| `replace-wifi <email>` | New login for someone whose login doesn't work |
| `replace-mess <email> <meal>` | New code for one meal, such as `day1-lunch` |
| `export-assignments` | Writes who has what to `lists/` (no Wi-Fi passwords) |
| `after-restore` | Run once after restoring a backup |
| `superuser create <email> <password>` | Login for the PocketBase dashboard |

These are safe to run while the server is running.

**Column and tab names** of the lists are in `import.json`. Change them there, not in the code.

## Content files

Edit the files in `content/`, then run `sync-content`. The tables become **equal** to the files: a row that is only in the dashboard is removed, and dashboard edits to these tables are overwritten. The output shows every old value.

- The order in a file is the order in the app. Times are India time, like `2027-01-29 08:00`.
- Keep every field. Use `""` for an empty one.
- `events.json` is the competition schedule. `extra_events.json` is for ceremonies and concert nights. Keep each event in only one of them.
- An event without a time (`""` for both) shows as "TBA".
- `rulebook_url` in `settings.json` is the one rulebook for all events. The app shows it in More, and hides it while it is `""`.
- `events`: don't change a `key` once it is used. A "moved" or "cancelled" notice (`event_notices`, in the dashboard) needs that key as its `event_id`.
- `events`: use the same `title` as the website's event name, or "You're registered" won't show.
- `meals` and `nights`: don't change `key`, add or remove rows. Codes and entries belong to those keys.
- `tiers` in `nights.json` decides which passes may enter that night.
- Opening a night and the VIP single-entry switch stay in the app.
- One mistake in any file means nothing is changed.

## Files

| File | What is in it |
|---|---|
| `main.go`, `server.go`, `config.go`, `clock.go` | Start, routes, `.env`, India time |
| `schema.go` | Tables and starting rows |
| `rules.go` | **Who gets what.** Every pass, lane, night, meal and Wi-Fi rule |
| `website.go`, `sessions.go`, `people.go` | Website connection, logins, `/me` |
| `assign.go`, `importer.go`, `content.go` | Wi-Fi and mess lists, meal times, content |
| `sync.go`, `content/*.json` | Rules, gate timings, contacts, FAQs, meals, nights, events, extra events and settings as files |
| `qr.go`, `scan.go`, `offline.go` | QR codes, scanning, offline phones |
| `admin.go`, `commands.go` | Admin screens, commands above |
| `deploy/` | Files for the VM |

**Changing tables after real data exists:** add a new migration in `schema.go`. Don't edit the first one, because it only runs once.

## Tests

```
go vet ./...
go test ./...
```

Load test (5,000 people, 30 scanner phones, 50 scans a second), in PowerShell:

```
$env:LOAD_SECONDS="30"; go test -run TestLoad -v .; Remove-Item Env:LOAD_SECONDS
```

## Going back to an earlier stage

Every stage is a commit with a tag:

| Tag | Contains |
|---|---|
| `stage-1a-login` | Tables, login, pass rules, website connection |
| `stage-1b-lists` | Wi-Fi and mess lists, meal times, content |
| `stage-2-scanning` | QR, scanning, offline entries |
| `stage-3-admin` | Admin, guest passes, audit log |
| `stage-4-load-test` | Load test and the speed fix it led to |
| `stage-5-docs` | These documents |
| `stage-6-test-fix` | A more reliable log test. **Same as `main` today** |

- **Look at one:** `git switch --detach stage-2-scanning`, and `git switch main` to come back.
- **Continue from one:** `git switch -c fix stage-2-scanning`. `main` stays as it is.

In stages 4 and 5, the test `TestNoSecretsInLogs` can sometimes fail by chance. Run it again. The server itself is fine.

The earlier stages can create a slightly different database. When you switch, use a new `pb_data` folder.

## Never commit

`.env`, `pb_data/` and `lists/`. Git already ignores them, and all `.csv` and `.xlsx` files.
