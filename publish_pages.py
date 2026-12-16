"""
Build a portable, privacy-checked static version of the Playnite Trophy Dashboard
and publish it cleanly to the `gh-pages` branch without bloating `main`.
"""

import argparse
import re
import shutil
import subprocess
import sys
from datetime import datetime
from pathlib import Path


OUT_DIR = Path(__file__).resolve().parent
CACHE_DIR = OUT_DIR / ".gh-pages-cache"


def run_git(repo_dir: Path, *args: str, capture: bool = True, check: bool = True):
    cmd = ["git", "-C", str(repo_dir), *args]
    return subprocess.run(
        cmd,
        capture_output=capture,
        text=True,
        encoding="utf-8",
        check=check,
    )


def get_repo_git_config(repo_dir: Path, key: str, default: str = "") -> str:
    res = run_git(repo_dir, "config", "--get", key, check=False)
    val = (res.stdout or "").strip() if res.returncode == 0 else ""
    return val or default


def derive_pages_url(remote_url: str) -> str:
    url = (remote_url or "").strip()
    m = re.match(r"^(?:https?://github\.com/|git@github\.com:)([^/]+)/([^/]+?)(?:\.git)?/?$", url, re.I)
    if not m:
        return ""
    owner, repo = m.group(1), m.group(2)
    if repo.lower() == f"{owner.lower()}.github.io":
        return f"https://{owner}.github.io/"
    return f"https://{owner}.github.io/{repo}/"


def ensure_cache_repo(origin_url: str, author_name: str, author_email: str) -> None:
    CACHE_DIR.mkdir(parents=True, exist_ok=True)
    if not (CACHE_DIR / ".git").is_dir():
        run_git(CACHE_DIR, "init")

    cur_origin = get_repo_git_config(CACHE_DIR, "remote.origin.url")
    if not cur_origin:
        run_git(CACHE_DIR, "remote", "add", "origin", origin_url)
    elif cur_origin != origin_url:
        run_git(CACHE_DIR, "remote", "set-url", "origin", origin_url)

    run_git(CACHE_DIR, "config", "user.name", author_name)
    run_git(CACHE_DIR, "config", "user.email", author_email)
    run_git(CACHE_DIR, "config", "http.postBuffer", "524288000")

    ls_res = run_git(CACHE_DIR, "ls-remote", "--heads", "origin", "gh-pages", check=False)
    remote_exists = ls_res.returncode == 0 and bool((ls_res.stdout or "").strip())
    if remote_exists:
        run_git(CACHE_DIR, "fetch", "--depth", "1", "origin", "gh-pages", capture=False)
        run_git(CACHE_DIR, "checkout", "-B", "gh-pages", "FETCH_HEAD")
    else:
        head_ok = run_git(CACHE_DIR, "rev-parse", "--verify", "HEAD", check=False).returncode == 0
        branch_name = get_repo_git_config(CACHE_DIR, "init.defaultBranch")
        cur_branch = run_git(CACHE_DIR, "branch", "--show-current", check=False).stdout.strip()
        if not head_ok and cur_branch != "gh-pages":
            run_git(CACHE_DIR, "checkout", "--orphan", "gh-pages")
        elif head_ok and cur_branch != "gh-pages":
            has_gh = run_git(CACHE_DIR, "show-ref", "--verify", "refs/heads/gh-pages", check=False).returncode == 0
            if has_gh:
                run_git(CACHE_DIR, "checkout", "gh-pages")
            else:
                run_git(CACHE_DIR, "checkout", "--orphan", "gh-pages")
                run_git(CACHE_DIR, "rm", "-rf", "--cached", ".", check=False)


def privacy_audit(build_dir: Path) -> None:
    """Fail fast before committing/pushing if local paths or private IDs leak into web output."""
    sys.path.insert(0, str(OUT_DIR))
    steam_id = ""
    try:
        import dashboard_server
        steam_id = dashboard_server.read_local_steam_id64()
    except Exception:
        pass

    win_user = Path.home().name
    sensitive_pats = [r"[A-Za-z]:\\+Users\\+", r"[A-Za-z]:/+Users/+"]
    if win_user and len(win_user) >= 3:
        sensitive_pats.append(re.escape(win_user))
    if steam_id:
        sensitive_pats.append(re.escape(steam_id))

    for fname in ("index.html", "data.js", "community_data.js"):
        fpath = build_dir / fname
        if not fpath.is_file():
            raise FileNotFoundError(f"Expected built web file missing: {fpath}")
        txt = fpath.read_text(encoding="utf-8", errors="ignore")
        for pat in sensitive_pats:
            m = re.search(pat, txt, re.I)
            if m:
                raise RuntimeError(f"Privacy check failed: matched {pat!r} in {fname}")
        if fname == "data.js":
            if "file:///" in txt:
                raise RuntimeError("Privacy check failed: file:/// URI found in portable data.js")
            if '"steamId64"' in txt:
                raise RuntimeError("Privacy check failed: steamId64 field found in portable data.js")


def main():
    parser = argparse.ArgumentParser(description="Publish Trophy Dashboard to GitHub Pages (gh-pages branch)")
    parser.add_argument("--no-push", action="store_true", help="Build portable output into .gh-pages-cache without pushing")
    parser.add_argument("--message", "-m", default="", help="Optional git commit message")
    args = parser.parse_args()

    origin_url = get_repo_git_config(OUT_DIR, "remote.origin.url")
    if not origin_url:
        raise RuntimeError("Kein git remote 'origin' im Dashboard-Ordner gefunden.")

    author_name = get_repo_git_config(OUT_DIR, "user.name", "TrophyHub")
    author_email = get_repo_git_config(OUT_DIR, "user.email", "noreply@users.noreply.github.com")

    print("1/4 Bereite isolierten gh-pages-Cache vor...")
    ensure_cache_repo(origin_url, author_name, author_email)

    print("2/4 Exportiere portables Dashboard inkl. Assets nach .gh-pages-cache...")
    exp = subprocess.run(
        [sys.executable, str(OUT_DIR / "export_dashboard.py"), "--portable", "--out-dir", str(CACHE_DIR)],
        cwd=str(OUT_DIR),
        check=True,
    )
    if exp.returncode != 0:
        raise RuntimeError("Portable-Export fehlgeschlagen.")

    shutil.copy2(OUT_DIR / "index.html", CACHE_DIR / "index.html")
    avatar_src = OUT_DIR / "avatar.png"
    avatar_dst = CACHE_DIR / "avatar.png"
    if avatar_src.is_file():
        shutil.copy2(avatar_src, avatar_dst)
    elif avatar_dst.is_file():
        avatar_dst.unlink()

    (CACHE_DIR / ".nojekyll").write_text("", encoding="utf-8", newline="\n")

    print("3/4 Pruefe Privacy-Gate (keine lokalen Pfade / keine SteamID64)...")
    privacy_audit(CACHE_DIR)

    run_git(CACHE_DIR, "add", "-A")
    status = run_git(CACHE_DIR, "status", "--porcelain").stdout.strip()
    if status:
        msg = args.message.strip() or f"Publish Trophy Dashboard ({datetime.now().strftime('%Y-%m-%d %H:%M')})"
        run_git(CACHE_DIR, "commit", "-m", msg, capture=False)
    else:
        print("Keine Aenderungen gegenueber dem letzten gh-pages-Stand.")

    if args.no_push:
        print("4/4 --no-push aktiv: Lokaler gh-pages-Build in .gh-pages-cache abgeschlossen.")
        return

    print("4/4 Pushe gh-pages auf GitHub...")
    run_git(CACHE_DIR, "push", "-u", "origin", "gh-pages", capture=False)
    pages_url = derive_pages_url(origin_url)
    if pages_url:
        print(f"\nFertig! Sobald GitHub Pages fuer den Branch 'gh-pages' aktiviert ist, erreichbar unter:\n  {pages_url}")
    else:
        print("\nFertig! Branch 'gh-pages' erfolgreich gepusht.")


if __name__ == "__main__":
    main()
