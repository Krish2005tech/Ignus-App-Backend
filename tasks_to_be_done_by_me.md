# Your tasks

## Now
- [ ] **Send `website_changes_need.md` to the website team.** This is the biggest risk: without it, nobody can log in to the real app. Agree on **13 January**.
- [ ] Push the newest backend commits (`git push --follow-tags origin main` and `git push --tags`), and check that the repository is **private**.
- [ ] Ask for the Wi-Fi list and the mess sheet. Ask them to format every column as **Text** in Excel, or long numbers get damaged. Ask for some spare rows.
- [ ] Ask the hostel or mess team for the real meal times.

## Deploy (follow `how_to_run_on_vm.md`)
- [ ] Point the subdomain to the VM, and open only ports 22, 80 and 443.
- [ ] Run the load test on the VM. If it fails, move to 2 GB.
- [ ] Install Server 2 and Caddy.
- [ ] Save `SERVER_KEY` in a password manager.
- [ ] Check from your phone that `/_/` says **Not found**.
- [ ] Set up backups and **practise one restore**.

## After deploying

**Fill in the dashboard.** These start empty or with placeholders:
- [ ] `meals`: real times and places. The current times are only guesses.
- [ ] `nights`: artist names and real times.
- [ ] `contacts`, `faqs`, `rules`, `gate_timings`: all empty.
- [ ] `events`: the schedule is dummy data. Put in the real times and venues.
- [ ] `extra_events`: the Opening Ceremony has a placeholder time and venue.
- [ ] `settings`: put in the rulebook link (`rulebook_url`), and check the other links and the Wi-Fi steps.

**Lists**
- [ ] Put the real column and tab names in `import.json`.
- [ ] Import with `--dry-run` first, then for real. Check `stock`.
- [ ] Compare `stock` with the number of outside participants. Mess codes are for Imperial and Executive only.
- [ ] Try one Wi-Fi login on the real network, and one mess code with the mess team.
- [ ] Delete the list files from the VM and from chats.

**People**
- [ ] Add yourself with `add-admin`, then add at least one more admin in the app.
- [ ] Import the team as a CSV in the app. Turn on **Can scan** only for people at the gates.

**App** (GitHub: repository settings → Secrets and variables → Actions → Variables)
- [ ] `VITE_DEBUG` = `false`
- [ ] `VITE_WEBSITE_API_URL` = the website's `app` address
- [ ] `VITE_SERVER2_URL` = `https://<your subdomain>/api/v1`
- [ ] `VITE_WEBSITE_URL` = `https://ignus.iitj-gymkhana.in`
- [ ] Build a signed release APK. Keep the signing key safe: updates need the same one.
- [ ] Decide what iPhone users get. There is only an Android app.

## Rehearsal, 18 January, with real phones
- [ ] Log in with password, with Google, and with a new account.
- [ ] Buy a test pass, tap **Refresh data**, upload IDs, and see the QR, Wi-Fi and meals.
- [ ] Scan one person at two gates at the same moment. Only one may say **Allowed**.
- [ ] Turn off internet on a scanner phone, scan, turn it on again. The entry must appear in the dashboard.
- [ ] Try a screenshot of a QR after one minute. It must be refused.
- [ ] Check the camera in the dark, with a dim and a cracked screen.
- [ ] Give a guest pass, block someone, and re-admit someone.
- [ ] Open and close both nights.

`GATES_CLOSED` appears if the open night isn't today's, so give one night today's date in the dashboard for the rehearsal. **Change it back afterwards.**

Test entries stay in the database. **Before the fest, start with a fresh one:** stop the server and rename `pb_data`. Then repeat the dashboard, lists and people steps above.

## 25 January
- [ ] Stop changing things, except for urgent fixes.
- [ ] Check that both nights have the right dates.
- [ ] Give the Help Desk the problem table from `how_to_run_on_vm.md`, section 10.

## During the fest
- [ ] Each concert day: the checklist in `how_to_run_on_vm.md`, section 10.
- [ ] Wi-Fi login doesn't work: `replace-wifi <email>`. Mess code doesn't work: `replace-mess <email> <meal>`.
- [ ] Check `stock` every day.

## After the fest
- [ ] Before 10 February: export the audit log.
- [ ] By 15 February: delete the backups and the VM, and ask the website team to delete the ID files.
