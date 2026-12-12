#!/usr/bin/env python3
"""Open due trophy and PSNProfiles leaderboard pages in small browser batches."""

from __future__ import annotations

import argparse
import json
import math
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import webbrowser
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any


ROOT = Path(__file__).resolve().parent
DATA_JS = ROOT / "data.js"
COMMUNITY_JSON = ROOT / "community_data.json"
DASHBOARD_URL = "http://127.0.0.1:8765"
PAGE_SIZE = 50
PSNP_CURVE = (
    (0, 6_500_000, 290_300),
    (1_500, 4_900_000, 235_000),
    (6_000, 3_250_000, 165_000),
    (11_310, 2_308_980, 122_260),
    (15_705, 1_875_410, 101_217),
    (30_000, 1_120_000, 61_000),
    (60_000, 560_000, 31_000),
    (150_000, 190_000, 10_500),
    (300_000, 52_000, 2_900),
    (600_000, 10_500, 600),
    (1_200_000, 950, 55),
    (2_500_000, 1, 1),
)


@dataclass(frozen=True)
class RefreshJob:
    kind: str
    key: str
    label: str
    url: str
    updated_utc: str


def load_data_js(path: Path = DATA_JS) -> dict[str, Any]:
    try:
        raw = path.read_text(encoding="utf-8")
    except OSError as exc:
        raise RuntimeError(f"Kann {path.name} nicht lesen: {exc}") from exc

    prefix = "window.TROPHY_DATA ="
    if not raw.startswith(prefix):
        raise RuntimeError(f"{path.name} enthält kein window.TROPHY_DATA-Objekt.")

    json_text = raw[len(prefix):].lstrip()
    try:
        data, end = json.JSONDecoder().raw_decode(json_text)
    except json.JSONDecodeError as exc:
        raise RuntimeError(f"Ungültiges JSON in {path.name}: {exc}") from exc
    if json_text[end:].strip() != ";":
        raise RuntimeError(f"Unerwarteter Inhalt hinter dem JSON-Objekt in {path.name}.")
    if not isinstance(data, dict) or not isinstance(data.get("profile"), dict):
        raise RuntimeError(f"{path.name} enthält kein gültiges Profil.")
    return data


def load_community(path: Path = COMMUNITY_JSON) -> dict[str, Any]:
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except OSError as exc:
        raise RuntimeError(f"Kann {path.name} nicht lesen: {exc}") from exc
    except json.JSONDecodeError as exc:
        raise RuntimeError(f"Ungültiges JSON in {path.name}: {exc}") from exc
    if not isinstance(data, dict):
        raise RuntimeError(f"{path.name} muss ein JSON-Objekt enthalten.")
    return data


def parse_utc(value: Any) -> datetime | None:
    if not isinstance(value, str) or not value.strip():
        return None
    try:
        parsed = datetime.fromisoformat(value.strip().replace("Z", "+00:00"))
    except ValueError:
        return None
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=timezone.utc)
    return parsed.astimezone(timezone.utc)


def _is_due(updated_utc: Any, now: datetime, min_age_days: int) -> bool:
    updated = parse_utc(updated_utc)
    return updated is None or now - updated >= timedelta(days=min_age_days)


def _estimated_rank(points: int, mode: str) -> int:
    if points <= 0:
        return 6_500_000 if mode == "world" else 290_300
    rank = 1
    column = 1 if mode == "world" else 2
    for left, right in zip(PSNP_CURVE, PSNP_CURVE[1:]):
        p1, r1 = left[0], left[column]
        p2, r2 = right[0], right[column]
        if p1 <= points <= p2:
            fraction = (points - p1) / (p2 - p1)
            rank = round(r1 + fraction * (r2 - r1))
            break
    else:
        if points < PSNP_CURVE[0][0]:
            rank = PSNP_CURVE[0][column]
        elif points > PSNP_CURVE[-1][0]:
            rank = 1
    return max(1, rank)


def _leaderboard_url(mode: str, country: str, snapshot: dict[str, Any], points: int) -> str:
    field = "countryRank" if mode == "de" else "worldRank"
    rank_value = snapshot.get(field)
    try:
        rank = int(rank_value)
    except (TypeError, ValueError):
        rank = 0

    if rank > 0:
        try:
            old_points = int(snapshot.get("points") or points)
        except (TypeError, ValueError):
            old_points = points
        rank += _estimated_rank(points, mode) - _estimated_rank(old_points, mode)
    else:
        rank = _estimated_rank(points, mode)

    page = max(1, math.ceil(max(1, rank) / PAGE_SIZE))
    if mode == "de":
        return f"https://psnprofiles.com/leaderboard/all/{urllib.parse.quote(country.lower())}?page={page}"
    return f"https://psnprofiles.com/leaderboard/all?page={page}"


def _safe_source_url(value: Any) -> bool:
    if not isinstance(value, str):
        return False
    parsed = urllib.parse.urlparse(value)
    host = (parsed.hostname or "").lower()
    return (
        parsed.scheme == "https"
        and parsed.username is None
        and parsed.password is None
        and host in {"psnprofiles.com", "www.psnprofiles.com", "steamhunters.com", "www.steamhunters.com"}
    )


def _trophy_labels(data: dict[str, Any]) -> dict[str, str]:
    labels: dict[str, str] = {}
    games = data.get("games", [])
    if not isinstance(games, list):
        return labels
    for game in games:
        if not isinstance(game, dict):
            continue
        game_id = str(game.get("id") or "")
        trophies = game.get("trophies", [])
        if not game_id or not isinstance(trophies, list):
            continue
        for trophy in trophies:
            if not isinstance(trophy, dict):
                continue
            api_name = str(trophy.get("apiName") or "")
            if api_name:
                labels[f"{game_id}::{api_name}"] = (
                    f"{game.get('name', 'Spiel')} - {trophy.get('name', api_name)}"
                )
    return labels


def build_jobs(
    data: dict[str, Any],
    community: dict[str, Any],
    min_age_days: int = 0,
    now: datetime | None = None,
) -> tuple[list[RefreshJob], int]:
    if min_age_days < 0:
        raise ValueError("min_age_days darf nicht negativ sein.")
    now = now or datetime.now(timezone.utc)
    profile = data["profile"]
    try:
        points = int(profile.get("points") or 0)
    except (TypeError, ValueError) as exc:
        raise ValueError("Profilpunkte in data.js sind ungültig.") from exc
    country = str(profile.get("country") or "DE").strip()
    if len(country) != 2 or not country.isalpha():
        raise ValueError("Das Länderkürzel im Profil muss aus zwei Buchstaben bestehen.")

    ranks = community.get("ranks", {})
    if not isinstance(ranks, dict):
        ranks = {}
    latest = ranks.get("latest", {})
    if not isinstance(latest, dict):
        latest = {}

    jobs: list[RefreshJob] = []
    for mode in ("de", "world"):
        snapshot = latest.get(mode)
        if not isinstance(snapshot, dict):
            snapshot = {}
        updated = str(snapshot.get("savedUtc") or "")
        if _is_due(updated, now, min_age_days):
            title = f"PSNProfiles {country.upper()}-Rang" if mode == "de" else "PSNProfiles Welt-Rang"
            jobs.append(RefreshJob(
                kind="rank",
                key=mode,
                label=title,
                url=_leaderboard_url(mode, country, snapshot, points),
                updated_utc=updated,
            ))

    psnp = community.get("psnp", {})
    trophies = psnp.get("trophies", {}) if isinstance(psnp, dict) else {}
    if not isinstance(trophies, dict):
        trophies = {}
    labels = _trophy_labels(data)
    skipped = 0
    for key, snapshot in trophies.items():
        if not isinstance(snapshot, dict):
            skipped += 1
            continue
        url = snapshot.get("sourceUrl")
        if not url or not _safe_source_url(url):
            skipped += 1
            continue
        updated = str(snapshot.get("importedUtc") or snapshot.get("savedUtc") or "")
        if not _is_due(updated, now, min_age_days):
            continue
        source = str(snapshot.get("source") or "psnprofiles").lower()
        source_label = "SteamHunters" if source == "steamhunters" else "PSNProfiles"
        jobs.append(RefreshJob(
            kind="trophy",
            key=str(key),
            label=f"{labels.get(str(key), str(key))} ({source_label})",
            url=str(url),
            updated_utc=updated,
        ))

    jobs.sort(key=lambda job: parse_utc(job.updated_utc) or datetime.min.replace(tzinfo=timezone.utc))
    return jobs, skipped


def _job_updated_utc(community: dict[str, Any], job: RefreshJob) -> str:
    if job.kind == "rank":
        ranks = community.get("ranks", {})
        latest = ranks.get("latest", {}) if isinstance(ranks, dict) else {}
        snapshot = latest.get(job.key, {}) if isinstance(latest, dict) else {}
    else:
        psnp = community.get("psnp", {})
        trophies = psnp.get("trophies", {}) if isinstance(psnp, dict) else {}
        snapshot = trophies.get(job.key, {}) if isinstance(trophies, dict) else {}
    if not isinstance(snapshot, dict):
        return ""
    return str(snapshot.get("savedUtc" if job.kind == "rank" else "importedUtc") or "")


def _check_dashboard(community: dict[str, Any]) -> None:
    request = urllib.request.Request(f"{DASHBOARD_URL}/api/community", headers={"Accept": "application/json"})
    try:
        with urllib.request.urlopen(request, timeout=3) as response:
            remote = json.loads(response.read().decode("utf-8"))
    except (OSError, urllib.error.URLError, json.JSONDecodeError) as exc:
        raise RuntimeError(
            "Lokales Dashboard nicht erreichbar. Bitte zuerst open_dashboard.bat starten."
        ) from exc
    if remote != community:
        raise RuntimeError(
            "Das Dashboard auf Port 8765 verwendet andere community_data.json-Daten. "
            "Bitte das Dashboard aus diesem TrophyDashboard-Ordner starten."
        )


def _wait_for_update(job: RefreshJob, timeout_seconds: int) -> bool:
    deadline = time.monotonic() + timeout_seconds
    while time.monotonic() < deadline:
        try:
            current = json.loads(COMMUNITY_JSON.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError):
            time.sleep(1)
            continue
        if not isinstance(current, dict):
            time.sleep(1)
            continue
        updated = _job_updated_utc(current, job)
        if updated and updated != job.updated_utc:
            return True
        time.sleep(1)
    return False


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Öffnet fällige Ranglisten-Seiten nacheinander und übernimmt sie per Dashboard-Bookmarklet."
    )
    parser.add_argument("--limit", type=int, default=3, help="Maximale Seiten pro Lauf (Standard: 3).")
    parser.add_argument(
        "--min-age-days",
        type=int,
        default=0,
        help="Nur Stände aktualisieren, die mindestens so alt sind (Standard: 0).",
    )
    parser.add_argument("--timeout", type=int, default=180, help="Wartezeit je Seite in Sekunden (Standard: 180).")
    parser.add_argument("--dry-run", action="store_true", help="Nur fällige Seiten auflisten, nichts öffnen.")
    args = parser.parse_args(argv)
    if args.limit < 1:
        parser.error("--limit muss mindestens 1 sein.")
    if args.min_age_days < 0:
        parser.error("--min-age-days darf nicht negativ sein.")
    if args.timeout < 1:
        parser.error("--timeout muss mindestens 1 Sekunde sein.")
    return args


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    try:
        data = load_data_js()
        community = load_community()
        jobs, skipped = build_jobs(data, community, args.min_age_days)
    except (RuntimeError, ValueError) as exc:
        print(f"Fehler: {exc}", file=sys.stderr)
        return 1

    selected = jobs[:args.limit]
    if not selected:
        print("Keine passenden Ranglisten-Seiten gefunden.")
        if skipped:
            print(f"{skipped} Einträge ohne gültige, gespeicherte Quell-URL übersprungen.")
        return 0

    print(f"{len(selected)} von {len(jobs)} Seiten in diesem Batch:")
    for index, job in enumerate(selected, start=1):
        print(f"  {index}. {job.label}")
        print(f"     {job.url}")
    if skipped:
        print(f"{skipped} Einträge ohne gültige, gespeicherte Quell-URL übersprungen.")
    if args.dry_run:
        return 0

    try:
        _check_dashboard(community)
    except RuntimeError as exc:
        print(f"Fehler: {exc}", file=sys.stderr)
        return 1

    print(
        "\nDashboard und Bookmarklet müssen bereit sein. Öffne jede Seite, "
        "klicke dort „Ans Dashboard senden“ und bestätige anschließend hier mit Enter."
    )
    completed = 0
    for index, job in enumerate(selected, start=1):
        print(f"\n[{index}/{len(selected)}] {job.label}")
        if not webbrowser.open_new_tab(job.url):
            print("Fehler: Der Standardbrowser konnte die Seite nicht öffnen.", file=sys.stderr)
            return 1
        try:
            answer = input("Nach erfolgreichem Senden Enter drücken; s = überspringen: ").strip().lower()
        except EOFError:
            print("Eingabe beendet; Batch angehalten.", file=sys.stderr)
            return 1
        if answer == "s":
            print("Seite übersprungen.")
            continue
        if not _wait_for_update(job, args.timeout):
            print(
                f"Fehler: Für „{job.label}“ wurde innerhalb von {args.timeout} Sekunden "
                "keine Speicherung erkannt. Batch angehalten; nichts wurde als erfolgreich markiert.",
                file=sys.stderr,
            )
            return 1
        completed += 1
        print("Im Dashboard gespeichert.")

    print(f"\nBatch beendet: {completed} Seite(n) übernommen.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
