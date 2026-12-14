# Trophy profile API

This standalone Go service reads PSNProfiles and SteamHunters data through a persistent visible Chromium session over the Chrome DevTools Protocol (CDP). The profile summary routes read already-open tabs; the page routes navigate to a requested page in that same browser profile. It stores snapshots in SQLite and exposes authenticated HTTP routes. The dashboard and Playnite can remain offline.

| GET route | Response |
| --- | --- |
| `/healthz` | Liveness and Fly's idle autostop/autostart policy. |
| `/v1/psnprofiles/profiles/{onlineId}` | Display name, trophy level, trophy counts and ranks when present. |
| `/v1/steamhunters/profiles/{steamId64}` | Display name, achievement count, completed-game count and rank when present. |
| `/api/inbox?url=<source-page>` | Raw page object (`url`, `title`, `text`, `html`) for the dashboard's existing import parser. |
| `/api/trophy?url=<trophy-page>` | Parsed PSNProfiles or SteamHunters achievers and rarity data; PSNProfiles includes its game page URL and game stats. Up to 50 first/latest achievers are retained. |
| `/api/game?url=<psnp-game-page>` | PSNProfiles guide URL and game completion statistics. |
| `/api/leaderboard?mode=de&country=de&points=...&platinum=...&gold=...&silver=...&bronze=...` | Nearby country or world placement and up to five neighbors on each side. |
| `POST /browser/session` | Exchanges the saved API token in the request body for a signed, 30-minute browser-session cookie, then opens noVNC. |

All data routes require `Authorization: Bearer <PROFILE_API_TOKEN>`. Responses use the lazy SQLite cache (`PROFILE_CACHE_SECONDS`, 60 seconds by default); an expired request navigates the requested URL in the persistent Chromium profile over CDP. Fresh cache hits can return while another page is loading. Live source navigations are serialized and spaced by 2.5 seconds by default (`PAGE_NAVIGATION_DELAY_MS`, configurable from 1,000 to 30,000 ms), since they share one Chromium session. A transient 5xx refresh failure is retried once, except for `SOURCE_TIMEOUT`: a page that did not become ready within 35 seconds is returned immediately instead of waiting through a second full timeout. If refresh still fails, the API returns the source error and removes the expired page snapshot instead of serving stale content. Successful page tabs are closed after extraction. If Cloudflare or another site verification appears, the API returns `409 CHALLENGE_REQUIRED` and leaves that tab open so you can complete verification in the browser, then retry. Leaderboard lookup binary-searches the site's pages, so the first uncached request can take several seconds.

When leaderboard rows cannot be parsed, diagnostics log only the mode and aggregate page and match counts, never the page URL, title, or content.

Temporary API page tabs use CDP `Network.setBlockedURLs` to skip common image, font, audio, and video URL patterns. Scripts, stylesheets, XHR/fetch requests, and cookies remain available. The service closes temporary tabs after success, timeout, or navigation errors. If a verification page is detected, it clears the filter and reloads the page with all resources enabled. That single verification tab stays open for manual completion; while it remains unresolved, requests for other pages reuse no additional tabs. Once the challenge is completed (or the tab is closed), normal page requests continue. This filter does not change the persistent browser profile or manually opened tabs.

Example requests:

```sh
base=https://trophydashboard-marinator86-profile-api.fly.dev
. ./.env.fly
curl -fsS -H "Authorization: Bearer ${PROFILE_API_TOKEN}" --get --data-urlencode \
  'url=https://psnprofiles.com/trophy/41814-007-first-light/2-icebreaker' "$base/api/trophy"
curl -fsS -H "Authorization: Bearer ${PROFILE_API_TOKEN}" --get --data-urlencode \
  'url=https://psnprofiles.com/trophies/41814-007-first-light' "$base/api/game"
curl -fsS -H "Authorization: Bearer ${PROFILE_API_TOKEN}" \
  "$base/api/leaderboard?mode=de&country=de&points=15720&platinum=8&gold=45&silver=120&bronze=410"
unset PROFILE_API_TOKEN
```

`/api/inbox` returns the exact raw page fields consumed by the existing TrophyDashboard import parser. Its first/latest achiever lists now preserve up to 50 rows so the dashboard can calculate saved unlock ranks against the full captured range.

## Dashboard integration

Open the dashboard with `open_dashboard.bat`, then use **Updates → Fly Chromium-Sync**. Copy `PROFILE_API_TOKEN` from `services/profile-api/.env.fly` into the token field and save it. The dashboard keeps the token in that browser's local storage; it is not written to `community_data.json`. The default API URL already points to this Fly app.

**Fetch saved pages** requests known trophy pages through `/api/inbox` and PSNProfiles game pages through `/api/game`. The existing dashboard parser imports trophy data, while guide links and game statistics are stored under `psnp.gameInfo` in `community_data.json`. **Fetch country and world ranks** uses `/api/leaderboard` and stores nearby players and rank snapshots. Refreshes start only on a user click; the lazy cache defaults to 60 seconds and uncached Chromium navigations are spaced by 2.5 seconds.

Use **Chromium öffnen** to open noVNC from the dashboard. The button exchanges the API token already saved there for a signed, `HttpOnly`, `Secure`, 30-minute cookie scoped to `/browser/`; the token is sent in an HTTPS POST body and never appears in the URL. No separate browser username or password is needed. If the service asks for site verification, complete it in the visible browser, then retry the dashboard refresh. Data API calls still send the token in the `Authorization` header; the browser-session cookie grants access only to noVNC resources and its WebSocket.

## Fly.io single-container deployment

`Dockerfile.fly` puts the API, visible Chromium, Xvfb desktop, noVNC viewer and the authenticated HTTPS front end into one Fly Machine. Chromium's profile and the SQLite database share a persistent Fly Volume under `/data`. CDP, VNC and the websockify port stay bound to loopback. The API and short-lived-session-protected browser viewer are exposed through the HTTPS front end.

The repository's `.codex/config.toml` registers Fly's remote MCP server for this project. After trusting the project, restart Codex and authenticate to Fly from **Settings → MCP servers**. This connection can inspect and manage authorized Fly resources. Fly's MCP toolset currently does not create applications or deploy images, so use `flyctl` for those steps.

Fly.io's current Free plan gives a new account without a card a **one-time $1 usage credit for seven days**. While using that credit, Fly forcibly stops each Machine after five minutes of continuous runtime, even if it is busy. With a card, the personal Free plan includes $5 of usage each month; if usage exceeds that allowance, Fly says the organization moves to Pay As You Go and bills that month's usage at standard rates from the first cent. With idle autostop enabled, the Machine may have a cold start after a quiet period.

The configured Machine uses **four shared CPUs and 3 GB RAM** (`shared-cpu-4x`). Fly bills compute by the second while it runs; the monthly total depends on region and active time. The one-gigabyte volume costs **$0.15/month**, with snapshots and bandwidth billed separately. Idle autostop reduces compute charges while the Machine is stopped, but volume storage remains billable. Check [Fly's Free plan](https://fly.io/docs/about/free-trial/) and [current pricing](https://fly.io/pricing/) before leaving it deployed.

## Fly idle autostop and autostart

The HTTP service sets `auto_stop_machines = 'stop'`, `auto_start_machines = true`, and `min_machines_running = 0`. Fly Proxy stops the Machine when it has no incoming traffic and starts it again for a new request. `/healthz` reports this policy, and **Updates → Fly Chromium-Sync** displays it.

Fly Proxy checks for excess capacity every few minutes. Expect about 5–10 minutes after the last request; it does not expose a setting for an exact 10-minute idle timer. See [Fly Proxy autostop/autostart](https://docs.fly.io/reference/fly-proxy-autostop-autostart). This API does not refresh trophy data in the background: the dashboard fetches it after a user click, and the 60-second cache only determines whether a request needs a live page read.

1. Install the Fly CLI and sign in. From this directory, create the app from `fly.toml` without deploying:

   ```sh
   fly auth login
   cd services/profile-api
   fly launch --no-deploy
   ```

   If the app name in `fly.toml` is already taken, choose a unique name and update `app` in the file.

2. Create local access secrets once. `.env.fly` is ignored by Git; keep it on a trusted device so you can retrieve the API token later.

   ```sh
   if [ ! -f .env.fly ]; then
     (umask 077; printf 'PROFILE_API_TOKEN=%s\n' "$(openssl rand -hex 32)" > .env.fly)
   fi
   . ./.env.fly
   fly secrets set PROFILE_API_TOKEN="$PROFILE_API_TOKEN"
   unset PROFILE_API_TOKEN
   ```

3. Deploy from `services/profile-api`. Fly builds the single image remotely and creates the volume from the `[mounts]` entry.

   ```sh
   fly deploy
   fly status
   curl -fsS https://trophydashboard-marinator86-profile-api.fly.dev/healthz
   ```

4. Open TrophyDashboard and choose **Updates → Fly Chromium-Sync → Chromium öffnen**. The dashboard uses its saved API token to open a 30-minute noVNC session; direct navigation to `/browser/` requires that session cookie. Complete any site verification there. Profile summary routes read the open profile tabs; page routes navigate their requested URL in the same session. CDP is not public.

5. Call the profile routes using the token from `.env.fly`:

   ```sh
   base=https://trophydashboard-marinator86-profile-api.fly.dev
   . ./.env.fly
   curl -fsS -H "Authorization: Bearer ${PROFILE_API_TOKEN}" \
     "$base/v1/psnprofiles/profiles/The_X_Detective"
   curl -fsS -H "Authorization: Bearer ${PROFILE_API_TOKEN}" \
     "$base/v1/steamhunters/profiles/76561197982003783"
   unset PROFILE_API_TOKEN
   ```

Set `PROFILE_CACHE_SECONDS` to change the lazy cache age. `ASSISTED_PSN_ONLINE_ID` and `ASSISTED_STEAM_ID64` are optional; they add those configured profiles to the import status page. Profile summary requests can open a configured profile tab. If a profile route returns `409` because a tab is still loading, retry it. If a page route returns `409 CHALLENGE_REQUIRED`, complete verification in Chromium and retry the same URL; the page route reuses that pending tab.

## Local API and remote Chromium

The regular `Dockerfile` and Compose setup remain available for local or LAN use. The API container can connect to a separately managed visible browser over private CDP:

```dotenv
ASSISTED_CDP_HOST=raspi.home.arpa
ASSISTED_CDP_PORT=9222
ASSISTED_BROWSER_URL=http://raspi.home.arpa:5800/
```

Keep CDP on a trusted private network. The assisted Chromium Compose overlay is documented in [`compose.assisted.yaml`](compose.assisted.yaml). The deleted Codespaces test URL is no longer active.

Build the API locally with Go 1.24 or newer:

```sh
go build -o /tmp/profile-api .
```
