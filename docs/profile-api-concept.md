# Hosted profile API for PSNProfiles and SteamHunters

Deploy a JSON API that serves public PSNProfiles and SteamHunters data from a persistent, visible Chromium session over CDP. Profile summaries read open tabs; page routes actively navigate in the same session and use source-specific parsers.

The API is a standalone Go service with its own HTTPS base URL, deployment and secrets. It runs independently of the local Python server, Playnite and the GitHub Pages export. The dashboard can call it as a client. The [profile API README](../services/profile-api/README.md) documents the current deployment and access status.

## API contract for the dashboard integration

All data routes require a bearer token over HTTPS. The profile summary routes validate IDs and build source URLs from fixed templates. Steam IDs remain strings throughout so JavaScript can preserve all 64 bits. The page routes accept only supported PSNProfiles or SteamHunters page URLs.

| Route | Data returned |
| --- | --- |
| `GET /v1/psnprofiles/profiles/{onlineId}` | Public display name, trophy level, counts by tier and ranks where displayed. |
| `GET /v1/steamhunters/profiles/{steamId64}` | Public display name, achievement and completed-game counts, and rank where displayed. |
| `GET /api/inbox?url=<page>` | Raw `url`, `title`, `text` and `html` from a supported trophy, game, guide or leaderboard page for the dashboard's existing import parser. |
| `GET /api/trophy?url=<page>` | PSNProfiles or SteamHunters rarity and up to 50 first/latest achievers, including timestamps and profile links. PSNProfiles also includes its game page URL and game stats. |
| `GET /api/game?url=<psnp-game-page>` | PSNProfiles guide URL and game completion statistics. |
| `GET /api/leaderboard?mode=de\|world&country=de&points=...&platinum=...&gold=...&silver=...&bronze=...` | Finds the matching country or world placement and up to five leaderboard neighbors above and below. |
| `GET /healthz` | Liveness. This route makes no upstream requests. |

The profile routes wrap their data with `sourceUrl`, `fetchedAt` and freshness (`fresh` or `stale`). The page routes return `importedUtc` with their result. An observed zero is `0`. A field the source hides or omits is `null`; an observed empty list is `[]`. Ranks and rarity are reported as published by the source.

Ranks and counts are integers, percentages are numbers from 0 to 100, and timestamps with a known time zone are normalized to UTC.

Example `200` response for a PSNProfiles lookup with illustrative data:

```json
{
  "source": "psnprofiles",
  "sourceUrl": "https://psnprofiles.com/ExamplePlayer",
  "fetchedAt": "2026-12-12T10:30:00Z",
  "freshness": "fresh",
  "data": {
    "onlineId": "ExamplePlayer",
    "displayName": "ExamplePlayer",
    "trophyLevel": 221,
    "trophyCounts": { "platinum": 12, "gold": 76, "silver": 190, "bronze": 680 },
    "ranks": { "world": 78210, "country": null, "countryCode": null },
    "recentGames": []
  }
}
```

Errors use `{ "error": { "code": "…", "message": "…" } }`. The API returns `403 PROFILE_PRIVATE` or `404 NOT_FOUND` when visible page content confirms the condition. If no cached snapshot is available, a missing or unready profile tab returns `409`.

## Browser and parsing

1. Use a persistent interactive Chromium container on the API host or another LAN machine. Page routes actively navigate a new tab in that browser profile, so its session cookies apply. The authenticated viewer lets the user complete any site verification.
2. Read the rendered page over CDP only when an authenticated request needs a new snapshot. Reuse a page snapshot younger than the configured cache age, which defaults to 60 seconds. Retry transient 5xx refresh failures once; if the refresh still fails, return the source error and discard the expired snapshot instead of presenting stale content as current. Successful reads close their temporary tab; a challenge tab stays open for user action and is reused on retry.
3. Serialize upstream navigation and wait 2.5 seconds between uncached page loads by default. Leaderboard lookup reads pages in a binary search. Extract structured page data with source-specific parsers and return `null` for individual fields that cannot be read.

## Hosting

- The current deployment uses one Fly.io container for the Go API, visible Chromium, noVNC and its HTTPS front end. Keep the CDP port private, set `PROFILE_API_TOKEN` as a server-side secret and persist the SQLite database on the attached volume. See [deployment and access](../services/profile-api/README.md#flyio-single-container-deployment).
- Cache successful profile imports by source and profile ID, and page results by canonical URL. Reuse page results only during the configured fresh-cache window; after one transient retry, return source errors when an expired page cannot be refreshed. Keep browser CDP private and test connectivity between the browser host and API host before enabling either source.

## Dashboard integration and rollout

The local dashboard now has a **Fly Chromium-Sync** panel in its Updates tab. It loads saved trophy URLs from `community_data.json`, requests their rendered pages through `/api/inbox`, and passes them through the existing trophy parser. It reads stored PSNProfiles game pages through `/api/game` and stores guide links and game statistics under `psnp.gameInfo`. The leaderboard controls call `/api/leaderboard` for country and world placement.

The user enters the bearer token from the ignored local `.env.fly` file. The dashboard stores it in the local browser's `localStorage`, never in `community_data.json`; API calls send it in the `Authorization` header. Refreshes start only on a user click. The Fly service applies its lazy 60-second cache and waits 2.5 seconds between uncached Chromium navigations. GitHub Pages remains read-only and does not receive the API token.
