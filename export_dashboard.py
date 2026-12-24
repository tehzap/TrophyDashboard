"""
Export Playnite Achievements SQLite cache + local covers/icons into data.js
for the local/GitHub-Pages PS5/PSNProfiles-style Trophy Dashboard.
"""

import argparse
import hashlib
import json
import os
import re
import shutil
import sqlite3
import struct
import tempfile
from datetime import datetime, timezone
from pathlib import Path


OUT_DIR = Path(__file__).resolve().parent


def resolve_playnite_dir() -> Path:
    env_dir = os.environ.get("PLAYNITE_DIR", "").strip()
    if env_dir:
        return Path(env_dir).resolve()
    parent = OUT_DIR.parent
    if (parent / "library").is_dir() or (parent / "ExtensionsData").is_dir():
        return parent.resolve()
    appdata = os.environ.get("APPDATA", "").strip()
    base = Path(appdata) if appdata else (Path.home() / "AppData" / "Roaming")
    return (base / "Playnite").resolve()


PLAYNITE_DIR = resolve_playnite_dir()
PA_EXTENSION_ID = os.environ.get("PLAYNITE_ACHIEVEMENTS_ID", "e6aad2c9-6e06-4d8d-ac55-ac3b252b5f7b").strip()
PA_DATA_DIR = PLAYNITE_DIR / "ExtensionsData" / PA_EXTENSION_ID
DB_PATH = PA_DATA_DIR / "achievement_cache.db"
LIB_FILES_DIR = PLAYNITE_DIR / "library" / "files"
CONFIG_JSON = OUT_DIR / "config.json"
PLAYTIME_CACHE_JSON = OUT_DIR / "playtime_cache.json"
COMMUNITY_JSON = OUT_DIR / "community_data.json"


def normalize_trophy_name_key(name: str) -> str:
    clean = (name or "").replace("\u2018", "'").replace("\u2019", "'")
    return re.sub(r"\s+", " ", clean.strip().lower())


def load_psnp_trophy_grades(community_path: Path = COMMUNITY_JSON) -> dict:
    """Load optional PSNProfiles trophy grade maps per game id from community_data.json."""
    if not community_path.is_file():
        return {}
    try:
        raw = json.loads(community_path.read_text(encoding="utf-8"))
        game_info = ((raw.get("psnp") or {}).get("gameInfo")) or {}
        out = {}
        for gid, info in game_info.items():
            if not isinstance(info, dict):
                continue
            grades = info.get("trophyGrades")
            if not isinstance(grades, dict):
                continue
            norm_map = {}
            for tname, tgrade in grades.items():
                key = normalize_trophy_name_key(str(tname))
                val = str(tgrade or "").strip().lower()
                if key and val in ("platinum", "gold", "silver", "bronze"):
                    norm_map[key] = val
            if norm_map:
                out[str(gid)] = norm_map
        return out
    except Exception:
        return {}


def load_config(config_path: Path = CONFIG_JSON) -> dict:
    """Load optional local user profile & platform override settings from config.json."""
    cfg = {
        "username": "Player",
        "country": "DE",
        "countryName": "Deutschland",
        "countryFlag": "🇩🇪",
        "steamId64": "",
        "platformOverrides": [],
    }
    if not config_path.is_file():
        return cfg
    try:
        with open(config_path, "r", encoding="utf-8") as f:
            raw = json.load(f)
        if not isinstance(raw, dict):
            return cfg
        if raw.get("username"):
            cfg["username"] = str(raw["username"]).strip() or cfg["username"]
        if raw.get("country"):
            code = str(raw["country"]).strip().upper()
            if code:
                cfg["country"] = code
        if raw.get("countryName"):
            cfg["countryName"] = str(raw["countryName"]).strip()
        elif cfg["country"] != "DE":
            cfg["countryName"] = cfg["country"]
        if raw.get("countryFlag"):
            cfg["countryFlag"] = str(raw["countryFlag"]).strip()
        elif cfg["country"] != "DE":
            cfg["countryFlag"] = "🌍"
        if raw.get("steamId64"):
            cfg["steamId64"] = str(raw["steamId64"]).strip()
        overrides = raw.get("platformOverrides")
        if isinstance(overrides, list):
            clean_ov = []
            for item in overrides:
                if not isinstance(item, dict):
                    continue
                m = str(item.get("match") or "").strip()
                plat = str(item.get("platform") or "").strip()
                prov = str(item.get("provider") or "").strip()
                if m and plat:
                    clean_ov.append({"match": m, "platform": plat, "provider": prov})
            cfg["platformOverrides"] = clean_ov
    except Exception:
        pass
    return cfg


def calc_ps5_level(points: int) -> dict:
    brackets = [
        (1, 99, 60),
        (100, 100, 90),
        (200, 100, 450),
        (300, 100, 900),
        (400, 100, 1350),
        (500, 100, 1800),
        (600, 100, 2250),
        (700, 100, 2700),
        (800, 100, 3150),
        (900, 99, 3600),
    ]
    rem = max(0, int(points))
    for start_lvl, span, step_pts in brackets:
        bracket_total = span * step_pts
        if rem < bracket_total:
            gained = rem // step_pts
            into = rem % step_pts
            pct = round((into / step_pts) * 100.0, 1)
            return {
                "level": start_lvl + gained,
                "progressPercent": pct,
                "pointsIntoLevel": into,
                "pointsForNextLevel": step_pts,
                "pointsToNextLevel": step_pts - into,
            }
        rem -= bracket_total
    return {
        "level": 999,
        "progressPercent": 100.0,
        "pointsIntoLevel": 0,
        "pointsForNextLevel": 0,
        "pointsToNextLevel": 0,
    }


def image_extension(head: bytes):
    if head.startswith(b"\x89PNG\r\n\x1a\n"):
        return ".png"
    if head.startswith(b"\xff\xd8"):
        return ".jpg"
    if head[:4] == b"RIFF" and head[8:12] == b"WEBP":
        return ".webp"
    return None


def get_image_size(path: Path):
    """Read (width, height) from PNG, JPEG, or WebP without external libs."""
    try:
        with open(path, "rb") as f:
            head = f.read(32)
            if len(head) < 16:
                return None
            # PNG
            if head[:8] == b"\x89PNG\r\n\x1a\n" and len(head) >= 24:
                w, h = struct.unpack(">II", head[16:24])
                return (w, h) if w > 0 and h > 0 else None
            # WebP
            if head[:4] == b"RIFF" and head[8:12] == b"WEBP":
                chunk = head[12:16]
                if chunk == b"VP8X" and len(head) >= 30:
                    w = int.from_bytes(head[24:27], "little") + 1
                    h = int.from_bytes(head[27:30], "little") + 1
                    return (w, h)
                if chunk == b"VP8L" and len(head) >= 25:
                    b0, b1, b2, b3 = head[21:25]
                    w = (b0 | ((b1 & 0x3F) << 8)) + 1
                    h = (((b1 & 0xC0) >> 6) | (b2 << 2) | ((b3 & 0x0F) << 10)) + 1
                    return (w, h)
                if chunk == b"VP8 " and len(head) >= 30:
                    w = int.from_bytes(head[26:28], "little") & 0x3FFF
                    h = int.from_bytes(head[28:30], "little") & 0x3FFF
                    return (w, h) if w > 0 and h > 0 else None
            # JPEG
            if head[:2] == b"\xff\xd8":
                f.seek(2)
                while True:
                    b = f.read(1)
                    if not b:
                        break
                    if b != b"\xff":
                        continue
                    marker = f.read(1)
                    while marker == b"\xff":
                        marker = f.read(1)
                    if not marker:
                        break
                    m = marker[0]
                    if m in (0xD8, 0xD9, 0x01) or (0xD0 <= m <= 0xD7):
                        continue
                    seg_len_bytes = f.read(2)
                    if len(seg_len_bytes) < 2:
                        break
                    seg_len = struct.unpack(">H", seg_len_bytes)[0]
                    if 0xC0 <= m <= 0xCF and m not in (0xC4, 0xC8, 0xCC):
                        sof = f.read(5)
                        if len(sof) < 5:
                            break
                        h, w = struct.unpack(">HH", sof[1:5])
                        return (w, h) if w > 0 and h > 0 else None
                    f.seek(max(0, seg_len - 2), os.SEEK_CUR)
    except OSError:
        return None
    return None


def find_game_media(playnite_game_id: str):
    """Find square or portrait cover and landscape hero image in Playnite's library/files."""
    if not playnite_game_id:
        return None, None
    folder = LIB_FILES_DIR / playnite_game_id
    if not folder.is_dir():
        return None, None

    cover_best = None  # (score, path)
    hero_best = None   # (area, path)
    for item in folder.iterdir():
        if not item.is_file():
            continue
        dims = get_image_size(item)
        if not dims:
            continue
        w, h = dims
        if w <= 0 or h <= 0:
            continue
        ratio = w / float(h)
        area = w * h
        if min(w, h) >= 120 and 0.9 <= ratio <= 1.15:
            score = (0, abs(ratio - 1.0), -area)
            if cover_best is None or score < cover_best[0]:
                cover_best = (score, item)
        elif h > w and w >= 120:
            score = (1, abs(ratio - 0.68), -area)
            if cover_best is None or score < cover_best[0]:
                cover_best = (score, item)
        elif w > h and w >= 600:
            # Prefer high-res landscape background
            if hero_best is None or area > hero_best[0]:
                hero_best = (area, item)

    return (cover_best[1] if cover_best else None), (hero_best[1] if hero_best else None)


def resolve_grade(explicit_type, is_capstone, global_pct, rarity, psnp_grade=None):
    t = (explicit_type or "").strip().lower()
    if t in ("platinum", "gold", "silver", "bronze"):
        return t
    if is_capstone:
        return "platinum"
    pg = (psnp_grade or "").strip().lower()
    if pg in ("platinum", "gold", "silver", "bronze"):
        return pg
    if global_pct is not None:
        try:
            pct = float(global_pct)
            if pct <= 10.0:
                return "gold"
            if pct <= 35.0:
                return "silver"
            return "bronze"
        except (TypeError, ValueError):
            pass
    r = (rarity or "").strip().lower()
    if r in ("ultrarare", "rare"):
        return "gold"
    if r == "uncommon":
        return "silver"
    return "bronze"


def detect_platform(provider_key: str, game_name: str, custom_json: str, platform_overrides=None) -> str:
    payload_low = (custom_json or "").lower()
    name_low = (game_name or "").lower()
    prov_low = (provider_key or "").lower()
    for ov in (platform_overrides or []):
        ov_prov = (ov.get("provider") or "").lower()
        if ov_prov and ov_prov != prov_low:
            continue
        if not ov_prov and provider_key != "ShadPS4":
            continue
        needle = ov["match"].lower()
        if needle and (needle in payload_low or needle in name_low):
            return ov["platform"]
    if provider_key == "ShadPS4":
        return "PS4"
    return provider_key or "PC"


def resolve_asset_uri(src_path: Path, portable: bool, bucket: str, assets_dir: Path, copied_cache: dict):
    if src_path is None or not src_path.is_file():
        return None
    resolved = src_path.resolve()
    if not portable:
        try:
            if resolved.is_relative_to(PLAYNITE_DIR):
                return "../" + resolved.relative_to(PLAYNITE_DIR).as_posix()
        except Exception:
            pass
        return resolved.as_uri()
    key = str(src_path.resolve()).lower()
    if key in copied_cache:
        return copied_cache[key]
    digest = hashlib.sha1(key.encode("utf-8")).hexdigest()[:12]
    with src_path.open("rb") as f:
        detected_ext = image_extension(f.read(12))
    original_ext = src_path.suffix.lower()
    ext = original_ext if original_ext == ".jpeg" and detected_ext == ".jpg" else (
        detected_ext or original_ext or ".png"
    )
    rel = f"assets/{bucket}/{digest}{ext}"
    dst = assets_dir / bucket / f"{digest}{ext}"
    dst.parent.mkdir(parents=True, exist_ok=True)
    if not dst.is_file() or dst.stat().st_size != src_path.stat().st_size:
        shutil.copy2(src_path, dst)
    copied_cache[key] = rel
    return rel


def prune_unused_assets(assets_dir: Path, used_rel_paths) -> int:
    """Remove stale files under assets_dir that are no longer referenced by data.js."""
    if not assets_dir.is_dir():
        return 0
    keep = {rel.replace("\\", "/") for rel in used_rel_paths if rel}
    removed = 0
    for f in list(assets_dir.rglob("*")):
        if not f.is_file():
            continue
        rel = f"assets/{f.relative_to(assets_dir).as_posix()}"
        if rel not in keep:
            try:
                f.unlink()
                removed += 1
            except OSError:
                pass
    return removed


def resolve_icon_file(raw_path: str):
    if not raw_path:
        return None
    p = Path(raw_path)
    if p.is_file():
        return p
    rel = PA_DATA_DIR / raw_path.lstrip("\\/")
    if rel.is_file():
        return rel
    return None


def load_playtime_cache(cache_path: Path = PLAYTIME_CACHE_JSON):
    """Read cached Playnite playtimes without touching games.db."""
    if not cache_path.is_file():
        return None, {}
    try:
        with open(cache_path, "r", encoding="utf-8") as f:
            raw = json.load(f)
        if not isinstance(raw, dict):
            return None, {}
        updated_utc = raw.get("updatedUtc")
        if updated_utc is not None:
            updated_utc = str(updated_utc).strip() or None
        raw_games = raw.get("games")
        if not isinstance(raw_games, dict):
            return updated_utc, {}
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
        return updated_utc, games_map
    except Exception:
        return None, {}


def remove_private_steam_profile_links(community_data: dict) -> None:
    snapshots = community_data.get("psnp", {}).get("trophies", {})
    for snapshot in snapshots.values():
        for field in ("firstAchievers", "latestAchievers"):
            for achiever in snapshot.get(field, []):
                url = achiever.get("profileUrl") or ""
                if achiever.get("isSelf") and re.match(
                    r"^https?://(?:www\.)?steamhunters\.com/profiles/\d{17}(?:[/?#]|$)",
                    url,
                    re.IGNORECASE,
                ):
                    achiever["profileUrl"] = None


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--portable", action="store_true", help="Copy icons/covers into ./assets for GitHub Pages")
    parser.add_argument("--out-dir", default=None, help="Optional target output directory (defaults to script folder)")
    args = parser.parse_args()

    if not DB_PATH.is_file():
        raise FileNotFoundError(f"Playnite Achievements DB not found: {DB_PATH}")

    target_dir = Path(args.out_dir).resolve() if args.out_dir else OUT_DIR
    target_dir.mkdir(parents=True, exist_ok=True)

    cfg = load_config()
    playtime_updated_utc, playtime_map = load_playtime_cache()

    assets_dir = target_dir / "assets"
    copied_cache = {}

    tmp_dir = Path(tempfile.mkdtemp(prefix="pa_export_"))
    try:
        tmp_db = tmp_dir / "achievement_cache.db"
        shutil.copy2(DB_PATH, tmp_db)
        for suffix in ("-wal", "-shm"):
            side = Path(str(DB_PATH) + suffix)
            if side.is_file():
                shutil.copy2(side, Path(str(tmp_db) + suffix))

        conn = sqlite3.connect(str(tmp_db))
        conn.row_factory = sqlite3.Row

        has_resolved_view = bool(
            conn.execute(
                "SELECT 1 FROM sqlite_master WHERE type='view' AND name='ResolvedAchievements'"
            ).fetchone()
        )
        psnp_trophy_grades = load_psnp_trophy_grades()

        custom_by_gid = {}
        for row in conn.execute("SELECT PlayniteGameId, PayloadJson FROM GameCustomData"):
            custom_by_gid[row["PlayniteGameId"]] = row["PayloadJson"]

        game_rows = conn.execute(
            """
            SELECT
                ugp.Id AS UgpId,
                ugp.AchievementsUnlocked,
                ugp.TotalAchievements,
                ugp.LastUpdatedUtc,
                g.Id AS GameDbId,
                g.ProviderKey,
                g.ProviderGameId,
                g.PlayniteGameId,
                g.GameName,
                g.LibrarySourceName,
                g.CoverPath
            FROM UserGameProgress ugp
            JOIN Users u ON u.Id = ugp.UserId
            JOIN Games g ON g.Id = ugp.GameId
            WHERE u.IsCurrentUser = 1 AND ugp.HasAchievements = 1
            ORDER BY g.GameName COLLATE NOCASE
            """
        ).fetchall()

        games_out = []
        total_trophies = 0
        total_unlocked = 0
        grade_totals = {"platinum": 0, "gold": 0, "silver": 0, "bronze": 0}
        recent_unlocks = []
        rarest_unlocks = []
        advisor_started = []
        advisor_unstarted = []

        for g in game_rows:
            ugp_id = g["UgpId"]
            pgid = g["PlayniteGameId"] or ""
            provider = g["ProviderKey"] or "PC"
            platform = detect_platform(provider, g["GameName"], custom_by_gid.get(pgid, ""), cfg["platformOverrides"])

            cover_file, hero_file = find_game_media(pgid)
            if cover_file is None and g["CoverPath"]:
                cp = resolve_icon_file(g["CoverPath"])
                if cp:
                    cover_file = cp

            cover_uri = resolve_asset_uri(cover_file, args.portable, "covers", assets_dir, copied_cache)
            hero_uri = resolve_asset_uri(hero_file, args.portable, "heroes", assets_dir, copied_cache)

            if has_resolved_view:
                ach_rows = conn.execute(
                    """
                    SELECT
                        ApiName,
                        DisplayName,
                        Description,
                        UnlockedIconPath,
                        LockedIconPath,
                        TrophyType,
                        Category,
                        CategoryKind,
                        GlobalPercentUnlocked,
                        Rarity,
                        Hidden,
                        IsCapstone,
                        COALESCE(DisplayOrder, 9999) AS SortOrder,
                        Unlocked,
                        UnlockTimeUtc
                    FROM ResolvedAchievements
                    WHERE GameId = ?
                    ORDER BY DisplayOrder ASC, Id ASC
                    """,
                    (g["GameDbId"],),
                ).fetchall()
            else:
                ach_rows = conn.execute(
                    """
                    SELECT
                        pd.ApiName,
                        COALESCE(NULLIF(TRIM(aml.DisplayName), ''), pd.DisplayName) AS DisplayName,
                        COALESCE(NULLIF(TRIM(aml.Description), ''), pd.Description) AS Description,
                        COALESCE(NULLIF(TRIM(aml.UnlockedIconPath), ''), pd.UnlockedIconPath) AS UnlockedIconPath,
                        COALESCE(NULLIF(TRIM(aml.LockedIconPath), ''), pd.LockedIconPath) AS LockedIconPath,
                        COALESCE(NULLIF(TRIM(aml.TrophyType), ''), pd.TrophyType) AS TrophyType,
                        COALESCE(NULLIF(TRIM(aml.Category), ''), pd.Category) AS Category,
                        COALESCE(NULLIF(TRIM(aml.CategoryKind), ''), pd.CategoryKind) AS CategoryKind,
                        COALESCE(aml.GlobalPercentUnlocked, pd.GlobalPercentUnlocked) AS GlobalPercentUnlocked,
                        COALESCE(NULLIF(TRIM(aml.Rarity), ''), pd.Rarity) AS Rarity,
                        pd.Hidden,
                        pd.IsCapstone,
                        COALESCE(aml.MetadataOrder, pd.MetadataOrder, 9999) AS SortOrder,
                        ua.Unlocked,
                        ua.UnlockTimeUtc
                    FROM UserAchievements ua
                    JOIN PlatformDefinitions pd ON pd.Id = ua.AchievementDefinitionId
                    LEFT JOIN AchievementMetadataLayer aml ON aml.AchievementDefinitionId = pd.Id
                    WHERE ua.UserGameProgressId = ?
                    ORDER BY SortOrder ASC, pd.Id ASC
                    """,
                    (ugp_id,),
                ).fetchall()

            trophies = []
            g_grades = {"platinum": 0, "gold": 0, "silver": 0, "bronze": 0}
            g_all_grades = {"platinum": 0, "gold": 0, "silver": 0, "bronze": 0}
            last_unlock_utc = None
            has_explicit_plat_unlocked = False
            game_trophy_grades = psnp_trophy_grades.get(pgid, {})

            for a in ach_rows:
                psnp_grade = game_trophy_grades.get(normalize_trophy_name_key(a["DisplayName"]))
                grade = resolve_grade(a["TrophyType"], bool(a["IsCapstone"]), a["GlobalPercentUnlocked"], a["Rarity"], psnp_grade)
                unlocked = bool(a["Unlocked"])
                unlock_time = a["UnlockTimeUtc"]
                if unlocked and unlock_time:
                    if last_unlock_utc is None or unlock_time > last_unlock_utc:
                        last_unlock_utc = unlock_time

                icon_file = resolve_icon_file(a["UnlockedIconPath"]) or resolve_icon_file(a["LockedIconPath"])
                icon_uri = resolve_asset_uri(icon_file, args.portable, "icons", assets_dir, copied_cache)

                pct = round(float(a["GlobalPercentUnlocked"]), 2) if a["GlobalPercentUnlocked"] is not None else None
                g_all_grades[grade] += 1
                if unlocked:
                    g_grades[grade] += 1
                    grade_totals[grade] += 1
                    if grade == "platinum":
                        has_explicit_plat_unlocked = True

                t_obj = {
                    "apiName": a["ApiName"],
                    "name": a["DisplayName"] or a["ApiName"],
                    "description": a["Description"] or "",
                    "icon": icon_uri,
                    "grade": grade,
                    "hidden": bool(a["Hidden"]),
                    "unlocked": unlocked,
                    "unlockTime": unlock_time,
                    "globalPercent": pct,
                    "category": a["Category"] or ("Basisspiel" if (a["CategoryKind"] or "Base") == "Base" else "DLC"),
                    "categoryKind": a["CategoryKind"] or "Base",
                }
                trophies.append(t_obj)

                if unlocked and unlock_time:
                    recent_unlocks.append({
                        "gameId": pgid,
                        "apiName": t_obj["apiName"],
                        "gameName": g["GameName"],
                        "platform": platform,
                        "cover": cover_uri,
                        "name": t_obj["name"],
                        "description": t_obj["description"],
                        "icon": icon_uri,
                        "grade": grade,
                        "unlockTime": unlock_time,
                        "globalPercent": pct,
                    })

                if unlocked and pct is not None:
                    rarest_unlocks.append({
                        "gameId": pgid,
                        "apiName": t_obj["apiName"],
                        "gameName": g["GameName"],
                        "platform": platform,
                        "name": t_obj["name"],
                        "description": t_obj["description"],
                        "icon": icon_uri,
                        "grade": grade,
                        "unlockTime": unlock_time,
                        "globalPercent": pct,
                    })

            total_cnt = len(trophies) if trophies else (g["TotalAchievements"] or 0)
            unlocked_cnt = sum(1 for t in trophies if t["unlocked"]) if trophies else (g["AchievementsUnlocked"] or 0)
            pct_complete = round((unlocked_cnt / float(total_cnt)) * 100.0, 1) if total_cnt > 0 else 0.0

            synthetic_platinum = False
            if total_cnt > 0 and unlocked_cnt == total_cnt and not has_explicit_plat_unlocked:
                synthetic_platinum = True
                g_grades["platinum"] += 1
                grade_totals["platinum"] += 1

            total_trophies += total_cnt
            total_unlocked += unlocked_cnt

            # Advisor: started (0 < unlocked < total) and unstarted (unlocked == 0) games
            if total_cnt > 0 and unlocked_cnt < total_cnt:
                target_bucket = advisor_started if unlocked_cnt > 0 else advisor_unstarted
                for t_obj in trophies:
                    if not t_obj["unlocked"] and t_obj["grade"] != "platinum":
                        target_bucket.append({
                            "gameId": pgid,
                            "gameName": g["GameName"],
                            "platform": platform,
                            "name": t_obj["name"],
                            "description": t_obj["description"],
                            "icon": t_obj["icon"],
                            "grade": t_obj["grade"],
                            "globalPercent": t_obj["globalPercent"],
                        })

            games_out.append({
                "id": pgid,
                "name": g["GameName"],
                "provider": provider,
                "platform": platform,
                "providerGameId": g["ProviderGameId"],
                "cover": cover_uri,
                "hero": hero_uri,
                "unlocked": unlocked_cnt,
                "total": total_cnt,
                "percent": pct_complete,
                "grades": g_grades,
                "allGrades": g_all_grades,
                "hasPlatinum": g_grades["platinum"] > 0,
                "syntheticPlatinum": synthetic_platinum,
                "lastUnlock": last_unlock_utc,
                "playtimeSeconds": playtime_map.get(str(pgid).lower(), 0),
                "trophies": trophies,
            })

        conn.close()
    finally:
        shutil.rmtree(tmp_dir, ignore_errors=True)

    points = (
        grade_totals["bronze"] * 15
        + grade_totals["silver"] * 30
        + grade_totals["gold"] * 90
        + grade_totals["platinum"] * 300
    )
    ps5_level = calc_ps5_level(points)

    started_games = [x for x in games_out if x["unlocked"] > 0]
    completed_games = [x for x in games_out if x["total"] > 0 and x["unlocked"] == x["total"]]
    avg_completion = (
        round(sum(x["percent"] for x in started_games) / float(len(started_games)), 1)
        if started_games
        else 0.0
    )

    recent_unlocks.sort(key=lambda x: x["unlockTime"] or "", reverse=True)
    rarest_unlocks.sort(key=lambda x: (x["globalPercent"], 0 if x["grade"] == "platinum" else 1))
    advisor_started.sort(
        key=lambda x: (x["globalPercent"] if x["globalPercent"] is not None else -1.0),
        reverse=True,
    )
    advisor_unstarted.sort(
        key=lambda x: (x["globalPercent"] if x["globalPercent"] is not None else -1.0),
        reverse=True,
    )

    payload = {
        "generatedUtc": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "playtimeUpdatedUtc": playtime_updated_utc,
        "portable": bool(args.portable),
        "profile": {
            "username": cfg["username"],
            "country": cfg["country"],
            "countryName": cfg["countryName"],
            "countryFlag": cfg["countryFlag"],
            "level": ps5_level["level"],
            "levelProgress": ps5_level["progressPercent"],
            "pointsIntoLevel": ps5_level["pointsIntoLevel"],
            "pointsForNextLevel": ps5_level["pointsForNextLevel"],
            "pointsToNextLevel": ps5_level["pointsToNextLevel"],
            "points": points,
            "grades": grade_totals,
            "totalTrophies": sum(grade_totals.values()),
            "totalAvailable": total_trophies,
            "totalUnlocked": total_unlocked,
            "gamesCount": len(games_out),
            "gamesStarted": len(started_games),
            "gamesCompleted": len(completed_games),
            "avgCompletion": avg_completion,
        },
        "recentUnlocks": recent_unlocks[:24],
        "rarestUnlocks": rarest_unlocks[:12],
        "advisor": advisor_started[:60],
        "advisorUnstarted": advisor_unstarted[:60],
        "games": games_out,
    }

    if args.portable:
        prune_unused_assets(assets_dir, copied_cache.values())

    out_js = target_dir / "data.js"
    with open(out_js, "w", encoding="utf-8", newline="\n") as f:
        f.write("window.TROPHY_DATA = ")
        json.dump(payload, f, ensure_ascii=False, separators=(",", ":"))
        f.write(";\n")

    community_json = OUT_DIR / "community_data.json"
    community_js = target_dir / "community_data.js"
    if not community_json.is_file():
        community_data = {"psnp": {"trophies": {}, "gameUrls": {}, "gameInfo": {}}, "ranks": {"latest": {}, "history": []}}
        with open(community_json, "w", encoding="utf-8", newline="\n") as f:
            json.dump(community_data, f, ensure_ascii=False, indent=2)
            f.write("\n")
    else:
        with open(community_json, "r", encoding="utf-8") as f:
            community_data = json.load(f)
    if args.portable:
        remove_private_steam_profile_links(community_data)
    with open(community_js, "w", encoding="utf-8", newline="\n") as f:
        f.write("window.TROPHY_COMMUNITY = ")
        json.dump(community_data, f, ensure_ascii=False, separators=(",", ":"))
        f.write(";\n")

    print(
        f"Exported {len(games_out)} games ({len(started_games)} started, {len(completed_games)} 100%) | "
        f"Unlocked: {total_unlocked}/{total_trophies} | "
        f"P={grade_totals['platinum']} G={grade_totals['gold']} S={grade_totals['silver']} B={grade_totals['bronze']} | "
        f"PS5 Level {ps5_level['level']} ({points} pts)"
    )
    for sg in [x for x in games_out if x["provider"] == "ShadPS4"]:
        print(f"  [{sg['platform']}] {sg['name']}: {sg['unlocked']}/{sg['total']} (cover={'yes' if sg['cover'] else 'no'})")


if __name__ == "__main__":
    main()
