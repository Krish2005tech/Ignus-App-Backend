# Website changes needed for the Ignus 2027 app

For the website team. Everything you need is in this document.

## The systems

| Name | What it is |
|---|---|
| **Website** | The public site, e.g. `https://ignus.iitj-gymkhana.in` |
| **Public API** | Your backend today, `DEPLOYMENT_ROLE=public`, reached through the Vercel proxy |
| **App API** | **New.** The same backend and database, running as one more service with `DEPLOYMENT_ROLE=app`. The app calls it directly, not through Vercel |
| **App** | The Android app. Its web origin is `https://localhost` |
| **Server 2** | The app team's own server for QR codes and gate scanning. It only reads from the App API |

**How login works**

1. The app opens `<website>/app-connect/` in the phone's browser.
2. The person logs in as usual and taps **Continue to app**.
3. The page gets a one-time code from the Public API and sends the browser back to the app with it.
4. The app swaps the code for its own login at the App API.

## What to build

| # | Work | Where |
|---|---|---|
| 1 | The `app` role | Backend |
| 2 | `POST /api/accounts/app-code/` | Public API |
| 3 | `POST /api/app/auth/exchange`, `/refresh`, `/logout` | App API |
| 4 | `/app-connect/` page and coming back after login | Website |
| 5 | Secrets, settings and allowed lists | Deployment |
| 6 | `GET /api/app/people` | App API |

**Rules for every reply**

- JSON. Errors look like your current ones: `{ "code": "SOME_CODE", "error": "Message shown to the user" }`. The app shows `error` to the person.
- Use **401** only for a bad or expired login. For a database problem or overload use **5xx**. The app logs people out when a refresh gives 401.
- Use the paths exactly as written: `/api/app/...` has **no** slash at the end, the existing routes do. Never answer with a redirect.
- Extra fields in a reply are fine. Missing or renamed fields are not.

---

## 1. The `app` role

It serves **only** these routes. Everything else returns **404**, including the admin panel, staff, payment, ERP and website login routes.

| Route | Login | Status |
|---|---|---|
| `POST /api/app/auth/exchange` | none | new |
| `POST /api/app/auth/refresh` | none | new |
| `POST /api/app/auth/logout` | none | new |
| `GET /api/app/people` | people key | new |
| `GET /api/accounts/me/` | access token | exists |
| `PATCH /api/accounts/update-profile/` | access token | exists |
| `GET /api/accounts/colleges/` | access token | exists |
| `POST /api/accounts/user-documents/` | access token | exists |
| `DELETE /api/accounts/delete-account/` | access token | exists |
| `GET /events/schedule/` | none | exists |
| `GET /health/` | none | exists |

The other hosted roles must return 404 for `/api/app/...`.

**Watch out for these in the current code:**

- **Staff routes:** they are added whenever `cfg.DeploymentRole != "public"`, in two places. A new role would get them too, so list the `app` routes one by one.
- **Startup:** the config only accepts `local`, `public` and `admin`. Add `app`.
- **No proxy:** the App API must not need `X-Proxy-Secret`, and must not require the `Origin` to be the website.
- **Login header:** read only `Authorization: Bearer <access_token>` and ignore cookies. The app never sends cookies.
- **CORS:** today's allowed headers don't include `Authorization`. See part 5.

**Limits.** Hundreds of phones share one campus Wi-Fi address, Server 2 calls from one address, and without the proxy the backend may see only Google's address. So **use no per-IP limits on the `app` role**. Your current per-account limits can stay: 5 uploads and 120 college searches a minute. Don't add a limit to `/me/` below 60 a minute per account.

---

## 2. `POST /api/accounts/app-code/` (Public API)

Called by the `/app-connect/` page. Needs the normal website login (cookie). Limit: 10 a minute per account.

**Request**

```json
{
  "code_challenge": "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
  "code_challenge_method": "S256",
  "redirect_uri": "in.ac.iitj.ignus2027://auth"
}
```

**Reply: 200**

```json
{ "code": "q3Zk0c1w5V8n2sYt7uXbA9eLrJ4mHdPfGi6oKQvTNUE" }
```

| Problem | Status | `code` |
|---|---|---|
| Not logged in | 401 | your current codes |
| `redirect_uri` is not on the allowed list | 400 | `INVALID_REDIRECT` |
| Method isn't `S256`, or the challenge isn't 43 characters of `A-Z a-z 0-9 - _` | 400 | `VALIDATION_ERROR` |
| Too many tries | 429 | `RATE_LIMITED` |

**Rules**

- Compare `redirect_uri` with the allowed list exactly, as a whole string.
- The code is 32 random bytes in base64url, valid for **60 seconds** and usable **once**.
- Store only the SHA-256 hash of the code, with the account, challenge, return address, expiry and used time. This needs a new table, so run the migration before deploying.
- Never log the code.

---

## 3. App login (App API)

### `POST /api/app/auth/exchange`

**Request**

```json
{
  "code": "q3Zk0c1w5V8n2sYt7uXbA9eLrJ4mHdPfGi6oKQvTNUE",
  "code_verifier": "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
}
```

**Reply: 200**

```json
{ "access_token": "eyJhbGciOi...", "refresh_token": "5f0c7f0e-8d1b-4c55-9a53-0f3c1d2b7a11" }
```

- Check that `base64url(sha256(code_verifier))`, without `=`, equals the saved `code_challenge`.
- Check the code and mark it as used in **one** database step, so two requests at once can't both win.
- A wrong, used or expired code, a wrong verifier or a deactivated account: **400** `{ "code": "INVALID_CODE", "error": "This login has expired. Please try again." }`
- Return the tokens in the JSON body only. Set no cookies.

### `POST /api/app/auth/refresh`

**Request**

```json
{ "refresh_token": "5f0c7f0e-8d1b-4c55-9a53-0f3c1d2b7a11" }
```

**Reply: 200**, the same two fields as `exchange`, with a **new** `refresh_token`.

- **Accept the previous refresh token again for 60 seconds after it was replaced**, and reply with a working pair. On weak networks the reply gets lost and the app asks again. Today a reused token ends the whole session, so people would be logged out.
- After those 60 seconds, reuse ends the session as it does today.
- The 60 seconds apply only to a token replaced by a refresh, never to one ended by logout, a password reset or account deletion.
- Token unknown, expired or ended: **401** `{ "code": "SESSION_EXPIRED", "error": "Please log in again." }`

### `POST /api/app/auth/logout`

**Request:** `{ "refresh_token": "..." }`. **Reply: 200** `{ "ok": true }`, also if the token is unknown. End the whole session, including a token issued during the 60 seconds.

### How long the login lasts

**App logins must work until 10 February 2027, 00:00 India time**, even if the app isn't opened for weeks. Two current limits prevent this:

- `maxSessionAge` is 30 days. Someone who logs in on 25 December would be logged out before the fest.
- `REFRESH_TOKEN_TTL` is 7 days by default. Someone who doesn't open the app for a week is logged out.

For app logins only, make the session and each refresh token expire at `APP_SESSION_UNTIL` (part 5). Website logins stay as they are. The access token can stay at 15 minutes.

App and website refresh tokens must not work on each other's refresh route.

---

## 4. Website pages

### Page `/app-connect/`

The app opens it like this (one line, values URL-encoded):

```
https://ignus.iitj-gymkhana.in/app-connect/
  ?redirect_uri=in.ac.iitj.ignus2027%3A%2F%2Fauth
  &code_challenge=E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM
  &code_challenge_method=S256
  &state=Xy3f...43 characters
```

1. **Check the link first.** If a value is missing or `redirect_uri` isn't on the allowed list, show "This link isn't valid. Open the app and try again." **Never redirect to an unknown address**, not even for Cancel.
2. **Not logged in:** show the normal login and sign-up, then come back here.
3. **Profile not complete:** send them to the profile page, then come back here. The app needs their Ignus ID, and ID uploads need a profile.
4. **Logged in:** show their name and email, a **Continue to app** button, **Cancel**, and a "Use another account" link.

| Action | Go to |
|---|---|
| **Continue to app** | Call `app-code`, then `<redirect_uri>?code=<code>&state=<state>` |
| **Cancel** | `<redirect_uri>?error=cancelled&state=<state>` |

- Send `state` back unchanged and URL-encode the values.
- Call `app-code` only after the tap, because the code lasts 60 seconds.
- Use `window.location.assign(...)`, not the site's page router: `in.ac.iitj.ignus2027://` is not a web address.
- Chrome sometimes blocks opening an app. Stay on the page, show an "Open the app" link with the same address, and let them tap Continue again for a new code.
- Keep this page out of search engines and the sitemap, and don't send its address to analytics.

### Coming back after login

These now always end on fixed pages such as `/me/` or `/profile/`. If the person came from the app, they must end on `/app-connect/` with the **same four values**:

- password login
- Google login, both existing and new accounts
- sign-up → email code → profile
- profile completion

A simple way: save the four values in `sessionStorage` on `/app-connect/` for 30 minutes. While they exist, `/me/` and the end of each flow go to `/app-connect/`. Delete them after Continue or Cancel. Don't accept a free "next page" address from the URL.

Someone who resets a password from an email may land in a new tab. That's fine: they start again from the app.

### Vercel proxy

Add `POST /api/accounts/app-code/` to the proxy's allowed routes. Without it the page gets a 404. Nothing else changes there: the App API doesn't use the proxy.

---

## 5. Secrets, settings and allowed lists

### New secrets

| Secret | Used by | How |
|---|---|---|
| `APP_PEOPLE_KEY` | App API | Make it with `openssl rand -hex 32`. Different for staging and production. Refuse to start in the `app` role if it is under 32 characters. Give it only to the app team, through a password manager, **not** in chat or email |

Store it in Secret Manager with your usual staging and production prefixes, and let the service's runtime account read it.

### New settings

| Setting | Service | Value |
|---|---|---|
| `APP_REDIRECT_URIS` | Public API | `in.ac.iitj.ignus2027://auth` |
| `APP_SESSION_UNTIL` | App API | `2027-02-10T00:00:00+05:30` |

The names are suggestions. The values are not.

### All settings of the App API service

| Setting | Value |
|---|---|
| `DEPLOYMENT_ROLE` | `app` |
| `DATABASE_URL`, `JWT_ACCESS_SECRET`, `CLOUDINARY_URL` | Same as the Public API of that environment. Without `CLOUDINARY_URL`, ID uploads fail |
| `APP_PEOPLE_KEY`, `APP_SESSION_UNTIL` | See above |
| `ALLOWED_ORIGINS` | `https://localhost` |
| `ACCESS_TOKEN_TTL` | `15m` |
| `AUTO_MIGRATE`, `SEED_PASSES`, `SEED_EVENTS`, `DOCS_ENABLED` | `false` |
| `EXTERNAL_QUEUE_WORKER` | `true`, so this service doesn't send payment emails. The Public API or your scheduled job keeps doing that |
| `IGNUS_SECRET`, `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`, `GOOGLE_REDIRECT_URL`, `FRONTEND_URL` | Not used here, but the backend doesn't start without them. Use the Public API's values, or stop requiring them for `app` |
| `PROXY_SECRET`, `ERP_API_KEY`, SMTP settings | Leave out |

### Allowed lists

| List | Where | Add |
|---|---|---|
| **Browser origins (CORS)** | App API | `https://localhost` |
| **CORS headers** | App API | `Authorization`, `Content-Type`, `Accept` |
| **CORS methods** | App API | `GET`, `POST`, `PATCH`, `DELETE` |
| **Return addresses** | Public API and the `/app-connect/` page | `in.ac.iitj.ignus2027://auth` |
| **Proxy routes** | Vercel proxy | `POST /api/accounts/app-code/` |
| **Deployment roles** | Backend config | `app` |

- **`https://localhost` is correct in production too.** It is the Android app's own address, not a developer's computer.
- **Staging only:** also allow the origin `http://localhost:5173` and the return address `http://localhost:5173/`, so we can test in a browser.
- **If there is a web version for iPhones**, we'll send its address. It then goes on both the origins and the return addresses list.
- The browser's `OPTIONS` check has no login and matches no route. It must reach the CORS code and not get a 404 first.
- Error replies (401, 429, 5xx) need the CORS headers too. Without them the app thinks it is offline and never refreshes the login.
- **Not needed:** changes in the Google login console, ERP changes, an IP allow list for Server 2, or any staff account for us.

### Access and size (Cloud Run)

- The App API must be reachable from the internet over HTTPS without Google login (`--allow-unauthenticated`), and must not be behind the staff IAP.
- Keep at least 1 instance running from 18 January to 2 February. Server 2 waits only 8 seconds when someone logs in.
- Count its database connections (`DB_MAX_OPEN_CONNS` × instances) in your PostgreSQL limit.

---

## 6. `GET /api/app/people` (App API)

Server 2 copies this list every 3 minutes, so the gates can find everyone and see new passes.

**Request:** `Authorization: Bearer <APP_PEOPLE_KEY>`

**Reply: 200**

```json
{
  "people": [
    {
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
    },
    {
      "email": "ravi@example.com",
      "email_verified": true,
      "first_name": "Ravi",
      "last_name": "",
      "registration_code": "",
      "phone": "",
      "college": "",
      "has_govt_id": false,
      "has_college_id": false,
      "pass": null
    }
  ]
}
```

The second person has an account but no profile: text is `""`, yes/no fields are `false` and `pass` is `null`.

| Field | Same value as in `/api/accounts/me/` |
|---|---|
| `email`, `email_verified`, `first_name`, `last_name` | `user` |
| `registration_code`, `phone`, `college`, `has_govt_id`, `has_college_id` | `profile` |
| `pass.name`, `pass.paid`, `pass.is_gold` | `pass` |

**Rules**

- Wrong or missing key: **401**. Compare the key in constant time. This key must open nothing else, and a person's login must not open this route.
- Send **every active account in one reply**, without pages. If anything fails, send a 5xx and **never a partial list**. Someone missing from two lists in a row is treated as deleted and loses entry.
- Leave out deleted and deactivated accounts.
- Reply within 60 seconds and under 32 MB. Use one or two queries, not one per person.
- No QR images, ID files or ID links.
- No CORS is needed, because browsers never call it. Don't log or cache the reply.

---

## 7. Existing routes: keep these replies as they are

The app already reads these. Please don't rename or remove the fields shown.

### `GET /api/accounts/me/`

The app shows it, and Server 2 uses it to check who is logging in.

```json
{
  "user": {
    "email": "asha@example.com",
    "first_name": "Asha",
    "last_name": "Verma",
    "profile_complete": true,
    "email_verified": true
  },
  "profile": {
    "registration_code": "IG-ASH-3155",
    "phone": "9000000001",
    "college": "Example College",
    "has_govt_id": true,
    "has_college_id": true
  },
  "pass": { "name": "Imperial Gold", "paid": true, "is_gold": true },
  "events": [
    {
      "id": 12,
      "name": "nrityansh",
      "public_name": "Nrityansh",
      "event_type": "Dance",
      "day": "1",
      "start_time": "2027-01-29T18:00:00+05:30",
      "end_time": "2027-01-29T21:00:00+05:30",
      "venue": "Main Stage",
      "team_event": true
    }
  ]
}
```

`profile` and `pass` are `null` if there is none. A bad or expired token gives **401**.

### The others

| Route | Request | Reply |
|---|---|---|
| `PATCH /api/accounts/update-profile/` | `{ "phone_number": "9000000001", "college_name": "Example College" }` | 204, empty |
| `GET /api/accounts/colleges/?q=jodh` | at least 2 letters | `[ { "id": 1, "name": "IIT Jodhpur", "city": "Jodhpur", "state": "Rajasthan" } ]` |
| `POST /api/accounts/user-documents/` | form data: `kind` (`govt_id` or `college_id`) and `file` (JPEG, PNG, WebP or PDF, up to 4 MiB) | `{ "message": "Document uploaded", "kind": "govt_id" }` |
| `DELETE /api/accounts/delete-account/` | no body | 204, empty. App logins end too |
| `GET /health/` | | `{ "status": "ok", "database": "ok" }` |

### `GET /events/schedule/`

A plain list, without login:

```json
[
  {
    "id": 12,
    "name": "nrityansh",
    "public_name": "Nrityansh",
    "event_type": "Dance",
    "day": "1",
    "start_time": "2027-01-29T18:00:00+05:30",
    "end_time": "2027-01-29T21:00:00+05:30",
    "venue": "Main Stage",
    "about": "Group dance competition.",
    "team_event": true,
    "min_team_size": 6,
    "max_team_size": 20,
    "rulebook_url": "https://example.com/rules.pdf"
  }
]
```

- `day` is `"1"` for 29 January, `"2"` for 30 January and `"3"` for 31 January.
- Times are `null` if not decided, otherwise ISO 8601 with a time zone.

---

## 8. Rules for passes and the fest

| Topic | What to do |
|---|---|
| **Pass names** | Each name must contain exactly one of `Imperial`, `Executive`, `Royal` or `Pronite`. Any other name gives **no entry** |
| **Gold or Silver lane** | We read it from `is_gold`, not from the name. Both must agree |
| **Executive passes** | You can start selling them at any time. The app needs no update |
| **IITJ students** | Keep `PRIVILEGED_DOMAINS` **empty**. It gives them a paid Imperial Gold pass, and with it meals meant for paying visitors. Server 2 already gives entry to verified `@iitj.ac.in` accounts |
| **Refunds** | The website keeps the pass after a refund, so tell an app admin, who blocks it |
| **Old check-in** | Don't use `mark-attendance` or the website's own QR on EDM Night (30 January) or Pronite (31 January). Someone could enter twice |
| **Event numbers** | Don't change an event's `id`. "Event moved" notices use it |
| **ID files** | Uploaded IDs are stored by the website, so please delete them after the fest |

---

## 9. Send this to the app team

Once for staging and once for production:

- [ ] Address of the App API, e.g. `https://ignus-app-api-….run.app`
- [ ] Address of the website that has `/app-connect/`
- [ ] `APP_PEOPLE_KEY`, through a password manager

For staging, also a few test accounts: one with a paid **Imperial Gold** pass, one with a paid **Silver** pass, one with an unpaid pass, one without a pass, and one Google account.

## 10. Tests before the rehearsal

**Login**
- [ ] Password login, Google login and a new sign-up all return to the app logged in.
- [ ] Cancel returns to the app with `error=cancelled` and the same `state`.
- [ ] A used code, a code older than 60 seconds and a wrong `code_verifier` each give 400.
- [ ] Two exchanges of one code at the same moment: only one works.
- [ ] An unknown return address is refused by the API **and** by the page.
- [ ] The same refresh token twice within 60 seconds works both times. Ten minutes later it gives 401.
- [ ] After logout, the refresh token gives 401 straight away.
- [ ] A new app login has an end date of 10 February 2027.

**App API**
- [ ] The admin panel, staff, payment and website login routes give 404.
- [ ] From the origin `https://localhost`, the `OPTIONS` check allows `Authorization`, and a 401 reply has CORS headers.
- [ ] A cookie without the `Authorization` header gives 401.
- [ ] 200 logins from one IP address within a minute are not blocked.

**People list**
- [ ] Without the key, with a wrong key and with a person's access token: 401.
- [ ] The number of people equals the number of active accounts.
- [ ] A pass bought now is in the next reply.

**Website**
- [ ] Login, sign-up, payments and the admin panel work exactly as before.
