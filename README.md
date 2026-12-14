# Playnite Trophy Dashboard (Trophy Hub)

Ein lokales, plattformübergreifendes Trophy- & Achievement-Dashboard im PSNProfiles-/PS5-Stil auf Basis der Playnite-Datenbank. Läuft lokal mit automatischer Speicherung und veröffentlicht auf Wunsch eine statische Read-Only-Version für GitHub Pages.

- **Live-Demo (Read-Only):** https://tehzap.github.io/TrophyDashboard/

---

## Features

- **Plattformübergreifendes PS5-Level:** Berechnet Punkte, Level (1–999) und Fortschritt exakt nach der aktuellen Sony-PS5-Level-Formel (Platin / 100 %, Gold, Silber, Bronze) über Steam, PS5, PS4, Switch 2 & weitere Playnite-Quellen.
- **Übersicht & Trophy Log:** Platin-/100 %-Regal, zuletzt aktive Spiele, *Fast auf 100 %*, automatische Profil-Meilensteine, seltenste Trophäen sowie ein vollständiges chronologisches **Trophy Log** mit Klick-Sprung + Highlight direkt zur jeweiligen Trophäe im Spiel.
- **Trophy Advisor:** Listet die häufigsten noch offenen Erfolge zuerst (getrennt nach begonnenen und ungestarteten Spielen).
- **Spiele & Modals:** Filter nach Plattform/Status, Sortierung (inkl. *Meiste Spielzeit*), Suche & Sortierung innerhalb der Spielansicht, quadratische Cover (auch Hochformat-Cover werden unterstützt), Hero-Hintergrundbild, Timeline (*Erste/Letzte Trophäe*, *Platin/Gap*, *Spielzeit*). Bei Datumssortierung zeigt jede weitere Trophäe die vergangene Zeit seit der ersten des Spiels. Die PSNProfiles-**100%-Rarity** erscheint als Trophäen-Badge an der Spielkarte; bei selbst erreichten 100 % ist sie farbig, sonst dezent ausgegraut.
- **Statistiken (mit Drag-to-Zoom):** Donut-Diagramme (Plattformen, Trophäen, Punkte, Seltenheit, Komplettierung, Spielzeit), Monatsaktivität, Trophäen-Progression, **Level-Verlauf**, **DE- & Welt-Rang-Verlauf** sowie Aktivität nach Uhrzeit und Wochentag.
- **PSNProfiles & SteamHunters Sync:**
  - Speichert First/Latest Achievers pro Trophäe sowie deine **DE- und Welt-Leaderboard-Platzierung** in `community_data.json`.
  - **1-Klick-Bookmarklet** (*„Ans Dashboard senden“*): sendet geöffnete PSNProfiles-/SteamHunters-Seiten per Knopfdruck direkt an den lokalen Server (`/api/inbox`).
  - PSNProfiles-Trophäenseiten aktualisieren zusätzlich die spielweiten Werte **Game Owners**, **Platinum Achievers**, **Average Completion** und **100% Completed**. Der Trophy-Guide wird einmalig über die PSNProfiles-Spielseite importiert. Die Banderole zeigt den Zeitpunkt der letzten Spielinfo-Aktualisierung.
  - Ein Klick auf **100% Completed** zeigt den Verlauf der Abschlusszahl und ihres Anteils. Vollständige PSNProfiles-Imports speichern ab jetzt maximal einen Messpunkt pro Spiel und UTC-Tag; ältere Daten werden nicht rückwirkend erfunden.
  - **Fly Chromium-Sync:** Ruft gespeicherte Trophäen- und Spielseiten über den verifizierten Chromium-Service ab und übernimmt Achievers, Seltenheit, Spielstatistiken sowie den Guide-Link.
  - Der Fortschritt zählt Trophäenseiten und Spielseiten zusammen. Beim Aktualisieren bleiben vorhandene Verläufe und nicht neu gelieferte Spielinfos erhalten.
  - **Updates-Tab:** Konfiguriert den Fly-API-Token lokal im Browser, aktualisiert Community-Daten auf Klick und zeigt fällige Stände sowie den manuellen **Playnite-Spielzeiten-Sync**.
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
  Führt `export_dashboard.py` aus, aktualisiert dabei auch Playnite-Cover (einschließlich Bilddateien ohne passende Dateiendung), startet `dashboard_server.py` auf `http://127.0.0.1:8765` und öffnet das Dashboard im Browser. Der Server beendet sich automatisch über den Tab-Watchdog, sobald alle Dashboard-Tabs geschlossen werden.
- **Spielzeiten aktualisieren:** **Playnite schließen**, im Dashboard den Reiter **Updates** öffnen und **„Spielzeiten synchronisieren“** klicken (`POST /api/sync-playtime` liest `library/games.db` über `LiteDB.dll` in `playtime_cache.json`).
- **Community-Daten aktualisieren:** Im Updates-Tab die Fly-API-URL und den API-Token eintragen, Zugang speichern und **„Gespeicherte Seiten abrufen“** oder **„Länder- und Weltrang abrufen“** klicken. Die API-Zugangsdaten bleiben im lokalen Browser.
- **Auf GitHub Pages veröffentlichen:** Doppelklick auf `publish_pages.bat`  
  Baut eine portable Version (`--portable`, inkl. kopierter Covers/Icons unter `assets/`) in `.gh-pages-cache/`, prüft per **Privacy-Gate**, dass keine lokalen Pfade oder `steamId64` enthalten sind, und pusht inkrementell auf den Branch `gh-pages`. Eigene SteamHunters-Profillinks mit numerischer Steam-ID werden nur aus der portablen Ausgabe entfernt; die lokalen Community-Daten bleiben unverändert.

---

## Projektstruktur

| Datei | Zweck |
|---|---|
| `index.html` | Vollständiges Frontend (lokaler Edit-Modus + automatischer Web-Read-Only-Modus) |
| `export_dashboard.py` | Liest `achievement_cache.db`, `config.json` & `playtime_cache.json` und erzeugt `data.js` (`--portable` für `assets/`) |
| `dashboard_server.py` | Lokaler HTTP-Server (`127.0.0.1:8765`) für `/local-asset`, `/api/community`, `/api/inbox`, `/api/sync-playtime` & Tab-Watchdog |
| `open_dashboard.bat` | Startet Export + lokalen Server und öffnet das Dashboard |
| `publish_pages.py` / `.bat` | Baut die portable Web-Version in `.gh-pages-cache/` und pusht sie auf `gh-pages` |
| `config.example.json` | Neutrale Konfigurationsvorlage (lokal als `config.json` verwenden) |
| `data.js` | Exportierte Playnite-Spiele, Trophäen und Spielzeiten (`window.TROPHY_DATA`) |
| `community_data.json` / `.js` | Gespeicherte PSNProfiles-/SteamHunters-Rankings und Leaderboard-Verlauf |
| `playtime_cache.json` | Zwischengespeicherte Playnite-Spielzeiten (Sekunden pro Spiel-UUID) |
| `avatar.png` | Profilbild für die Hero-Ansicht |

## Lokale Tests

Lokal vorhandene Tests liegen im ignorierten Ordner `tests/`. Python-Tests starten mit `py -m unittest discover -s tests`; die Browser-Tests benötigen Selenium und Geckodriver, der archivierte Automatik-Test zusätzlich den lokalen Ordner `local-ranking-automation/`. Der Go-Test startet mit `py tests\run_go_tests.py` und benötigt Go; der Starter bindet ihn über ein Go-Overlay ein, ohne Dateien im Service-Ordner abzulegen.

## Gehostete Profil-API

- [Konzept](docs/profile-api-concept.md) für einen eigenständigen Webdienst mit PSNProfiles, SteamHunters und sichtbarem Chromium.
- [Fly.io-Ein-Container-Deployment](services/profile-api/README.md#flyio-single-container-deployment) für API, sichtbares Chromium und passwortgeschützten Browserzugang.
- [Trophäen-, Spiel- und Rangdaten auf Anfrage](services/profile-api/README.md#dashboard-anbindung) mit manueller Verifizierung und lokalem oder entferntem Chromium.
