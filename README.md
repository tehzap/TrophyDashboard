# Playnite Trophy Dashboard (Trophy Hub)

Ein lokales, plattformübergreifendes Trophy- & Achievement-Dashboard im PSNProfiles-/PS5-Stil auf Basis der Playnite-Datenbank. Läuft lokal mit automatischer Speicherung und veröffentlicht auf Wunsch eine statische Read-Only-Version für GitHub Pages.

- **Live-Demo (Read-Only):** https://tehzap.github.io/TrophyDashboard/

---

## Features

- **Plattformübergreifendes PS5-Level:** Berechnet Punkte, Level (1–999) und Fortschritt exakt nach der aktuellen Sony-PS5-Level-Formel (Platin / 100 %, Gold, Silber, Bronze) über Steam, PS5, PS4, Switch 2 & weitere Playnite-Quellen.
- **Übersicht & Trophy Log:** Platin-/100 %-Regal, zuletzt aktive Spiele, *Fast auf 100 %*, automatische Profil-Meilensteine, seltenste Trophäen sowie ein vollständiges chronologisches **Trophy Log** mit Klick-Sprung + Highlight direkt zur jeweiligen Trophäe im Spiel.
- **Trophy Advisor:** Listet die häufigsten noch offenen Erfolge zuerst (getrennt nach begonnenen und ungestarteten Spielen).
- **Spiele & Modals:** Filter nach Plattform/Status, Sortierung (inkl. *Meiste Spielzeit*), Suche & Sortierung innerhalb der Spielansicht, Hero-Hintergrundbild, Timeline (*Erste/Letzte Trophäe*, *Platin/Gap*, *Spielzeit*). Die PSNProfiles-**100%-Rarity** erscheint als Trophäen-Badge an der Spielkarte; bei selbst erreichten 100 % ist sie farbig, sonst dezent ausgegraut.
- **Statistiken (mit Drag-to-Zoom):** Donut-Diagramme (Plattformen, Trophäen, Punkte, Seltenheit, Komplettierung, Spielzeit), Monatsaktivität, Trophäen-Progression, **Level-Verlauf**, **DE- & Welt-Rang-Verlauf** sowie Aktivität nach Uhrzeit und Wochentag.
- **PSNProfiles & SteamHunters Sync:**
  - Speichert First/Latest Achievers pro Trophäe sowie deine **DE- und Welt-Leaderboard-Platzierung** in `community_data.json`.
  - **1-Klick-Bookmarklet** (*„Ans Dashboard senden“*): sendet geöffnete PSNProfiles-/SteamHunters-Seiten per Knopfdruck direkt an den lokalen Server (`/api/inbox`).
  - PSNProfiles-Trophäenseiten aktualisieren zusätzlich die spielweiten Werte **Game Owners**, **Platinum Achievers**, **Average Completion** und **100% Completed**. Der Trophy-Guide wird einmalig über die PSNProfiles-Spielseite importiert. Die Banderole zeigt den Zeitpunkt der letzten Spielinfo-Aktualisierung.
  - **Updates-Tab:** Zeigt fällige Re-Scans älterer Trophäen- und Leaderboard-Stände sowie den manuellen **Playnite-Spielzeiten-Sync**.
- **Automatischer Web-Read-Only-Modus:** Über `https://` oder den `--portable`-Export blendet das Dashboard Bearbeitungsfunktionen, Updates-Tab, Export/Import und lokale Hinweise automatisch aus.
- **Lokale Backups:** Vor jeder Änderung an `community_data.json` wird ein Snapshot unter `backups/` (max. 30 Versionen) angelegt.

---

## Voraussetzungen & Einrichtung (für eigene Nutzung)

1. **Playnite** inkl. der Extension **Playnite Achievements** (`achievement_cache.db` unter `%APPDATA%\Playnite\ExtensionsData\...`).
2. **Python 3.10+** (Windows) und `git` (optional für GitHub Pages).
3. Repo in deinen Playnite-Ordner (z. B. `%APPDATA%\Playnite\TrophyDashboard\`) klonen oder ablegen.
4. `config.example.json` nach `config.json` kopieren und anpassen:

```json
{
  "username": "DeinName",
  "country": "DE",
  "countryName": "Deutschland",
  "countryFlag": "🇩🇪",
  "steamId64": "",
  "platformOverrides": []
}
```

> `config.json` und `backups/` stehen in `.gitignore` und werden nicht ins Repository eingecheckt.

---

## Täglicher Workflow

- **Lokal starten:** Doppelklick auf `open_dashboard.bat`  
  Führt `export_dashboard.py` aus, startet `dashboard_server.py` auf `http://127.0.0.1:8765` und öffnet das Dashboard im Browser. Der Server beendet sich automatisch über den Tab-Watchdog, sobald alle Dashboard-Tabs geschlossen werden.
- **Spielzeiten aktualisieren:** **Playnite schließen**, im Dashboard den Reiter **Updates** öffnen und **„Spielzeiten synchronisieren“** klicken (`POST /api/sync-playtime` liest `library/games.db` über `LiteDB.dll` in `playtime_cache.json`).
- **Ranglisten in kleinen Batches aktualisieren:** Dashboard mit `open_dashboard.bat` starten und im Updates-Tab einmal das Bookmarklet **„Ans Dashboard senden“** in die Browser-Lesezeichenleiste ziehen. Danach im TrophyDashboard-Ordner `py refresh_rankings.py --limit 3` ausführen. Falls der `py`-Launcher nicht verfügbar ist, stattdessen den vollständigen Pfad zu `python.exe` vor `refresh_rankings.py` verwenden. Das Script öffnet bis zu drei der ältesten gespeicherten PSNProfiles-/SteamHunters-Trophäenstände sowie DE-/Welt-Ranglisten nacheinander. Auf jeder Seite das Bookmarklet anklicken und nach der Dashboard-Bestätigung im Terminal Enter drücken. Mit `--min-age-days 30` nur mindestens 30 Tage alte Stände bearbeiten; `--dry-run` zeigt die Auswahl ohne Browserstart. Das Script nutzt die vorhandene Speicherung und erkennt den Fortschritt an den aktualisierten Zeitstempeln. Neue Trophäen ohne gespeicherte Quell-URL werden nicht automatisch erraten.
- **Auf GitHub Pages veröffentlichen:** Doppelklick auf `publish_pages.bat`  
  Baut eine portable Version (`--portable`, inkl. kopierter Covers/Icons unter `assets/`) in `.gh-pages-cache/`, prüft per **Privacy-Gate**, dass keine lokalen Pfade oder `steamId64` enthalten sind, und pusht inkrementell auf den Branch `gh-pages`.

---

## Projektstruktur

| Datei | Zweck |
|---|---|
| `index.html` | Vollständiges Frontend (lokaler Edit-Modus + automatischer Web-Read-Only-Modus) |
| `export_dashboard.py` | Liest `achievement_cache.db`, `config.json` & `playtime_cache.json` und erzeugt `data.js` (`--portable` für `assets/`) |
| `dashboard_server.py` | Lokaler HTTP-Server (`127.0.0.1:8765`) für `/local-asset`, `/api/community`, `/api/inbox`, `/api/sync-playtime` & Tab-Watchdog |
| `refresh_rankings.py` | Öffnet gespeicherte Ranglisten-Quellen schrittweise im Browser und wartet auf die Übernahme per Bookmarklet |
| `open_dashboard.bat` | Startet Export + lokalen Server und öffnet das Dashboard |
| `publish_pages.py` / `.bat` | Baut die portable Web-Version in `.gh-pages-cache/` und pusht sie auf `gh-pages` |
| `config.example.json` | Neutrale Konfigurationsvorlage (lokal als `config.json` verwenden) |
| `data.js` | Exportierte Playnite-Spiele, Trophäen und Spielzeiten (`window.TROPHY_DATA`) |
| `community_data.json` / `.js` | Gespeicherte PSNProfiles-/SteamHunters-Rankings und Leaderboard-Verlauf |
| `playtime_cache.json` | Zwischengespeicherte Playnite-Spielzeiten (Sekunden pro Spiel-UUID) |
| `avatar.png` | Profilbild für die Hero-Ansicht |

## Gehostete Profil-API

- [Konzept](docs/profile-api-concept.md) für einen eigenständigen Webdienst mit PSNProfiles, SteamHunters und sichtbarem Chromium.
- [Prototyp und Deployment](services/profile-api/README.md) für den eigenständigen Node.js-Dienst mit Chromium.
- [Automatischer Import aus geöffneten Tabs](services/profile-api/README.md#verification-and-periodic-imports) mit manueller Verifizierung und lokalem oder entferntem Chromium.
