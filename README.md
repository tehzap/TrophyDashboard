# Playnite Trophy Dashboard (Trophy Hub)

Ein lokales, plattformübergreifendes Trophy- & Achievement-Dashboard im PSNProfiles-/PS5-Stil auf Basis der Playnite-Datenbank. Läuft lokal mit automatischer Speicherung und veröffentlicht auf Wunsch eine statische Read-Only-Version für GitHub Pages.

- **Live-Demo (Read-Only):** https://tehzap.github.io/TrophyDashboard/

---

## Features

- **Plattformübergreifendes PS5-Level:** Berechnet Punkte, Level (1–999) und Fortschritt nach der Sony-PS5-Level-Formel (Platin / 100 %, Gold, Silber, Bronze) über Steam, PlayStation, Switch & weitere Playnite-Quellen.
- **Übersicht & Trophy Log:** Platin-/100 %-Regal, zuletzt aktive Spiele, *Fast auf 100 %*, automatische Profil-Meilensteine, seltenste Trophäen sowie ein chronologisches **Trophy Log** mit Direkt-Sprung & Highlight zur jeweiligen Trophäe im Spiel.
- **Trophy Advisor:** Listet die häufigsten noch offenen Erfolge zuerst (getrennt nach begonnenen und ungestarteten Spielen).
- **Spiele & Modals:** Filter nach Plattform und Status, Sortierung (inkl. *Meiste Spielzeit*), Suche & Sortierung innerhalb der Spielansicht, auf- und einklappbare DLC-/Kategorie-Gruppen (einzeln oder per *Alle einklappen*), Cover- & Hero-Hintergrundbilder sowie eine Spiel-Timeline (*Erste/Letzte Trophäe*, *Platin/Gap*, *Spielzeit*).
- **Statistiken (mit Drag-to-Zoom):** Donut-Diagramme (Plattformen, Trophäen, Punkte, Seltenheit, Komplettierung, Spielzeit), Monatsaktivität, Trophäen-Progression, **Level-Verlauf**, **Länder- & Welt-Rang-Verlauf** sowie Aktivität nach Uhrzeit und Wochentag.
- **PSNProfiles & SteamHunters Sync:**
  - Speichert First/Latest Achievers pro Trophäe, Spielstatistiken (*Game Owners*, *Platinum Achievers*, *Average Completion*, *100% Completed* inkl. Verlauf), Guide-Links sowie die **Länder- und Welt-Leaderboard-Platzierung** in `community_data.json`.
  - **1-Klick-Bookmarklet** (*„Ans Dashboard senden“*): Sendet geöffnete PSNProfiles-/SteamHunters-Seiten direkt an den lokalen Server (`/api/inbox`). Falls ein Spiel nicht eindeutig zugeordnet werden kann, lässt es sich über das geöffnete Spiel-Modal zuweisen.
  - **Chromium-Sync (optional):** Ruft gespeicherte Trophäen-, Spiel- und Leaderboard-Seiten über den enthaltenen [Profile-API-Service](services/profile-api/README.md) ab – wahlweise komplett oder getrennt nach **Trophäen**, **Spielseiten** und **Leaderboard**.
- **Automatischer Web-Read-Only-Modus:** Über `https://` oder den `--portable`-Export werden Bearbeitungsfunktionen, Updates-Tab und lokale Hinweise automatisch ausgeblendet.
- **Lokale Backups:** Vor jeder Änderung an `community_data.json` wird automatisch ein Snapshot unter `backups/` (max. 30 Versionen) angelegt.

---

## Voraussetzungen & Einrichtung

1. **Playnite** inkl. der Extension **Playnite Achievements** (`achievement_cache.db` unter `%APPDATA%\Playnite\ExtensionsData\...`).
2. **Python 3.10+** (Windows) und `git` (optional für GitHub Pages).
3. Repository klonen und `config.example.json` nach `config.json` kopieren:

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

## Nutzung

- **Lokal starten:** Doppelklick auf `open_dashboard.bat`  
  Exportiert aktuelle Playnite-Daten nach `data.js`, startet `dashboard_server.py` auf `http://127.0.0.1:8765` und öffnet das Dashboard im Browser.
- **Spielzeiten aktualisieren:** **Playnite schließen**, im Dashboard den Reiter **Updates** öffnen und **„Spielzeiten synchronisieren“** klicken (liest `library/games.db` über `LiteDB.dll` nach `playtime_cache.json`).
- **Community-Daten aktualisieren:** Im Tab **Updates** entweder Seiten per Bookmarklet/HTML-Import einspeisen oder unter **Chromium-Sync** die eigene API-URL samt Token hinterlegen und **Alles**, **Trophäen**, **Spielseiten** oder **Leaderboard** abrufen.
- **Auf GitHub Pages veröffentlichen:** Doppelklick auf `publish_pages.bat`  
  Erzeugt eine portable Version (`--portable` inkl. `assets/`), entfernt lokale Pfade sowie eigene `steamId64`-Profillinks und pusht auf den Branch `gh-pages`.

---

## Projektstruktur

| Datei / Ordner | Zweck |
|---|---|
| `index.html` | Vollständiges Frontend (lokaler Edit-Modus + Web-Read-Only-Modus) |
| `export_dashboard.py` | Liest `achievement_cache.db`, `config.json` & `playtime_cache.json` und erzeugt `data.js` |
| `dashboard_server.py` | Lokaler HTTP-Server (`127.0.0.1:8765`) für Assets, `/api/community`, `/api/inbox` & `/api/sync-playtime` |
| `open_dashboard.bat` | Startet Export + lokalen Server und öffnet das Dashboard |
| `publish_pages.py` / `.bat` | Baut die portable Web-Version in `.gh-pages-cache/` und pusht sie auf `gh-pages` |
| `config.example.json` | Neutrale Konfigurationsvorlage (lokal als `config.json` verwenden) |
| `data.js` | Exportierte Playnite-Spiele, Trophäen und Spielzeiten (`window.TROPHY_DATA`) |
| `community_data.json` / `.js` | Gespeicherte PSNProfiles-/SteamHunters-Rankings und Leaderboard-Verlauf |
| `playtime_cache.json` | Zwischengespeicherte Playnite-Spielzeiten (Sekunden pro Spiel-UUID) |
| `services/profile-api/` | Optionaler Go-Service für Chromium-gestützten Sync ([Dokumentation](services/profile-api/README.md)) |
