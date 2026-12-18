# Trophy Profile API

Standalone Go service that reads PSNProfiles and SteamHunters pages through a persistent visible Chromium session over the Chrome DevTools Protocol (CDP), caches snapshots in SQLite, and exposes authenticated HTTP routes for TrophyDashboard.

## Routes

| Method & Route | Description |
| --- | --- |
| `GET /healthz` | Liveness and autostop/autostart status. |
| `GET /v1/psnprofiles/profiles/{onlineId}` | Profile summary (display name, level, trophy counts, ranks) from open tabs. |
| `GET /v1/steamhunters/profiles/{steamId64}` | Profile summary (display name, achievements, completed games, rank) from open tabs. |
| `GET /api/inbox?url=<source-page>` | Raw page payload (`url`, `title`, `text`, `html`) for the dashboard import parser. |
| `GET /api/trophy?url=<trophy-page>` | Parsed PSNProfiles or SteamHunters achievers, rarity, and game stats (up to 50 first/latest achievers). |
| `GET /api/game?url=<psnp-game-page>` | PSNProfiles guide URL and game completion statistics. |
| `GET /api/leaderboard?mode=de&country=de&points=...&platinum=...&gold=...&silver=...&bronze=...&hintPage=...` | Country or world rank lookup with nearby leaderboard neighbors (`hintPage` optional for galloping search). |
| `POST /browser/session` | Exchanges the API token in the request body for a 30-minute `HttpOnly` session cookie for `/browser/` (noVNC). |

All data routes require `Authorization: Bearer <PROFILE_API_TOKEN>`. Responses use a lazy SQLite cache (`PROFILE_CACHE_SECONDS`, default `60`). Uncached live navigations are serialized and spaced by `PAGE_NAVIGATION_DELAY_MS` (default `2500` ms). Failed 5xx page refreshes are retried once; if a site challenge appears, the API returns `409 CHALLENGE_REQUIRED` and keeps that tab open so you can verify manually via `/browser/` and retry.

## Dashboard Integration

1. Start the local dashboard (`open_dashboard.bat`) and open **Updates → Fly Chromium-Sync**.
2. Enter your deployed API URL and `PROFILE_API_TOKEN` (stored only in your browser's `localStorage`).
3. Use **Alles abrufen**, **Trophäen abrufen**, **Spielseiten abrufen**, or **Leaderboard abrufen** to refresh saved pages, or **Chromium öffnen** to open the remote noVNC session when manual verification is needed.

## Fly.io Single-Container Deployment

`Dockerfile.fly` packages the Go API, visible Chromium, Xvfb, noVNC, and an authenticated HTTPS front end into a single Fly Machine with a persistent `/data` volume (`auto_stop_machines = 'stop'`, `auto_start_machines = true`, `min_machines_running = 0`).

1. Install `flyctl`, sign in, and initialize your app from `services/profile-api/fly.toml` (update `app` to a unique name if needed):

   ```sh
   fly auth login
   cd services/profile-api
   fly launch --no-deploy
   ```

2. Generate and set the API token once (keep `.env.fly` local and out of Git):

   ```sh
   if [ ! -f .env.fly ]; then
     (umask 077; printf 'PROFILE_API_TOKEN=%s\n' "$(openssl rand -hex 32)" > .env.fly)
   fi
   . ./.env.fly
   fly secrets set PROFILE_API_TOKEN="$PROFILE_API_TOKEN"
   unset PROFILE_API_TOKEN
   ```

3. Deploy and verify:

   ```sh
   fly deploy
   fly status
   curl -fsS https://<your-app>.fly.dev/healthz
   ```

Optional environment variables:
- `PROFILE_CACHE_SECONDS`: SQLite cache TTL in seconds (default `60`).
- `PAGE_NAVIGATION_DELAY_MS`: Delay between live page navigations in ms (`1000`–`30000`, default `2500`).
- `ASSISTED_PSN_ONLINE_ID` / `ASSISTED_STEAM_ID64`: Optional default profiles for profile summary routes.

## Local Build & Assisted Chromium

You can also run the API locally with Docker Compose (`compose.assisted.yaml` for a separate Chromium CDP host) or build the Go binary directly (Go 1.24+):

```sh
go build -o /tmp/profile-api .
```
