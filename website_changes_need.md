# Website changes needed for the app

For the website team. The website code has **not** been changed: this only describes what is missing. The code I read has no `app` role, `/app-connect/` page or `/api/app/` routes.

**Without parts 1–3, nobody can log in to the real app.** Please have them on staging by **13 January 2027**: the full rehearsal is on 18 January.

A working example of every new route is in `app/frontend/dev/mock-server.mjs`, and the exact fields are in `app/frontend/API.md`.

## Backend

### 1. A new role: `DEPLOYMENT_ROLE=app`

Run the same code and database as one more service. It allows **only** these routes:

| Route | Status |
|---|---|
| `POST /api/app/auth/exchange`, `/refresh`, `/logout` | new |
| `GET /api/app/people` | new |
| `GET /api/accounts/me/` | exists |
| `PATCH /api/accounts/update-profile/` | exists |
| `GET /api/accounts/colleges/` | exists |
| `POST /api/accounts/user-documents/` | exists |
| `DELETE /api/accounts/delete-account/` | exists |
| `GET /events/schedule/` | exists |
| `GET /health/` | exists |

**Careful:** `internal/router/router.go` checks `cfg.DeploymentRole != "public"` in two places, so a new role would also get the staff routes and admin panel. `internal/config/config.go` and `cmd/server/main.go` check the role too. For `app`, list the allowed routes one by one.

### 2. Login for the app

The app opens the website's login in the phone's browser and gets back a one-time code.

**`POST /api/accounts/app-code/`** (normal website role, needs a website login). The `/app-connect/` page calls it.
- Body: `code_challenge`, `code_challenge_method` (only `S256`), `redirect_uri`
- Reply: `code`
- Accept only these return addresses, compared exactly: `in.ac.iitj.ignus2027://auth`, and the web app's address if there is one
- Make a random code, valid for 60 seconds and usable once. Store only its hash, with the account, challenge and return address

**`POST /api/app/auth/exchange`**
- Body: `code`, `code_verifier`
- Check that `base64url(sha256(code_verifier))` equals the saved `code_challenge`, then mark the code as used in the same step
- Reply: `access_token`, `refresh_token`. A bad, used or expired code gives **400**

**`POST /api/app/auth/refresh`**
- Body: `refresh_token`. Reply: `access_token` and a new `refresh_token`
- **Accept the previous refresh token for about 60 seconds.** On weak networks a reply gets lost and the app asks again. Without this, people are logged out

**`POST /api/app/auth/logout`** with `refresh_token`

**The login must last past the fest, until about 10 February 2027.** Today `maxSessionAge` in `internal/auth/service.go` is 30 days, so someone who logs in on 25 December would be logged out before the fest. Change it for app logins only.

The access token must work on `GET /api/accounts/me/`. Server 2 uses it there to check who is logging in.

### 3. Addresses and limits

- Allow the origin `https://localhost`, which is the Android app, and the headers `Authorization`, `Content-Type` and `Accept`. No cookies are used.
- Hundreds of phones share one campus Wi-Fi address, and Server 2 also calls from a single address. For the `app` role, limit per account rather than per address, or use much higher limits.

### 4. People list for Server 2

**`GET /api/app/people`** with `Authorization: Bearer <key>`. Use a long random key that only Server 2 has, and compare it in constant time. Wrong or missing key: **401**.

```json
{ "people": [ {
  "email": "asha@example.com",
  "email_verified": true,
  "first_name": "Asha",
  "last_name": "Verma",
  "registration_code": "IG-ASH-3155",
  "phone": "9000000001",
  "college": "Example College",
  "has_govt_id": true,
  "has_college_id": true,
  "pass": { "name": "Imperial Gold", "paid": true, "is_gold": true }
} ] }
```

- `pass` is `null` without a pass. Use the same values as `/api/accounts/me/`.
- Always send **everyone** in one reply, or an error. Server 2 treats a person missing from two lists in a row as deleted.
- Server 2 asks every 3 minutes and waits up to one minute.

**Why it matters:** without it, Server 2 only knows people who opened the app. A gate can't look up anyone else, and a new pass is only noticed after **Refresh data** in the app.

## Frontend

1. **Page `/app-connect/`.** The app opens it with `redirect_uri`, `code_challenge`, `code_challenge_method=S256` and `state`.
   - Not logged in: show the normal login or sign-up, then come back here.
   - Logged in: show the account and a **Continue to app** button. It calls `app-code`, then goes to `redirect_uri?code=…&state=…` with the same `state`.
   - Cancelled: go to `redirect_uri?error=cancelled&state=…`
2. **Come back after login.** Password login, Google login, sign-up, email code and profile completion now go to fixed pages. If the person came from the app, they must return to `/app-connect/` with the same values.
3. **Vercel proxy:** allow `POST /api/accounts/app-code/`, or it returns 404.

## Please also know

| Topic | What to do |
|---|---|
| **Pass names** | Server 2 reads the type from the name. It must contain exactly one of `Imperial`, `Executive`, `Royal` or `Pronite`. A pass with another name gives **no entry** |
| **Executive passes** | Can be added at any time. The app needs no update |
| **Refunds** | The website keeps the pass, so tell an app admin. They block it in the app |
| **Old check-in** | Don't use `mark-attendance` or the website's QR on EDM Night (30 Jan) and Pronite (31 Jan). Someone could enter twice |
| **Pass or event names** | Event numbers (`id` in `/events/schedule/`) must stay the same, because "event moved" notices use them |
| **Deleting ID files** | Uploaded IDs are on the website, so the website team deletes them after the fest |

## Tests before the rehearsal

- [ ] Password login, Google login and a new sign-up all return to the app logged in.
- [ ] A used, expired or wrong code is refused.
- [ ] A return address that isn't on the list is refused.
- [ ] The same refresh token twice within 60 seconds works. Ten minutes later it doesn't.
- [ ] On the `app` role, the admin panel, staff routes and payment routes return 404.
- [ ] `/api/app/people` without the key returns 401.
- [ ] The normal website still works exactly as before.
