# Running Server 2 on the VM

For Ubuntu or Debian. **These steps haven't been tried on your VM yet**, so do them once well before the fest.

Replace `app-api.example.com` with your subdomain, and `USER@VM` with your SSH login.

## 1. Prepare

1. **Domain:** add an `A` record for the subdomain that points to the VM's IP address.
2. **Firewall:** in the cloud provider's settings, open only ports 22, 80 and 443. **Never open 8090.**
3. **On the VM, add 2 GB of swap,** so it survives a memory peak:

```
sudo fallocate -l 2G /swapfile && sudo chmod 600 /swapfile
sudo mkswap /swapfile && sudo swapon /swapfile
echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
```

## 2. Build the program

Build it on a computer with Go and more than 1 GB of memory, not on the VM. In PowerShell, in the `backend` folder:

```
go test ./...
$env:GOOS="linux"; $env:GOARCH="amd64"; $env:CGO_ENABLED="0"
go build -trimpath -ldflags "-s -w" -o dist/server2 .
go test -c -o dist/server2-loadtest .
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
```

If `uname -m` on the VM says `aarch64`, use `arm64` instead of `amd64`.

Copy it to the VM:

```
scp dist/server2 dist/server2-loadtest import.json .env.example deploy/Caddyfile deploy/server2.service deploy/litestream.yml USER@VM:
```

## 3. Load test

Do this before anything else, because it shows whether 1 GB is enough. It uses its own temporary data.

```
chmod +x server2-loadtest && LOAD_SECONDS=60 GOMEMLIMIT=500MiB ./server2-loadtest -test.run TestLoad -test.v
```

It must end with `PASS`, with 95% of scans under 500 ms. In another terminal, `free -m` shows the memory. If it fails, use 2 GB for the fest week. Afterwards: `rm server2-loadtest`

## 4. Install

```
sudo useradd --system --home /opt/server2 --shell /usr/sbin/nologin server2
sudo mkdir -p /opt/server2/lists
sudo cp server2 import.json /opt/server2/
sudo cp .env.example /opt/server2/.env
sudo chmod +x /opt/server2/server2
/opt/server2/server2 new-key --dir /tmp/new-key && rm -r /tmp/new-key
sudo nano /opt/server2/.env
```

In `.env`:

| Setting | Value |
|---|---|
| `WEBSITE_API_URL` | The website's `app` address, with `https://` |
| `WEBSITE_PEOPLE_KEY` | The key from the website team |
| `SERVER_KEY` | The key printed above. **Also save it in a password manager.** If it is lost or changed, every QR and login stops working |
| `APP_ORIGINS` | `https://localhost` (the Android app). Add the web app's address if there is one |
| `AUDIT_EXPORT_PASSWORD` | A password for exporting the audit log |
| `DEV_NOW` | Leave empty |

```
sudo chown -R server2:server2 /opt/server2 && sudo chmod 700 /opt/server2 && sudo chmod 600 /opt/server2/.env
sudo cp server2.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now server2
curl http://127.0.0.1:8090/api/v1/health
```

The last line must show `"ok":true`. If not: `sudo journalctl -u server2 -n 50`. A missing setting is explained there.

## 5. HTTPS

Caddy gets the certificate and renews it. Install it with the [official steps](https://caddyserver.com/docs/install#debian-ubuntu-raspbian):

```
sudo apt install --yes debian-keyring debian-archive-keyring apt-transport-https curl
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | sudo gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' | sudo tee /etc/apt/sources.list.d/caddy-stable.list
sudo chmod o+r /usr/share/keyrings/caddy-stable-archive-keyring.gpg /etc/apt/sources.list.d/caddy-stable.list
sudo apt update && sudo apt install caddy
```

Then put your subdomain in the `Caddyfile` and use it:

```
nano Caddyfile
sudo cp Caddyfile /etc/caddy/Caddyfile
sudo caddy validate --config /etc/caddy/Caddyfile && sudo systemctl reload caddy
```

Check from your phone:
- `https://app-api.example.com/api/v1/health` shows `"ok":true`
- `https://app-api.example.com/_/` shows **Not found**. If you see a login page, the dashboard is public: stop and fix the Caddyfile.

## 6. First admin and dashboard

All commands on the VM run like this:

```
cd /opt/server2
sudo -u server2 ./server2 add-admin B22XX0000 "Your Name"
sudo -u server2 ./server2 superuser create you@example.com 'A-LONG-PASSWORD'
```

**Open the dashboard** through SSH from your laptop, then go to `http://localhost:8090/_/`:

```
ssh -L 8090:localhost:8090 USER@VM
```

Edit only `meals`, `nights` (names and times), `contacts`, `faqs`, `rules`, `gate_timings`, `events`, `extra_events`, `event_notices` and `settings` there. **For people, team, guest passes, entries and opening a night, use the app:** changes in the dashboard skip the rules and the audit log.

Times are typed in India time, like `2027-01-29 08:00`.

## 7. Import the lists

Put the real column and tab names in `/opt/server2/import.json` first.

```
sudo mv ~/wifi.xlsx ~/mess.xlsx /opt/server2/lists/ && sudo chown -R server2:server2 /opt/server2/lists
cd /opt/server2
sudo -u server2 ./server2 import-wifi lists/wifi.xlsx --dry-run
sudo -u server2 ./server2 import-wifi lists/wifi.xlsx
sudo -u server2 ./server2 import-mess lists/mess.xlsx --dry-run
sudo -u server2 ./server2 import-mess lists/mess.xlsx
sudo -u server2 ./server2 stock
sudo rm /opt/server2/lists/wifi.xlsx /opt/server2/lists/mess.xlsx
```

More rows later? Import the longer file the same way. Rows already there are skipped.

**Import only the real lists.** There is no undo command: an imported row may already belong to someone.

## 8. Backups

[Litestream](https://litestream.io/install/debian) copies every change to cloud storage within seconds.

1. Create a **private** bucket, for example on Cloudflare R2, and an access key for only that bucket.
2. Install it. This is version 0.5.21. On ARM, use `arm64` instead of `x86_64`:

```
curl -LO https://github.com/benbjohnson/litestream/releases/download/v0.5.21/litestream-0.5.21-linux-x86_64.deb
sudo dpkg -i litestream-0.5.21-linux-x86_64.deb
nano litestream.yml
sudo cp litestream.yml /etc/litestream.yml && sudo chmod 600 /etc/litestream.yml && rm litestream.yml
sudo systemctl enable --now litestream && sudo systemctl restart litestream
sudo journalctl -u litestream -n 20
```

3. **Second backup:** in the dashboard, under **Settings → Backups**, turn on a daily automatic backup.

**Practise a restore now.** This doesn't touch the running server:

```
sudo mkdir /tmp/restore-test
sudo litestream restore -integrity-check full -o /tmp/restore-test/data.db /opt/server2/pb_data/data.db
sudo /opt/server2/server2 stock --dir /tmp/restore-test
sudo rm -r /tmp/restore-test
```

The numbers must match `stock` on the real server.

**Real restore,** after a broken database or on a new VM (do sections 1, 4 and 5 first, with the **same** `SERVER_KEY`):

```
sudo systemctl stop litestream server2
sudo mv /opt/server2/pb_data /opt/server2/pb_data.broken 2>/dev/null; sudo mkdir /opt/server2/pb_data
sudo litestream restore -integrity-check full /opt/server2/pb_data/data.db
sudo chown -R server2:server2 /opt/server2/pb_data
cd /opt/server2 && sudo -u server2 ./server2 after-restore
sudo systemctl start server2 litestream
```

`after-restore` makes every scanner phone download all entries again. Without it, a phone could miss some.

## 9. Update the program

Not on a concert night.

```
scp dist/server2 USER@VM:server2.new
```

On the VM:

```
sudo cp /opt/server2/server2 /opt/server2/server2.old
sudo install -o server2 -g server2 -m 755 server2.new /opt/server2/server2.next
sudo mv /opt/server2/server2.next /opt/server2/server2 && sudo systemctl restart server2
curl http://127.0.0.1:8090/api/v1/health
```

**Go back:** `sudo mv /opt/server2/server2.old /opt/server2/server2 && sudo systemctl restart server2`

## 10. Concert day

**Before gates open**
1. `https://app-api.example.com/api/v1/health` answers.
2. `df -h /` has free space, and `free -m` has free memory.
3. `sudo journalctl -u litestream -n 5` has no errors.
4. Every scanner phone opened the app **with internet** today, and **Lookup** finds people.
5. An admin opened the right night in the app.
6. An admin is at the Help Desk.
7. Nobody uses the website's old check-in tonight.

**If something goes wrong**

| Problem | Do this |
|---|---|
| Server down | Keep scanning. Phones that updated today check passes themselves and send entries later |
| Server doesn't come back | `sudo systemctl restart server2`, then `sudo journalctl -u server2 -n 50` |
| "Offline, can't confirm" for a new buyer | Their phone or the scanner's list is not updated yet. Send them to the Help Desk |
| "No night open" or "not tonight" | An admin opens the right night in the app |
| A scanner phone is lost | An admin turns that person off under **Team**. The phone has no private keys |
| Wrong person let in | An admin uses **Re-admit** for the real one, with a reason |

**After the show:** close the night in the app.

## 11. After the fest

| When | What |
|---|---|
| 2 Feb, 00:00 | QR keys and offline lists stop by themselves |
| Before 10 Feb | Export the audit log in the app. Late offline entries still arrive until 9 Feb |
| 10 Feb, 00:00 | All logins end by themselves |
| By 15 Feb | Delete the backup bucket, then the VM and its disk |
