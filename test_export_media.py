import struct
import tempfile
import threading
import unittest
import urllib.request
from pathlib import Path
from unittest.mock import patch

import dashboard_server
import export_dashboard


class GameMediaTests(unittest.TestCase):
    def test_prefers_square_cover_and_keeps_landscape_hero(self):
        with tempfile.TemporaryDirectory() as temp:
            folder = Path(temp) / "game"
            folder.mkdir()
            for name, width, height in [
                ("portrait.png", 600, 900),
                ("square.png", 1024, 1024),
                ("hero.png", 1920, 1080),
            ]:
                (folder / name).write_bytes(b"\x89PNG\r\n\x1a\n" + b"\0" * 8 + struct.pack(">II", width, height))
            with patch.object(export_dashboard, "LIB_FILES_DIR", Path(temp)):
                cover, hero = export_dashboard.find_game_media("game")
            self.assertEqual(cover.name, "square.png")
            self.assertEqual(hero.name, "hero.png")

    def test_accepts_near_square_and_still_supports_portrait(self):
        with tempfile.TemporaryDirectory() as temp:
            folder = Path(temp) / "game"
            folder.mkdir()
            portrait = folder / "portrait.png"
            portrait.write_bytes(b"\x89PNG\r\n\x1a\n" + b"\0" * 8 + struct.pack(">II", 600, 900))
            with patch.object(export_dashboard, "LIB_FILES_DIR", Path(temp)):
                self.assertEqual(export_dashboard.find_game_media("game")[0], portrait)
                near_square = folder / "near-square.png"
                near_square.write_bytes(b"\x89PNG\r\n\x1a\n" + b"\0" * 8 + struct.pack(">II", 1260, 1142))
                self.assertEqual(export_dashboard.find_game_media("game")[0], near_square)

    def test_selects_images_without_recognized_extensions(self):
        with tempfile.TemporaryDirectory() as temp:
            folder = Path(temp) / "game"
            folder.mkdir()
            cover = folder / "cover"
            cover.write_bytes(b"\xff\xd8\xff\xc0\x00\x07\x08" + struct.pack(">HH", 1024, 1024) + b"\0" * 8)
            hero = folder / "hero.unrecognized"
            hero.write_bytes(b"\x89PNG\r\n\x1a\n" + b"\0" * 8 + struct.pack(">II", 1920, 1080))
            (folder / "not-an-image").write_text("not an image", encoding="utf-8")
            with patch.object(export_dashboard, "LIB_FILES_DIR", Path(temp)):
                self.assertEqual(export_dashboard.find_game_media("game"), (cover, hero))

            assets = Path(temp) / "assets"
            rel = export_dashboard.resolve_asset_uri(cover, True, "covers", assets, {})
            self.assertTrue(rel.endswith(".jpg"))
            self.assertEqual((Path(temp) / rel).read_bytes(), cover.read_bytes())
            rel = export_dashboard.resolve_asset_uri(hero, True, "heroes", assets, {})
            self.assertTrue(rel.endswith(".png"))
            self.assertEqual((Path(temp) / rel).read_bytes(), hero.read_bytes())

    def test_server_identifies_extensionless_images_by_content(self):
        with tempfile.TemporaryDirectory() as temp:
            image = Path(temp) / "cover"
            image.write_bytes(b"\xff\xd8" + b"\0" * 20)
            with patch.object(dashboard_server, "PLAYNITE_DIR", Path(temp)):
                server = dashboard_server.DashboardServer(
                    ("127.0.0.1", 0), dashboard_server.DashboardHandler
                )
                thread = threading.Thread(target=server.serve_forever)
                thread.start()
                try:
                    with urllib.request.urlopen(
                        f"http://127.0.0.1:{server.server_port}/local-asset?rel=cover"
                    ) as response:
                        self.assertEqual(response.headers.get_content_type(), "image/jpeg")
                        self.assertEqual(response.read(), image.read_bytes())
                finally:
                    server.shutdown()
                    thread.join()
                    server.server_close()


if __name__ == "__main__":
    unittest.main()
