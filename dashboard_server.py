"""
Lightweight local HTTP helper for the Playnite Trophy Dashboard.
Serves index.html + local Playnite images on 127.0.0.1 and saves
PSNProfiles/SteamHunters snapshots & leaderboard history into the Playnite folder
(community_data.json + community_data.js).
"""

import argparse
import io
import json
import mimetypes
import os
import re
import shutil
import socket
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
import webbrowser
import zipfile
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, unquote, urlparse

from export_dashboard import image_extension, normalize_trophy_name_key, resolve_playnite_dir


OUT_DIR = Path(__file__).resolve().parent


def resolve_litedb_dll(playnite_dir: Path) -> Path:
    env_dll = os.environ.get("PLAYNITE_LITEDB_DLL", "").strip()
    if env_dll:
        return Path(env_dll).resolve()
    portable_dll = playnite_dir / "LiteDB.dll"
    if portable_dll.is_file():
        return portable_dll.resolve()
    local_app = os.environ.get("LOCALAPPDATA", "").strip()
    base = Path(local_app) if local_app else (Path.home() / "AppData" / "Local")
    return (base / "Playnite" / "LiteDB.dll").resolve()


PLAYNITE_DIR = resolve_playnite_dir()
PA_EXTENSION_ID = os.environ.get("PLAYNITE_ACHIEVEMENTS_ID", "e6aad2c9-6e06-4d8d-ac55-ac3b252b5f7b").strip()
ACH_DB_PATH = PLAYNITE_DIR / "ExtensionsData" / PA_EXTENSION_ID / "achievement_cache.db"
CONFIG_JSON = OUT_DIR / "config.json"
DATA_JS = OUT_DIR / "data.js"
COMMUNITY_JSON = OUT_DIR / "community_data.json"
COMMUNITY_JS = OUT_DIR / "community_data.js"
BACKUP_DIR = OUT_DIR / "backups"
PLAYTIME_CACHE_JSON = OUT_DIR / "playtime_cache.json"
PLAYNITE_GAMES_DB = PLAYNITE_DIR / "library" / "games.db"
LITEDB_DLL = resolve_litedb_dll(PLAYNITE_DIR)
PLAYTIME_SYNC_LOCK = threading.Lock()
MAX_BACKUPS = 30
DEFAULT_PORT = 8765
DEFAULT_BYE_DELAY = 8.0
DEFAULT_TAB_TIMEOUT = 150.0
DEFAULT_IDLE_TIMEOUT = 900.0
MAX_BODY_BYTES = 20 * 1024 * 1024

STATE_LOCK = threading.Lock()
ACTIVE_TABS = {}
SHUTDOWN_DEADLINE = None
LAST_ACTIVITY = time.monotonic()

INBOX_LOCK = threading.Lock()
INBOX_QUEUE = []
MAX_INBOX_ITEMS = 20
ALLOWED_INBOX_ORIGINS = {
    "https://psnprofiles.com",
    "https://www.psnprofiles.com",
    "https://steamhunters.com",
    "https://www.steamhunters.com",
}
ALLOWED_INBOX_HOSTS = {
    "psnprofiles.com",
    "www.psnprofiles.com",
    "steamhunters.com",
    "www.steamhunters.com",
}


def mark_activity() -> None:
    global LAST_ACTIVITY
    with STATE_LOCK:
        LAST_ACTIVITY = time.monotonic()


def tab_ping(tab_id: str) -> None:
    global SHUTDOWN_DEADLINE, LAST_ACTIVITY
    now = time.monotonic()
    with STATE_LOCK:
        ACTIVE_TABS[tab_id or "default"] = now
        SHUTDOWN_DEADLINE = None
        LAST_ACTIVITY = now


def tab_bye(tab_id: str, bye_delay: float) -> None:
    global SHUTDOWN_DEADLINE, LAST_ACTIVITY
    now = time.monotonic()
    with STATE_LOCK:
        ACTIVE_TABS.pop(tab_id or "default", None)
        LAST_ACTIVITY = now
        if not ACTIVE_TABS and SHUTDOWN_DEADLINE is None:
            SHUTDOWN_DEADLINE = now + max(1.0, float(bye_delay))


def watchdog_loop(server, stop_event: threading.Event) -> None:
    global SHUTDOWN_DEADLINE
    while not stop_event.wait(0.5):
        should_stop = False
        now = time.monotonic()
        with STATE_LOCK:
            stale = [k for k, ts in ACTIVE_TABS.items() if (now - ts) > server.tab_timeout]
            for k in stale:
                ACTIVE_TABS.pop(k, None)
            if stale and not ACTIVE_TABS and SHUTDOWN_DEADLINE is None:
                SHUTDOWN_DEADLINE = now + max(1.0, float(server.bye_delay))
            if SHUTDOWN_DEADLINE is not None and not ACTIVE_TABS and now >= SHUTDOWN_DEADLINE:
                should_stop = True
            elif not ACTIVE_TABS and (now - LAST_ACTIVITY) >= server.idle_timeout:
                should_stop = True
        if should_stop:
            server.shutdown()
            return

mimetypes.add_type("image/webp", ".webp")
mimetypes.add_type("application/javascript; charset=utf-8", ".js")


def default_community() -> dict:
    return {"psnp": {"trophies": {}, "gameUrls": {}, "gameInfo": {}}, "ranks": {"latest": {}, "history": []}}


def normalize_community(raw) -> dict:
    if not isinstance(raw, dict):
        raise ValueError("Root JSON must be an object")
    psnp_raw = raw.get("psnp", {})
    if not isinstance(psnp_raw, dict):
        raise ValueError("psnp must be an object")
    trophies = psnp_raw.get("trophies", {})
    game_urls = psnp_raw.get("gameUrls", {})
    game_info = psnp_raw.get("gameInfo", {})
    if not isinstance(trophies, dict) or not isinstance(game_urls, dict) or not isinstance(game_info, dict):
        raise ValueError("psnp.trophies, psnp.gameUrls and psnp.gameInfo must be objects")
    ranks_raw = raw.get("ranks", {})
    if not isinstance(ranks_raw, dict):
        ranks_raw = {}
    ranks_latest = ranks_raw.get("latest", {})
    ranks_history = ranks_raw.get("history", [])
    if not isinstance(ranks_latest, dict):
        ranks_latest = {}
    if not isinstance(ranks_history, list):
        ranks_history = []
    return {
        "psnp": {
            "trophies": trophies,
            "gameUrls": game_urls,
            "gameInfo": game_info,
        },
        "ranks": {
            "latest": ranks_latest,
            "history": ranks_history,
        },
    }


def _atomic_write_text(target: Path, text: str) -> None:
    fd, tmp_name = tempfile.mkstemp(dir=str(target.parent), prefix=target.stem + "_", suffix=".tmp")
    try:
        with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as f:
            f.write(text)
        os.replace(tmp_name, target)
    except Exception:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise


def backup_community_text(raw_text: str):
    if not raw_text:
        return None
    try:
        BACKUP_DIR.mkdir(parents=True, exist_ok=True)
        stamp = datetime.now().strftime("%Y-%m-%d_%H-%M-%S")
        target = BACKUP_DIR / f"community_data_{stamp}.json"
        suffix = 1
        while target.exists():
            target = BACKUP_DIR / f"community_data_{stamp}_{suffix}.json"
            suffix += 1
        _atomic_write_text(target, raw_text)
        existing = sorted(BACKUP_DIR.glob("community_data_*.json"), key=lambda p: (p.stat().st_mtime, p.name))
        excess = len(existing) - MAX_BACKUPS
        for old_path in existing[:max(0, excess)]:
            try:
                old_path.unlink()
            except OSError:
                pass
        return target
    except OSError:
        return None


def write_community(data: dict) -> dict:
    clean = normalize_community(data)
    new_text = json.dumps(clean, ensure_ascii=False, indent=2) + "\n"
    if COMMUNITY_JSON.is_file():
        try:
            old_text = COMMUNITY_JSON.read_text(encoding="utf-8")
            if old_text != new_text:
                backup_community_text(old_text)
        except OSError:
            pass
    _atomic_write_text(COMMUNITY_JSON, new_text)
    _atomic_write_text(
        COMMUNITY_JS,
        "window.TROPHY_COMMUNITY = " + json.dumps(clean, ensure_ascii=False, separators=(",", ":")) + ";\n",
    )
    return clean


def ensure_community_files() -> None:
    if not COMMUNITY_JSON.is_file():
        write_community(default_community())
        return
    try:
        existing_backups = list(BACKUP_DIR.glob("community_data_*.json")) if BACKUP_DIR.is_dir() else []
        if not existing_backups:
            backup_community_text(COMMUNITY_JSON.read_text(encoding="utf-8"))
    except OSError:
        pass
    if not COMMUNITY_JS.is_file():
        with open(COMMUNITY_JSON, "r", encoding="utf-8") as f:
            data = json.load(f)
        _atomic_write_text(
            COMMUNITY_JS,
            "window.TROPHY_COMMUNITY = " + json.dumps(normalize_community(data), ensure_ascii=False, separators=(",", ":")) + ";\n",
        )


VALID_TROPHY_TYPES = ("platinum", "gold", "silver", "bronze")


def _pa_platform_label(platform: str) -> str:
    p = (platform or "").strip().lower()
    if p == "ps5":
        return "Sony PlayStation 5"
    if p == "ps4":
        return "Sony PlayStation 4"
    if p == "ps3":
        return "Sony PlayStation 3"
    if p in ("ps vita", "vita", "psvita"):
        return "Sony PlayStation Vita"
    if p in ("switch", "switch 2", "nintendo switch"):
        return "Nintendo Switch"
    return "PC (Windows)"


def build_pa_archive(
    game_id: str,
    data_js_path: Path = DATA_JS,
    community_json_path: Path = COMMUNITY_JSON,
) -> tuple[str, bytes, int]:
    if not data_js_path.is_file():
        raise FileNotFoundError("data.js nicht gefunden.")
    raw_data = data_js_path.read_text(encoding="utf-8")
    if "=" not in raw_data:
        raise ValueError("data.js hat ein unerwartetes Format.")
    data = json.loads(raw_data.split("=", 1)[1].strip().rstrip(";"))
    games = data.get("games") or []
    game = next((g for g in games if str(g.get("id") or "") == str(game_id)), None)
    if not game:
        raise KeyError(f"Spiel '{game_id}' nicht in data.js gefunden.")

    if not community_json_path.is_file():
        raise ValueError("community_data.json nicht gefunden.")
    comm = json.loads(community_json_path.read_text(encoding="utf-8"))
    game_info = (((comm.get("psnp") or {}).get("gameInfo")) or {}).get(str(game_id)) or {}
    raw_grades = game_info.get("trophyGrades") if isinstance(game_info, dict) else None
    if not isinstance(raw_grades, dict) or not raw_grades:
        raise ValueError("Für dieses Spiel sind noch keine PSNProfiles-Trophäenfarben gespeichert.")

    grade_map = {}
    for raw_name, raw_grade in raw_grades.items():
        key = normalize_trophy_name_key(str(raw_name))
        val = str(raw_grade or "").strip().lower()
        if key and val in VALID_TROPHY_TYPES:
            grade_map[key] = val

    overrides = {}
    for t in (game.get("trophies") or []):
        api_name = str(t.get("apiName") or "").strip()
        if not api_name:
            continue
        key = normalize_trophy_name_key(str(t.get("name") or ""))
        matched = grade_map.get(key)
        if matched:
            overrides[api_name] = {"TrophyType": matched}

    if not overrides:
        raise ValueError("Keine eindeutig per PSNProfiles gematchten Trophäen für dieses Spiel gefunden.")

    game_name = str(game.get("name") or game_id)
    provider = str(game.get("provider") or "").strip()
    platform_label = _pa_platform_label(str(game.get("platform") or ""))
    raw_pgid = game.get("providerGameId")
    provider_game_id = None
    if isinstance(raw_pgid, int):
        provider_game_id = raw_pgid
    elif isinstance(raw_pgid, str) and raw_pgid.strip():
        s = raw_pgid.strip()
        provider_game_id = int(s) if s.isdigit() else s

    game_keys = []
    if provider:
        first_key = {"ProviderKey": provider}
        if provider_game_id is not None:
            first_key["ProviderGameId"] = provider_game_id
        first_key["Name"] = game_name
        first_key["Platform"] = platform_label
        game_keys.append(first_key)
    game_keys.append({"Name": game_name, "Platform": platform_label})

    payload = {
        "Kind": "PlayniteAchievements.GameCustomData",
        "SchemaVersion": 9,
        "PlayniteGameId": str(game_id),
        "GameKeys": game_keys,
        "AchievementOverrides": overrides,
    }
    json_bytes = (json.dumps(payload, ensure_ascii=False, indent=4) + "\n").encode("utf-8")

    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", compression=zipfile.ZIP_DEFLATED) as zf:
        zf.writestr("custom-data.pa", json_bytes)

    safe_name = re.sub(r"[^A-Za-z0-9._-]+", "_", game_name).strip("_") or "game"
    safe_prov = re.sub(r"[^A-Za-z0-9]+", "_", provider).strip("_")
    filename = f"{safe_name}_{safe_prov}_PSN_Trophies.pa" if safe_prov else f"{safe_name}_PSN_Trophies.pa"
    return filename, buf.getvalue(), len(overrides)


def decode_file_uri(uri: str):
    if not uri or not uri.lower().startswith("file:///"):
        return None
    parsed = urlparse(uri)
    raw_path = unquote(parsed.path or "")
    if len(raw_path) >= 3 and raw_path[0] == "/" and raw_path[2] == ":":
        raw_path = raw_path[1:]
    try:
        return Path(raw_path).resolve()
    except OSError:
        return None


def read_local_steam_id64() -> str:
    """Return the local user's SteamID64 only to localhost requests (never written to data.js)."""
    if CONFIG_JSON.is_file():
        try:
            raw_cfg = json.loads(CONFIG_JSON.read_text(encoding="utf-8"))
            if isinstance(raw_cfg, dict):
                cfg_id = str(raw_cfg.get("steamId64") or "").strip()
                if cfg_id.isdigit():
                    return cfg_id
        except Exception:
            pass
    if not ACH_DB_PATH.is_file():
        return ""
    tmp_dir = Path(tempfile.mkdtemp(prefix="pa_steamid_"))
    try:
        tmp_db = tmp_dir / "achievement_cache.db"
        shutil.copy2(ACH_DB_PATH, tmp_db)
        for suffix in ("-wal", "-shm"):
            side = Path(str(ACH_DB_PATH) + suffix)
            if side.is_file():
                shutil.copy2(side, Path(str(tmp_db) + suffix))
        conn = sqlite3.connect(f"file:{tmp_db}?mode=ro", uri=True)
        try:
            row = conn.execute(
                "SELECT ExternalUserId FROM Users WHERE IsCurrentUser = 1 AND LOWER(ProviderKey) = 'steam' LIMIT 1"
            ).fetchone()
            val = str(row[0] or "").strip() if row else ""
            return val if val.isdigit() else ""
        finally:
            conn.close()
    except Exception:
        return ""
    finally:
        shutil.rmtree(tmp_dir, ignore_errors=True)


class PlayniteLockedError(RuntimeError):
    """Raised when Playnite holds an exclusive lock on games.db."""


_PLAYTIME_PS_SCRIPT = r"""
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -Path $env:LITEDB_DLL
$db = New-Object LiteDB.LiteDatabase("Filename=$($env:GAMES_DB_TMP);Mode=ReadOnly")
try {
    $col = $db.GetCollection('Game')
    $map = @{}
    $total = 0
    foreach ($doc in $col.FindAll()) {
        $total++
        $idVal = $doc['_id']
        if ($null -eq $idVal) { continue }
        $guid = $idVal.AsGuid.ToString().ToLowerInvariant()
        $pt = 0L
        if ($doc.ContainsKey('Playtime') -and $null -ne $doc['Playtime'] -and -not $doc['Playtime'].IsNull) {
            $pt = [int64]$doc['Playtime'].AsInt64
        }
        if ($pt -gt 0) {
            $map[$guid] = $pt
        }
    }
    [pscustomobject]@{ total = $total; games = $map } | ConvertTo-Json -Compress
} finally {
    if ($null -ne $db) { $db.Dispose() }
}
""".strip()


def sync_playtime_from_playnite(games_db_path: Path = None, cache_path: Path = None, run_export: bool = True) -> dict:
    """Copy Playnite games.db, read Game playtimes via LiteDB.dll, update playtime_cache.json and data.js."""
    db_src = Path(games_db_path) if games_db_path else PLAYNITE_GAMES_DB
    cache_dst = Path(cache_path) if cache_path else PLAYTIME_CACHE_JSON
    if not db_src.is_file():
        raise FileNotFoundError(f"Playnite games.db nicht gefunden: {db_src}")
    if not LITEDB_DLL.is_file():
        raise FileNotFoundError(f"Playnite LiteDB.dll nicht gefunden: {LITEDB_DLL}")

    with PLAYTIME_SYNC_LOCK:
        tmp_dir = tempfile.mkdtemp(prefix="playnite_pt_")
        tmp_db = Path(tmp_dir) / "games.db"
        try:
            try:
                shutil.copy2(db_src, tmp_db)
            except OSError as exc:
                msg = str(exc).lower()
                if (
                    getattr(exc, "winerror", None) in (32, 33)
                    or isinstance(exc, PermissionError)
                    or "being used by another process" in msg
                    or "anderem prozess" in msg
                ):
                    raise PlayniteLockedError(
                        "Playnite ist noch geöffnet. Bitte Playnite kurz schließen und erneut versuchen."
                    ) from exc
                raise

            env = os.environ.copy()
            env["LITEDB_DLL"] = str(LITEDB_DLL)
            env["GAMES_DB_TMP"] = str(tmp_db)
            proc = subprocess.run(
                ["powershell.exe", "-NoProfile", "-NonInteractive", "-Command", _PLAYTIME_PS_SCRIPT],
                capture_output=True,
                text=True,
                encoding="utf-8",
                env=env,
                timeout=25,
            )
            if proc.returncode != 0:
                err_msg = (proc.stderr or proc.stdout or "").strip() or f"PowerShell Exit {proc.returncode}"
                raise RuntimeError(f"LiteDB-Auslesen fehlgeschlagen: {err_msg}")

            raw_out = (proc.stdout or "").strip()
            parsed = json.loads(raw_out) if raw_out else {}
            raw_games = parsed.get("games") if isinstance(parsed, dict) else {}
            if not isinstance(raw_games, dict):
                raw_games = {}

            games_map = {}
            for k, v in raw_games.items():
                key = str(k or "").strip().lower()
                if not key:
                    continue
                try:
                    sec = max(0, int(v))
                except (TypeError, ValueError):
                    sec = 0
                if sec > 0:
                    games_map[key] = sec

            total_games = int(parsed.get("total") or len(games_map)) if isinstance(parsed, dict) else len(games_map)
        finally:
            shutil.rmtree(tmp_dir, ignore_errors=True)

        updated_utc = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        cache_obj = {
            "updatedUtc": updated_utc,
            "totalGames": total_games,
            "games": games_map,
        }
        cache_dst.parent.mkdir(parents=True, exist_ok=True)
        _atomic_write_text(cache_dst, json.dumps(cache_obj, ensure_ascii=False, indent=2) + "\n")

        if run_export:
            exp_proc = subprocess.run(
                [sys.executable, str(OUT_DIR / "export_dashboard.py")],
                cwd=str(OUT_DIR),
                capture_output=True,
                text=True,
                encoding="utf-8",
                timeout=30,
            )
            if exp_proc.returncode != 0:
                err_msg = (exp_proc.stderr or exp_proc.stdout or "").strip() or f"Export Exit {exp_proc.returncode}"
                raise RuntimeError(f"data.js-Export fehlgeschlagen: {err_msg}")

        return {
            "ok": True,
            "updatedUtc": updated_utc,
            "count": len(games_map),
            "totalGames": total_games,
            "games": games_map,
        }


class DashboardServer(ThreadingHTTPServer):
    daemon_threads = True
    block_on_close = False
    allow_reuse_address = True
    bye_delay = DEFAULT_BYE_DELAY
    tab_timeout = DEFAULT_TAB_TIMEOUT
    idle_timeout = DEFAULT_IDLE_TIMEOUT


class DashboardHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def setup(self):
        super().setup()
        self.connection.settimeout(5.0)

    def log_message(self, format, *args):
        # Quiet console output when running in background
        pass

    def _send_bytes(
        self,
        status: int,
        content_type: str,
        body: bytes,
        cache_control: str = "no-store",
        extra_headers: dict = None,
    ) -> None:
        self.close_connection = True
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", cache_control)
        if extra_headers:
            for k, v in extra_headers.items():
                self.send_header(k, v)
        self.send_header("Connection", "close")
        self.end_headers()
        if body:
            self.wfile.write(body)

    def _allowed_inbox_origin(self):
        origin = (self.headers.get("Origin") or "").strip().rstrip("/")
        return origin if origin in ALLOWED_INBOX_ORIGINS else None

    def _cors_headers(self, origin: str) -> dict:
        return {
            "Access-Control-Allow-Origin": origin,
            "Vary": "Origin",
            "Access-Control-Allow-Methods": "POST, OPTIONS",
            "Access-Control-Allow-Headers": "Content-Type",
            "Access-Control-Allow-Private-Network": "true",
        }

    def _send_json(self, status: int, obj: dict, cors_origin: str = None) -> None:
        body = json.dumps(obj, ensure_ascii=False).encode("utf-8")
        self._send_bytes(
            status,
            "application/json; charset=utf-8",
            body,
            "no-store",
            self._cors_headers(cors_origin) if cors_origin else None,
        )

    def do_OPTIONS(self):
        parsed = urlparse(self.path)
        if parsed.path != "/api/inbox":
            self._send_json(404, {"ok": False, "error": "Not found"})
            return
        origin = self._allowed_inbox_origin()
        if not origin:
            self._send_json(403, {"ok": False, "error": "Origin not allowed"})
            return
        self.close_connection = True
        self.send_response(204)
        for k, v in self._cors_headers(origin).items():
            self.send_header(k, v)
        self.send_header("Content-Length", "0")
        self.send_header("Connection", "close")
        self.end_headers()

    def do_GET(self):
        parsed = urlparse(self.path)
        req_path = parsed.path

        if req_path == "/api/local-profile":
            self._send_json(200, {"ok": True, "steamId64": read_local_steam_id64()})
            return

        if req_path == "/api/status":
            now = time.monotonic()
            with STATE_LOCK:
                active = len(ACTIVE_TABS)
                deadline = SHUTDOWN_DEADLINE
            self._send_json(200, {
                "ok": True,
                "activeTabs": active,
                "shutdownIn": round(max(0.0, deadline - now), 2) if deadline is not None else None,
            })
            return

        mark_activity()

        if req_path == "/api/inbox":
            qs = parse_qs(parsed.query)
            pop = (qs.get("pop") or ["0"])[0] == "1"
            with INBOX_LOCK:
                items = list(INBOX_QUEUE)
                if pop:
                    INBOX_QUEUE.clear()
            self._send_json(200, {"ok": True, "items": items})
            return

        if req_path == "/api/community":
            try:
                ensure_community_files()
                with open(COMMUNITY_JSON, "rb") as f:
                    data = f.read()
                self._send_bytes(200, "application/json; charset=utf-8", data, "no-store")
            except Exception as exc:
                self._send_json(500, {"ok": False, "error": str(exc)})
            return

        if req_path == "/api/export-pa":
            qs = parse_qs(parsed.query)
            game_id = (qs.get("gameId") or [""])[0].strip()
            if not game_id:
                self._send_json(400, {"ok": False, "error": "Missing gameId parameter"})
                return
            try:
                filename, archive_bytes, _ = build_pa_archive(game_id, DATA_JS, COMMUNITY_JSON)
                self._send_bytes(
                    200,
                    "application/octet-stream",
                    archive_bytes,
                    "no-store",
                    {"Content-Disposition": f'attachment; filename="{filename}"'},
                )
            except (KeyError, ValueError) as exc:
                self._send_json(404, {"ok": False, "error": str(exc)})
            except Exception as exc:
                self._send_json(500, {"ok": False, "error": str(exc)})
            return

        if req_path == "/local-asset":
            qs = parse_qs(parsed.query)
            rel_arg = (qs.get("rel") or [""])[0]
            target = None
            if rel_arg:
                clean_rel = unquote(rel_arg).lstrip("/\\")
                try:
                    target = (PLAYNITE_DIR / clean_rel).resolve()
                except OSError:
                    target = None
            else:
                uri = (qs.get("uri") or [""])[0]
                target = decode_file_uri(uri)
            if target is None or not target.is_relative_to(PLAYNITE_DIR):
                self._send_json(403, {"ok": False, "error": "Forbidden asset path"})
                return
            if not target.is_file():
                self._send_json(404, {"ok": False, "error": "Asset not found"})
                return
            with open(target, "rb") as f:
                body = f.read()
            detected_ext = image_extension(body[:12])
            ctype, _ = mimetypes.guess_type("image" + detected_ext if detected_ext else str(target))
            self._send_bytes(200, ctype or "application/octet-stream", body, "public, max-age=3600")
            return

        rel = "index.html" if req_path in ("/", "") else unquote(req_path.lstrip("/"))
        try:
            target = (OUT_DIR / rel).resolve()
        except OSError:
            self._send_json(400, {"ok": False, "error": "Bad path"})
            return

        if not target.is_relative_to(OUT_DIR):
            self._send_json(403, {"ok": False, "error": "Forbidden"})
            return
        if not target.is_file():
            self._send_json(404, {"ok": False, "error": "Not found"})
            return

        ctype, _ = mimetypes.guess_type(str(target))
        if target.suffix.lower() == ".html":
            ctype = "text/html; charset=utf-8"
        elif target.suffix.lower() == ".js":
            ctype = "application/javascript; charset=utf-8"
        elif target.suffix.lower() == ".json":
            ctype = "application/json; charset=utf-8"
        elif not ctype:
            ctype = "application/octet-stream"

        cache_ctrl = "no-store" if target.suffix.lower() in (".html", ".js", ".json") else "public, max-age=3600"
        with open(target, "rb") as f:
            self._send_bytes(200, ctype, f.read(), cache_ctrl)

    def do_POST(self):
        mark_activity()
        parsed = urlparse(self.path)
        if parsed.path in ("/api/ping", "/api/bye"):
            try:
                length = int(self.headers.get("Content-Length", "0") or "0")
                if 0 < length <= 4096:
                    self.rfile.read(length)
            except Exception:
                pass
            qs = parse_qs(parsed.query)
            tab_id = (qs.get("tab") or ["default"])[0]
            if parsed.path == "/api/ping":
                tab_ping(tab_id)
            else:
                tab_bye(tab_id, self.server.bye_delay)
            self._send_json(200, {"ok": True})
            return

        if parsed.path == "/api/inbox":
            origin = self._allowed_inbox_origin()
            if not origin:
                self._send_json(403, {"ok": False, "error": "Origin not allowed"})
                return
            try:
                length = int(self.headers.get("Content-Length", "0"))
            except ValueError:
                self._send_json(400, {"ok": False, "error": "Invalid Content-Length"}, cors_origin=origin)
                return
            if length <= 0 or length > MAX_BODY_BYTES:
                self._send_json(400, {"ok": False, "error": "Invalid payload size"}, cors_origin=origin)
                return
            raw = self.rfile.read(length)
            try:
                payload = json.loads(raw.decode("utf-8"))
                if not isinstance(payload, dict):
                    raise ValueError("Payload must be a JSON object")
                url = str(payload.get("url") or "").strip()
                url_parts = urlparse(url)
                if url_parts.scheme != "https" or (url_parts.hostname or "").lower() not in ALLOWED_INBOX_HOSTS:
                    raise ValueError("URL host not allowed")
                text = str(payload.get("text") or "")
                html = str(payload.get("html") or "")
                title = str(payload.get("title") or "").strip()
                if not text.strip() and not html.strip():
                    raise ValueError("text/html required")
                entry = {
                    "id": f"in_{int(time.time() * 1000)}_{len(INBOX_QUEUE)}",
                    "receivedUtc": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
                    "url": url,
                    "title": title,
                    "text": text,
                    "html": html,
                }
                with INBOX_LOCK:
                    INBOX_QUEUE.append(entry)
                    if len(INBOX_QUEUE) > MAX_INBOX_ITEMS:
                        del INBOX_QUEUE[:-MAX_INBOX_ITEMS]
                    queued = len(INBOX_QUEUE)
                self._send_json(200, {"ok": True, "id": entry["id"], "queued": queued}, cors_origin=origin)
            except Exception as exc:
                self._send_json(400, {"ok": False, "error": str(exc)}, cors_origin=origin)
            return

        if parsed.path == "/api/sync-playtime":
            try:
                length = int(self.headers.get("Content-Length", "0") or "0")
                if 0 < length <= 4096:
                    self.rfile.read(length)
            except Exception:
                pass
            try:
                result = sync_playtime_from_playnite()
                self._send_json(200, result)
            except PlayniteLockedError as exc:
                self._send_json(409, {"ok": False, "locked": True, "error": str(exc)})
            except Exception as exc:
                self._send_json(500, {"ok": False, "error": str(exc)})
            return

        if parsed.path != "/api/community":
            self._send_json(404, {"ok": False, "error": "Not found"})
            return

        try:
            length = int(self.headers.get("Content-Length", "0"))
        except ValueError:
            self._send_json(400, {"ok": False, "error": "Invalid Content-Length"})
            return

        if length <= 0 or length > MAX_BODY_BYTES:
            self._send_json(400, {"ok": False, "error": "Invalid payload size"})
            return

        raw = self.rfile.read(length)
        try:
            payload = json.loads(raw.decode("utf-8"))
            write_community(payload)
        except Exception as exc:
            self._send_json(400, {"ok": False, "error": str(exc)})
            return

        self._send_json(200, {
            "ok": True,
            "savedUtc": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        })


def is_port_open(host: str, port: int) -> bool:
    try:
        with socket.create_connection((host, port), timeout=0.3):
            return True
    except OSError:
        return False


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--port", type=int, default=DEFAULT_PORT)
    parser.add_argument("--bye-delay", type=float, default=DEFAULT_BYE_DELAY)
    parser.add_argument("--tab-timeout", type=float, default=DEFAULT_TAB_TIMEOUT)
    parser.add_argument("--idle-timeout", type=float, default=DEFAULT_IDLE_TIMEOUT)
    parser.add_argument("--open", action="store_true", help="Open dashboard in default browser")
    args = parser.parse_args()

    ensure_community_files()
    url = f"http://127.0.0.1:{args.port}/"

    if is_port_open("127.0.0.1", args.port):
        if args.open:
            webbrowser.open(url)
        return

    server = DashboardServer(("127.0.0.1", args.port), DashboardHandler)
    server.bye_delay = args.bye_delay
    server.tab_timeout = args.tab_timeout
    server.idle_timeout = args.idle_timeout
    stop_event = threading.Event()
    watchdog = threading.Thread(target=watchdog_loop, args=(server, stop_event), daemon=True)
    watchdog.start()

    if args.open:
        threading.Timer(0.35, lambda: webbrowser.open(url)).start()
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        stop_event.set()
        server.server_close()


if __name__ == "__main__":
    main()
