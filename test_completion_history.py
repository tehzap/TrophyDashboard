import importlib.util
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import unittest
import urllib.request
from pathlib import Path


SELENIUM_AVAILABLE = importlib.util.find_spec("selenium") is not None
GECKODRIVER = os.environ.get("GECKODRIVER") or shutil.which("geckodriver")
ROOT = Path(__file__).resolve().parent


@unittest.skipUnless(SELENIUM_AVAILABLE and GECKODRIVER, "Selenium and geckodriver are required")
class CompletionHistoryTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        from selenium import webdriver
        from selenium.webdriver.firefox.options import Options
        from selenium.webdriver.firefox.service import Service

        cls.temp = tempfile.TemporaryDirectory()
        folder = Path(cls.temp.name)
        try:
            for name in ("index.html", "dashboard_server.py", "export_dashboard.py", "data.js"):
                shutil.copy2(ROOT / name, folder / name)
            raw = (folder / "data.js").read_text(encoding="utf-8")
            data = json.loads(raw.split("=", 1)[1].strip().removesuffix(";"))
            cls.game_id = data["games"][0]["id"]
            cls.trophy_api = data["games"][0]["trophies"][0]["apiName"]
            cls.game_url = "https://psnprofiles.com/trophies/123-test-game"
            community = {
                "psnp": {
                    "trophies": {},
                    "gameUrls": {cls.game_id: cls.game_url},
                    "gameInfo": {cls.game_id: {
                        "sourceUrl": cls.game_url,
                        "guideUrl": "https://psnprofiles.com/guide/123-test-trophy-guide",
                        "hundredPercentCompleted": 900,
                        "hundredPercentPercent": 9,
                    }},
                },
                "ranks": {"latest": {}, "history": []},
            }
            (folder / "community_data.json").write_text(json.dumps(community), encoding="utf-8")
            (folder / "community_data.js").write_text(
                "window.TROPHY_COMMUNITY = " + json.dumps(community) + ";\n", encoding="utf-8"
            )
            with socket.socket() as sock:
                sock.bind(("127.0.0.1", 0))
                cls.port = sock.getsockname()[1]
            env = os.environ.copy()
            env["PLAYNITE_DIR"] = str(folder)
            cls.server = subprocess.Popen(
                [sys.executable, str(folder / "dashboard_server.py"), "--port", str(cls.port)],
                env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            )
            cls.base = f"http://127.0.0.1:{cls.port}"
            deadline = time.monotonic() + 10
            while True:
                try:
                    with urllib.request.urlopen(cls.base + "/api/community", timeout=1):
                        break
                except OSError:
                    if cls.server.poll() is not None or time.monotonic() >= deadline:
                        raise RuntimeError("Test dashboard server did not start")
                    time.sleep(0.1)
            options = Options()
            options.add_argument("-headless")
            cls.browser = webdriver.Firefox(service=Service(executable_path=GECKODRIVER), options=options)
            cls.browser.get(cls.base)
        except Exception:
            if hasattr(cls, "browser"):
                cls.browser.quit()
            if hasattr(cls, "server"):
                cls.server.terminate()
                cls.server.wait(timeout=10)
            cls.temp.cleanup()
            raise

    @classmethod
    def tearDownClass(cls):
        cls.browser.quit()
        cls.server.terminate()
        cls.server.wait(timeout=10)
        cls.temp.cleanup()

    def set_clock(self, timestamp):
        self.browser.execute_script("""
            const RealDate = window.__realDate || window.Date;
            window.__realDate = RealDate;
            const fixed = arguments[0];
            window.Date = class extends RealDate {
              constructor(...args) { super(...(args.length ? args : [fixed])); }
              static now() { return RealDate.parse(fixed); }
            };
        """, timestamp)

    def send_page(self, stats):
        payload = json.dumps({
            "url": self.game_url, "title": "Test Game Trophies",
            "text": stats, "html": "",
        }).encode("utf-8")
        request = urllib.request.Request(
            self.base + "/api/inbox", data=payload,
            headers={"Origin": "https://psnprofiles.com", "Content-Type": "application/json"},
            method="POST",
        )
        with urllib.request.urlopen(request, timeout=5) as response:
            self.assertEqual(response.status, 200)

    def wait_for_count(self, count):
        deadline = time.monotonic() + 12
        while time.monotonic() < deadline:
            with urllib.request.urlopen(self.base + "/api/community", timeout=2) as response:
                info = json.load(response)["psnp"]["gameInfo"][self.game_id]
            if info.get("hundredPercentCompleted") == count:
                return info
            time.sleep(0.1)
        self.fail(f"Timed out waiting for completion count {count}")

    def test_daily_history_and_incomplete_import(self):
        from selenium.webdriver.common.by import By

        self.browser.find_element(By.CSS_SELECTOR, '[data-tab="games"]').click()
        self.browser.execute_script(
            "[...document.querySelectorAll('.game-card')].find(e => e.dataset.gid === arguments[0]).click()",
            self.game_id,
        )
        toggle = self.browser.find_element(By.ID, "completionHistoryToggle")
        self.assertIn("100% Completed ↗", toggle.text)
        self.assertNotIn("Verlauf", toggle.text)
        toggle.click()
        self.assertIn("Noch keine Messpunkte", self.browser.find_element(By.ID, "completionHistory").text)

        self.set_clock("2026-02-01T10:00:00Z")
        self.send_page("10,000 GAME OWNERS 1,000 (10.00%) 100% COMPLETED")
        self.assertEqual(len(self.wait_for_count(1000)["completionHistory"]), 1)

        self.set_clock("2026-02-01T22:00:00Z")
        self.send_page("10,000 GAME OWNERS 1,200 (12.00%) 100% COMPLETED")
        history = self.wait_for_count(1200)["completionHistory"]
        self.assertEqual([(p["count"], p["percent"]) for p in history], [(1200, 12)])

        self.set_clock("2026-02-02T10:00:00Z")
        self.send_page("10,000 GAME OWNERS 1,300 100% COMPLETED")
        self.assertEqual(len(self.wait_for_count(1300)["completionHistory"]), 1)
        self.send_page("10,000 GAME OWNERS 1,400 (14.00%) 100% COMPLETED")
        history = self.wait_for_count(1400)["completionHistory"]
        self.assertEqual([(p["count"], p["percent"]) for p in history], [(1200, 12), (1400, 14)])

        self.browser.refresh()
        self.browser.find_element(By.CSS_SELECTOR, '[data-tab="games"]').click()
        self.browser.execute_script(
            "[...document.querySelectorAll('.game-card')].find(e => e.dataset.gid === arguments[0]).click()",
            self.game_id,
        )
        self.browser.find_element(By.ID, "completionHistoryToggle").click()
        self.assertEqual(len(self.browser.find_elements(By.CSS_SELECTOR, "#completionHistory svg path")), 2)
        self.assertFalse(self.browser.find_elements(By.CSS_SELECTOR, "#completionHistory details"))
        self.browser.set_window_size(1280, 900)
        for width in (1280, 375):
            with self.subTest(width=width):
                if width == 375:
                    from selenium.webdriver.support.ui import WebDriverWait

                    frame = self.browser.execute_script("""
                        const frame = document.createElement('iframe');
                        frame.src = '/';
                        frame.style.cssText = 'position:fixed;top:0;left:0;width:375px;height:850px;border:0;z-index:9999';
                        document.body.appendChild(frame);
                        return frame;
                    """)
                    self.browser.switch_to.frame(frame)
                    WebDriverWait(self.browser, 10).until(
                        lambda browser: browser.find_elements(By.CSS_SELECTOR, '[data-tab="games"]')
                    )
                    self.browser.find_element(By.CSS_SELECTOR, '[data-tab="games"]').click()
                    self.browser.execute_script(
                        "[...document.querySelectorAll('.game-card')].find(e => e.dataset.gid === arguments[0]).click()",
                        self.game_id,
                    )
                    self.browser.find_element(By.ID, "completionHistoryToggle").click()
                dimensions = self.browser.execute_script("""
                    const svg = document.querySelector('#completionHistory svg');
                    const box = svg.getBoundingClientRect();
                    return {
                      viewport: window.innerWidth, width: box.width, height: box.height,
                      clipped: [...svg.querySelectorAll('text')].some(text => {
                        const rect = text.getBoundingClientRect();
                        return rect.left < box.left - 1 || rect.right > box.right + 1;
                      }),
                    };
                """)
                self.assertEqual(dimensions["viewport"], width)
                self.assertLessEqual(dimensions["width"], 400)
                self.assertLessEqual(dimensions["height"], 195)
                self.assertFalse(dimensions["clipped"])
        self.browser.switch_to.default_content()

    def test_fly_sync_preserves_and_records_history(self):
        from selenium.webdriver.common.by import By
        from selenium.webdriver.support.ui import WebDriverWait

        self.browser.get(self.base)
        self.set_clock("2026-03-01T10:00:00Z")
        self.send_page("10,000 GAME OWNERS 2,000 (20.00%) 100% COMPLETED")
        initial = self.wait_for_count(2000)["completionHistory"]
        self.browser.refresh()
        self.browser.execute_script("""
            localStorage.setItem('trophy_profile_api_config_v1',
              JSON.stringify({base: 'https://profile-api.invalid', token: 'test-only'}));
            const originalFetch = window.fetch;
            window.fetch = (input, options) => {
              const url = String(input);
              if (!url.startsWith('https://profile-api.invalid/')) return originalFetch(input, options);
              const data = url.includes('/api/game?') ? window.__testGameInfo : {};
              return Promise.resolve(new Response(JSON.stringify(data), {
                status: 200, headers: {'Content-Type': 'application/json'}
              }));
            };
        """)
        self.browser.find_element(By.CSS_SELECTOR, '[data-tab="updates"]').click()
        bookmarklet = self.browser.find_element(By.CSS_SELECTOR, "a.bookmarklet-pill")
        self.assertTrue(bookmarklet.get_attribute("href").startswith("javascript:"))

        def sync(timestamp, count, percent):
            self.set_clock(timestamp)
            self.browser.execute_script("""
                window.__testGameInfo = {
                  sourceUrl: arguments[0], guideUrl: null,
                  hundredPercentCompleted: arguments[1], hundredPercentPercent: arguments[2]
                };
                document.getElementById('profileApiSetup').open = true;
            """, self.game_url, count, percent)
            WebDriverWait(self.browser, 10).until(
                lambda browser: (
                    browser.find_element(By.ID, "profileApiSyncBtn")
                    if browser.find_element(By.ID, "profileApiSyncBtn").is_enabled() else False
                )
            ).click()
            return self.wait_for_count(count)

        info = sync("2026-03-01T12:00:00Z", 2100, 21)
        self.assertEqual(info["guideUrl"], "https://psnprofiles.com/guide/123-test-trophy-guide")
        self.assertEqual(len(info["completionHistory"]), len(initial))
        self.assertEqual(info["completionHistory"][-1]["count"], 2100)

        info = sync("2026-03-02T10:00:00Z", 2200, None)
        self.assertEqual(info["completionHistory"][-1]["count"], 2100)
        info = sync("2026-03-02T12:00:00Z", 2300, 23)
        self.assertEqual(len(info["completionHistory"]), len(initial) + 1)
        self.assertEqual(info["completionHistory"][-1]["count"], 2300)

    def test_fly_sync_updates_saved_trophy(self):
        from selenium.webdriver.common.by import By
        from selenium.webdriver.support.ui import WebDriverWait

        with urllib.request.urlopen(self.base + "/api/community", timeout=2) as response:
            community = json.load(response)
        key = f"{self.game_id}::{self.trophy_api}"
        trophy_url = "https://psnprofiles.com/trophy/123-test-game/1-test-trophy"
        community["psnp"]["trophies"][key] = {
            "source": "psnprofiles", "sourceUrl": trophy_url,
            "firstAchievers": [], "latestAchievers": [],
        }
        request = urllib.request.Request(
            self.base + "/api/community", data=json.dumps(community).encode("utf-8"),
            headers={"Content-Type": "application/json"}, method="POST",
        )
        with urllib.request.urlopen(request, timeout=5) as response:
            self.assertEqual(response.status, 200)
        self.browser.get(self.base)
        self.browser.execute_script("""
            localStorage.setItem('trophy_profile_api_config_v1',
              JSON.stringify({base: 'https://profile-api.invalid', token: 'test-only'}));
            const originalFetch = window.fetch;
            const trophyUrl = arguments[0], gameUrl = arguments[1];
            window.fetch = (input, options) => {
              const url = String(input);
              if (!url.startsWith('https://profile-api.invalid/')) return originalFetch(input, options);
              const data = url.includes('/api/inbox?')
                ? {url: trophyUrl, title: 'Test Trophy', text: '123 Achievers', html: ''}
                : url.includes('/api/game?') ? {sourceUrl: gameUrl, gameOwners: 10000} : {};
              return Promise.resolve(new Response(JSON.stringify(data), {
                status: 200, headers: {'Content-Type': 'application/json'}
              }));
            };
        """, trophy_url, self.game_url)
        self.browser.find_element(By.CSS_SELECTOR, '[data-tab="updates"]').click()
        self.browser.execute_script("document.getElementById('profileApiSetup').open = true")
        self.browser.find_element(By.ID, "profileApiSyncBtn").click()
        WebDriverWait(self.browser, 10).until(
            lambda browser: "2/2 Seiten übernommen" in browser.find_element(By.ID, "profileApiStatus").text
        )
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            with urllib.request.urlopen(self.base + "/api/community", timeout=2) as response:
                psnp = json.load(response)["psnp"]
            if (psnp["trophies"][key].get("achievers") == 123 and
                    psnp["gameInfo"][self.game_id].get("gameOwners") == 10000):
                return
            time.sleep(0.1)
        self.fail("Updated trophy data was not persisted")


if __name__ == "__main__":
    unittest.main()
