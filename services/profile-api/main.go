package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	_ "github.com/mattn/go-sqlite3"
)

const defaultCacheSeconds = 60
const staleRetention = 6 * time.Hour

type lookupError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter int
}

func (e *lookupError) Error() string { return e.Message }

func fail(status int, code, message string) *lookupError {
	return &lookupError{Status: status, Code: code, Message: message}
}

type profile struct {
	Source    string `json:"source"`
	ID        string `json:"id"`
	SourceURL string `json:"sourceUrl"`
}

var (
	psnIDPattern   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{2,15}$`)
	steamIDPattern = regexp.MustCompile(`^[0-9]{17}$`)
	pageIDPattern  = regexp.MustCompile(`(?i)^[a-f0-9-]{1,64}$`)
	chromeIDPath   = regexp.MustCompile(`(?i)^/devtools/browser/[a-f0-9-]{1,64}$`)
	steamPath      = regexp.MustCompile(`^/(id/[A-Za-z0-9_-]+|profiles/[0-9]{17})(/games)?/?$`)
	integerValue   = regexp.MustCompile(`^#?\s*\d[\d,]*$`)
	integerFormat  = regexp.MustCompile(`^\d+$|^\d{1,3}(?:,\d{3})+$`)
	metricLabel    = regexp.MustCompile(`^[a-z][a-z\s]{1,39}$`)
)

func resolveProfile(env map[string]string, source, id string) (profile, *lookupError) {
	valid := (source == "psnprofiles" && psnIDPattern.MatchString(id)) ||
		(source == "steamhunters" && steamIDPattern.MatchString(id))
	if !valid {
		return profile{}, fail(400, "INVALID_PROFILE", "Supply a valid profile ID.")
	}
	setting := "ENABLE_PSNPROFILES"
	profileURL := "https://psnprofiles.com/" + id
	if source == "steamhunters" {
		setting = "ENABLE_STEAMHUNTERS"
		profileURL = "https://steamhunters.com/profiles/" + id
	}
	if value := env[setting]; value != "" && value != "true" {
		return profile{}, fail(503, "SOURCE_DISABLED", "Live access has not been enabled for this source.")
	}
	return profile{Source: source, ID: id, SourceURL: profileURL}, nil
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type errorEnvelope struct {
	Error apiError `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeFailure(w http.ResponseWriter, status int, code, message string, retryAfter int) {
	if retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	}
	writeJSON(w, status, errorEnvelope{Error: apiError{Code: code, Message: message}})
}

type snapshot struct {
	Source    string         `json:"source"`
	SourceURL string         `json:"sourceUrl"`
	FetchedAt time.Time      `json:"fetchedAt"`
	Freshness string         `json:"freshness"`
	Data      map[string]any `json:"data"`
}

type result struct {
	Snapshot *snapshot
	Error    *lookupError
}

type cacheEntry struct {
	Expires int64
	Value   snapshot
}

type importer struct {
	env                map[string]string
	db                 *sql.DB
	freshFor           time.Duration
	retainFor          time.Duration
	pageDelay          time.Duration
	pageMu             sync.Mutex
	lastPageNavigation time.Time
	pendingPages       map[string]string
	challengePageURL   string
	activeMu           sync.Mutex
	active             *activeImport
	statusMu           sync.Mutex
	targets            []*assistedTarget
	configured         map[string]*assistedTarget
}

type activeImport struct {
	key    string
	done   chan struct{}
	result result
}

type assistedTarget struct {
	Label       string
	Profile     *profile
	Status      string
	Detail      string
	LastRead    string
	Initialised bool
}

func newImporter(env map[string]string) (*importer, error) {
	seconds := defaultCacheSeconds
	requested := env["PROFILE_CACHE_SECONDS"]
	if requested == "" {
		requested = env["ASSISTED_SYNC_SECONDS"]
	}
	if n, err := strconv.Atoi(requested); err == nil && n > 0 && n <= 2147483 {
		seconds = n
	}
	dbPath := env["PROFILE_DB_PATH"]
	if dbPath == "" {
		dbPath = "profile-api.sqlite"
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0750); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite3", dbPath+"?_busy_timeout=5000&_journal_mode=WAL")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS snapshots (key TEXT PRIMARY KEY, expires INTEGER NOT NULL, payload TEXT NOT NULL)`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS pages (url TEXT PRIMARY KEY, fetched_at INTEGER NOT NULL, expires INTEGER NOT NULL, payload TEXT NOT NULL)`); err != nil {
		_ = db.Close()
		return nil, err
	}
	pageDelay := 2500 * time.Millisecond
	if n, err := strconv.Atoi(env["PAGE_NAVIGATION_DELAY_MS"]); err == nil && n >= 1000 && n <= 30000 {
		pageDelay = time.Duration(n) * time.Millisecond
	}
	i := &importer{
		env: env, db: db, freshFor: time.Duration(seconds) * time.Second,
		retainFor: maxDuration(staleRetention, time.Duration(seconds)*time.Second), pageDelay: pageDelay,
		pendingPages: make(map[string]string),
		configured:   make(map[string]*assistedTarget),
	}
	for _, spec := range []struct{ source, label, key string }{
		{"psnprofiles", "PSNProfiles", "ASSISTED_PSN_ONLINE_ID"},
		{"steamhunters", "SteamHunters", "ASSISTED_STEAM_ID64"},
	} {
		id := strings.TrimSpace(env[spec.key])
		if id == "" {
			continue
		}
		t := &assistedTarget{Label: spec.label, Status: "Waiting for a profile request"}
		p, e := resolveProfile(env, spec.source, id)
		if e != nil {
			t.Status = "Check configuration"
			t.Detail = spec.key + ". " + e.Message
		} else {
			t.Profile = &p
			i.configured[cacheKey(p)] = t
		}
		i.targets = append(i.targets, t)
	}
	return i, nil
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

func cacheKey(p profile) string { return p.Source + ":" + strings.ToLower(p.ID) }

func (i *importer) lookup(p profile) result {
	key := cacheKey(p)
	now := time.Now()
	var entry cacheEntry
	var found bool
	var payload string
	err := i.db.QueryRow(`SELECT expires, payload FROM snapshots WHERE key = ? AND expires > ?`, key, now.UnixMilli()).Scan(&entry.Expires, &payload)
	if err == nil {
		found = json.Unmarshal([]byte(payload), &entry.Value) == nil
	}
	if !found && err != nil && !errors.Is(err, sql.ErrNoRows) {
		return result{Error: fail(503, "SOURCE_UNAVAILABLE", "The profile could not be read.")}
	}
	if found && now.Sub(entry.Value.FetchedAt) < i.freshFor {
		return result{Snapshot: &entry.Value}
	}
	_, _ = i.db.Exec(`DELETE FROM snapshots WHERE expires <= ?`, now.UnixMilli())
	res := i.importProfile(key, p)
	if found && entry.Expires > time.Now().UnixMilli() && res.Error != nil && res.Error.Code != "PROFILE_PRIVATE" && res.Error.Code != "NOT_FOUND" {
		entry.Value.Freshness = "stale"
		return result{Snapshot: &entry.Value}
	}
	return res
}

func (i *importer) importProfile(key string, p profile) result {
	i.activeMu.Lock()
	if i.active != nil {
		active := i.active
		if active.key == key {
			i.activeMu.Unlock()
			<-active.done
			return active.result
		}
		i.activeMu.Unlock()
		e := fail(503, "LOOKUP_BUSY", "A profile import is in progress.")
		e.RetryAfter = 2
		return result{Error: e}
	}
	active := &activeImport{key: key, done: make(chan struct{})}
	i.active = active
	i.activeMu.Unlock()

	active.result = i.importOne(p)
	i.activeMu.Lock()
	i.active = nil
	close(active.done)
	i.activeMu.Unlock()
	return active.result
}

func (i *importer) importOne(p profile) result {
	if i.env["ASSISTED_CDP_HOST"] == "" {
		return result{Error: fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser is unavailable.")}
	}
	evidence, e := readOpenProfile(i.env["ASSISTED_CDP_HOST"], i.env["ASSISTED_CDP_PORT"], p)
	if e != nil {
		if e.Code == "PROFILE_PRIVATE" || e.Code == "NOT_FOUND" {
			_, _ = i.db.Exec(`DELETE FROM snapshots WHERE key = ?`, cacheKey(p))
		}
		i.updateTarget(p, nil, e)
		return result{Error: e}
	}
	data, e := extractProfile(p, evidence)
	if e != nil {
		i.updateTarget(p, nil, e)
		return result{Error: e}
	}
	stamp := time.Now().UTC()
	s := snapshot{Source: p.Source, SourceURL: p.SourceURL, FetchedAt: stamp, Freshness: "fresh", Data: data}
	encoded, err := json.Marshal(s)
	if err != nil {
		return result{Error: fail(503, "SOURCE_UNAVAILABLE", "The profile could not be read.")}
	}
	_, err = i.db.Exec(`INSERT OR REPLACE INTO snapshots(key, expires, payload) VALUES(?, ?, ?)`, cacheKey(p), stamp.Add(i.retainFor).UnixMilli(), string(encoded))
	if err != nil {
		return result{Error: fail(503, "SOURCE_UNAVAILABLE", "The profile could not be read.")}
	}
	i.updateTarget(p, &s, nil)
	return result{Snapshot: &s}
}

func (i *importer) updateTarget(p profile, s *snapshot, e *lookupError) {
	t := i.configured[cacheKey(p)]
	if t == nil {
		return
	}
	i.statusMu.Lock()
	defer i.statusMu.Unlock()
	if e == nil {
		t.Initialised = true
		t.Status = "Imported"
		t.LastRead = s.FetchedAt.Format(time.RFC3339)
		t.Detail = ""
		return
	}
	switch e.Code {
	case "PROFILE_TAB_REQUIRED":
		if !t.Initialised {
			if err := openVisibleProfile(i.env["ASSISTED_CDP_HOST"], p.SourceURL, i.env["ASSISTED_CDP_PORT"]); err != nil {
				t.Status = "Chromium unavailable"
				t.Detail = "Check that the Chromium container is running and reachable."
				return
			}
			t.Initialised = true
		}
		t.Status = "Open or verify the profile"
		t.Detail = "In Chromium, open the profile tab if it is closed. Complete any verification the site displays, then retry the request."
	case "PROFILE_TAB_NOT_READY":
		t.Initialised = true
		t.Status = "Waiting for the profile"
		t.Detail = "Complete any verification in Chromium, then retry the request."
	default:
		t.Status = "Import unavailable"
		t.Detail = e.Message
		if e.Code == "PROFILE_PRIVATE" || e.Code == "NOT_FOUND" {
			t.LastRead = ""
		}
	}
}

func (i *importer) status() (int, []map[string]any) {
	i.statusMu.Lock()
	defer i.statusMu.Unlock()
	seconds := int(i.freshFor / time.Second)
	items := make([]map[string]any, 0, len(i.targets))
	for _, t := range i.targets {
		item := map[string]any{"label": t.Label, "status": t.Status}
		if t.Detail != "" {
			item["detail"] = t.Detail
		}
		if t.LastRead != "" {
			item["lastRead"] = t.LastRead
		}
		items = append(items, item)
	}
	return seconds, items
}

type browserEvidence struct {
	DisplayName string `json:"displayName"`
	Stats       []struct {
		Label string `json:"label"`
		Value string `json:"value"`
	} `json:"stats"`
	Private     bool   `json:"privateProfile"`
	Missing     bool   `json:"missingProfile"`
	CountryCode string `json:"countryCode"`
}

var readProfileJS = `(input) => {
  const source=input.source,id=input.id;
  const clean=text=>(text??"").replace(/\s+/g," ").trim();
  const headings=[...document.querySelectorAll("h1, h2, [role=alert], .alert, .notice")].slice(0,12);
  const notice=[document.title,...headings.map(node=>node.innerText)].map(clean).join("\n");
  const privateProfile=/\b(?:this\s+(?:user(?:'s)?\s+)?(?:profile|account)\s+is\s+(?:probably\s+)?private|profile\s+is\s+set\s+to\s+private|private\s+profile)\b/i.test(notice);
  const missingProfile=/\b(?:profile|user|player)\s+not\s+found\b/i.test(notice);
  const priority=[...document.querySelectorAll(".profile-username, .profile-header .username, .profile-bar .username"),...document.querySelectorAll("h1")];
  const siteTitle=document.title.replace(/(?:['’]s\s+PSN\s+Profile|[-|·]\s*(?:PSNProfiles|Steam Hunters)).*$/i,"");
  const names=[...priority.slice(0,12).map(node=>clean(node.innerText)),clean(siteTitle)];
  const displayName=source==="psnprofiles"?names.find(name=>name.toLowerCase()===id.toLowerCase()):names.find(name=>name&&!/^steam hunters$/i.test(name));
  const stats=[],seen=new Set();
  const addPair=(first,second)=>{
    if(stats.length>=40)return;
    let label=clean(first).replace(/:$/,"");let value=clean(second);const number=/^#?\s*\d[\d,]*$/;
    if(number.test(label))[label,value]=[value,label];
    if(!/^[a-z][a-z\s]{1,39}$/i.test(label)||value.length>20||!number.test(value))return;
    const key=label.toLowerCase()+":"+value;if(seen.has(key))return;seen.add(key);stats.push({label,value});
  };
  let countryCode=null;
  if(source==="psnprofiles"){
    const bar=document.querySelector(".profile-bar");addPair("Trophy level",bar?.querySelector(".level-box span")?.innerText);
    for(const tier of ["platinum","gold","silver","bronze"])addPair(tier,bar?.querySelector("li."+tier)?.innerText);
    const country=[...(bar?.querySelector("#bar-country")?.classList??[])].find(name=>/^[a-z]{2}$/i.test(name));countryCode=country?.toUpperCase()??null;
    for(const anchor of document.querySelectorAll('a[href^="/leaderboard/all"]')){
      if(new URL(anchor.href).searchParams.get("h")?.toLowerCase()!==id.toLowerCase())continue;
      const label=clean(anchor.querySelector("span")?.innerText);
      if(/^(world|country) rank$/i.test(label)){const value=[...anchor.childNodes].filter(node=>node.nodeType===Node.TEXT_NODE).map(node=>node.textContent).join("");addPair(label,value);}
    }
  }else{
    for(const stat of document.querySelectorAll(".banner .list-stats > li")){
      if(!stat.getClientRects().length)continue;const lines=stat.innerText.split("\n").map(clean).filter(Boolean);if(lines.length===2)addPair(...lines);
    }
    const rank=document.querySelector('.banner [title="Global points rank"]');if(rank)addPair("Global rank",rank.innerText);
  }
  const selectors=".profile-bar, #profile-bar, .profile-header, #profile-header, .profile-stats, #profile-stats";
  const found=document.querySelectorAll(selectors);const sections=found.length?[...found]:[document.querySelector("main, #content")??document.body];
  for(const section of sections.slice(0,6))for(const node of [...section.querySelectorAll("dt, tr, li, .stat, .statistic, .list-group-item, [class*=stat-]")].slice(0,100)){
    if(node.closest("[hidden], [aria-hidden=true]"))continue;
    if(node.tagName==="DT"&&node.nextElementSibling?.tagName==="DD")addPair(node.innerText,node.nextElementSibling.innerText);
    if(node.children.length===2)addPair(node.children[0].innerText,node.children[1].innerText);
    const lines=(node.innerText??"").split("\n").map(clean).filter(Boolean);if(lines.length===2)addPair(...lines);
    const icon=node.querySelector("[title], [aria-label]");if(icon)addPair(icon.getAttribute("title")??icon.getAttribute("aria-label"),node.innerText);
  }
  return {displayName:displayName?.slice(0,101),stats,privateProfile,missingProfile,countryCode};
}`

type cdpTab struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	URL  string `json:"url"`
}
type cdpReply struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type cdpClient struct {
	conn *websocket.Conn
	next int
}

func (c *cdpClient) command(method string, params any, target any) error {
	c.next++
	id := c.next
	if err := c.conn.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return err
	}
	if err := c.conn.WriteJSON(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	if err := c.conn.SetReadDeadline(time.Now().Add(6 * time.Second)); err != nil {
		return err
	}
	for {
		_, message, err := c.conn.ReadMessage()
		if err != nil {
			return err
		}
		var reply cdpReply
		if json.Unmarshal(message, &reply) != nil || reply.ID != id {
			continue
		}
		if reply.Error != nil {
			return errors.New(reply.Error.Message)
		}
		if target != nil {
			return json.Unmarshal(reply.Result, target)
		}
		return nil
	}
}

func cdpURL(endpoint, path string) string {
	u, _ := url.Parse(endpoint)
	u.Scheme = "ws"
	u.Path = path
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func withCDP(endpoint, path string, run func(*cdpClient) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, cdpURL(endpoint, path), nil)
	if err != nil {
		return err
	}
	defer conn.Close()
	return run(&cdpClient{conn: conn})
}

func browserEndpoint(host, port string) (string, error) {
	n, err := strconv.Atoi(port)
	if err != nil {
		n = 9222
	}
	if n < 1 || n > 65535 {
		return "", errors.New("invalid CDP port")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return "", err
	}
	for _, ip := range ips {
		if v4 := ip.IP.To4(); v4 != nil {
			return "http://" + net.JoinHostPort(v4.String(), strconv.Itoa(n)), nil
		}
	}
	return "", errors.New("CDP host has no IPv4 address")
}

var noRedirectClient = &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func browserVersionPath(endpoint string) (string, error) {
	deadline := time.Now().Add(20 * time.Second)
	var lastErr error
	for {
		resp, err := noRedirectClient.Get(endpoint + "/json/version")
		if err != nil {
			lastErr = err
		} else {
			var version struct {
				WebSocket string `json:"webSocketDebuggerUrl"`
			}
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				lastErr = fmt.Errorf("Chromium CDP returned HTTP %d", resp.StatusCode)
			} else if err := json.NewDecoder(resp.Body).Decode(&version); err != nil {
				lastErr = err
			} else {
				browserURL, parseErr := url.Parse(version.WebSocket)
				if parseErr == nil && chromeIDPath.MatchString(browserURL.Path) {
					resp.Body.Close()
					return browserURL.Path, nil
				}
				lastErr = errors.New("Chromium CDP returned an invalid browser endpoint")
			}
			resp.Body.Close()
		}
		if !time.Now().Before(deadline) {
			if lastErr == nil {
				lastErr = errors.New("Chromium CDP did not become ready")
			}
			return "", lastErr
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func openVisibleProfile(host, sourceURL, port string) error {
	endpoint, err := browserEndpoint(host, port)
	if err != nil {
		return err
	}
	browserPath, err := browserVersionPath(endpoint)
	if err != nil {
		return err
	}
	return withCDP(endpoint, browserPath, func(c *cdpClient) error {
		return c.command("Target.createTarget", map[string]any{"url": sourceURL}, nil)
	})
}

func readOpenProfile(host, port string, p profile) (*browserEvidence, *lookupError) {
	target, _ := url.Parse(p.SourceURL)
	path := strings.TrimSuffix(target.Path, "/")
	endpoint, err := browserEndpoint(host, port)
	if err != nil {
		return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser is unavailable.")
	}
	if _, err := browserVersionPath(endpoint); err != nil {
		return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser is unavailable.")
	}
	resp, err := noRedirectClient.Get(endpoint + "/json/list")
	if err != nil {
		return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser is unavailable.")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser is unavailable.")
	}
	var tabs []cdpTab
	if json.NewDecoder(resp.Body).Decode(&tabs) != nil {
		return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser is unavailable.")
	}
	matched := false
	for _, tab := range tabs {
		if tab.Type != "page" || !pageIDPattern.MatchString(tab.ID) {
			continue
		}
		u, err := url.Parse(tab.URL)
		if err != nil || u.Scheme+"://"+u.Host != target.Scheme+"://"+target.Host {
			continue
		}
		currentPath := strings.TrimSuffix(u.Path, "/")
		steamRoute := p.Source == "steamhunters" && steamPath.MatchString(u.Path)
		if currentPath != path && !steamRoute {
			continue
		}
		expressionArgs, _ := json.Marshal(map[string]string{"source": p.Source, "id": p.ID, "origin": target.Scheme + "://" + target.Host, "path": path})
		steamRegex, _ := json.Marshal(steamPath.String())
		expression := "(() => { const input=" + string(expressionArgs) + `; if(location.origin!==input.origin)return null; const exact=location.pathname.replace(/\/$/,"")===input.path; const steamId=document.documentElement.dataset.steamid; const steamProfile=input.source==="steamhunters"&&new RegExp(` + string(steamRegex) + `).test(location.pathname); if(steamProfile&&steamId&&steamId!==input.id)return null; if(!exact&&!(steamProfile&&steamId===input.id))return null; return (` + readProfileJS + ")(input); })()"
		var evidence *browserEvidence
		err = withCDP(endpoint, "/devtools/page/"+tab.ID, func(c *cdpClient) error {
			var frame struct {
				FrameTree struct {
					Frame struct {
						ID string `json:"id"`
					} `json:"frame"`
				} `json:"frameTree"`
			}
			if err := c.command("Page.getFrameTree", map[string]any{}, &frame); err != nil {
				return err
			}
			var world struct {
				ContextID int `json:"executionContextId"`
			}
			if err := c.command("Page.createIsolatedWorld", map[string]any{"frameId": frame.FrameTree.Frame.ID}, &world); err != nil {
				return err
			}
			var evaluation struct {
				Result struct {
					Value json.RawMessage `json:"value"`
				} `json:"result"`
				Exception json.RawMessage `json:"exceptionDetails"`
			}
			if err := c.command("Runtime.evaluate", map[string]any{"contextId": world.ContextID, "expression": expression, "returnByValue": true}, &evaluation); err != nil {
				return err
			}
			if len(evaluation.Exception) > 0 || len(evaluation.Result.Value) == 0 || string(evaluation.Result.Value) == "null" {
				return nil
			}
			var result browserEvidence
			if err := json.Unmarshal(evaluation.Result.Value, &result); err != nil {
				return err
			}
			evidence = &result
			return nil
		})
		if err != nil {
			continue
		}
		if evidence == nil {
			continue
		}
		matched = true
		if evidence.Private {
			return nil, fail(403, "PROFILE_PRIVATE", "The source reports a private profile.")
		}
		if evidence.Missing {
			return nil, fail(404, "NOT_FOUND", "Profile not found.")
		}
		if evidence.DisplayName != "" && len(evidence.Stats) > 0 {
			return evidence, nil
		}
	}
	if !matched {
		return nil, fail(409, "PROFILE_TAB_REQUIRED", "Open the requested profile in the visible browser.")
	}
	return nil, fail(409, "PROFILE_TAB_NOT_READY", "Wait until the visible browser shows the profile, then import it.")
}

type metricSpec struct {
	labels []string
	min    int64
}

var metrics = map[string]map[string]metricSpec{
	"psnprofiles": {
		"trophyLevel": {[]string{"level", "trophy level"}, 1}, "platinum": {[]string{"platinum", "platinum trophies"}, 0},
		"gold": {[]string{"gold", "gold trophies"}, 0}, "silver": {[]string{"silver", "silver trophies"}, 0}, "bronze": {[]string{"bronze", "bronze trophies"}, 0},
		"worldRank": {[]string{"world rank", "world ranking", "global rank"}, 1}, "countryRank": {[]string{"country rank", "country ranking", "national rank"}, 1},
	},
	"steamhunters": {"achievementCount": {[]string{"achievements", "achievements unlocked", "unlocked achievements"}, 0}, "completedGameCount": {[]string{"completed games", "games completed", "perfect games"}, 0}, "rank": {[]string{"rank", "world rank", "global rank", "leaderboard rank"}, 1}},
}

func parseInteger(text string, min int64) *int64 {
	value := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "#"))
	if !integerFormat.MatchString(value) {
		return nil
	}
	parsed, err := strconv.ParseInt(strings.ReplaceAll(value, ",", ""), 10, 64)
	if err != nil || parsed < min {
		return nil
	}
	return &parsed
}

func metricValue(rows []struct {
	Label string `json:"label"`
	Value string `json:"value"`
}, spec metricSpec) *int64 {
	seen := make(map[string]*int64)
	for _, row := range rows {
		if !contains(spec.labels, strings.ToLower(row.Label)) {
			continue
		}
		value := parseInteger(row.Value, spec.min)
		key := "null"
		if value != nil {
			key = strconv.FormatInt(*value, 10)
		}
		seen[key] = value
	}
	if len(seen) != 1 {
		return nil
	}
	for _, value := range seen {
		return value
	}
	return nil
}

func contains(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}

func extractProfile(p profile, page *browserEvidence) (map[string]any, *lookupError) {
	name := strings.TrimSpace(page.DisplayName)
	if name == "" || len(name) > 100 || (p.Source == "psnprofiles" && !strings.EqualFold(name, p.ID)) {
		return nil, fail(503, "SOURCE_UNAVAILABLE", "The source profile identity could not be verified.")
	}
	values := make(map[string]*int64)
	for key, spec := range metrics[p.Source] {
		values[key] = metricValue(page.Stats, spec)
	}
	allNull := true
	for _, v := range values {
		if v != nil {
			allNull = false
		}
	}
	if allNull {
		return nil, fail(503, "SOURCE_UNAVAILABLE", "The source did not return recognizable profile statistics.")
	}
	if p.Source == "psnprofiles" {
		counts := map[string]any{"platinum": values["platinum"], "gold": values["gold"], "silver": values["silver"], "bronze": values["bronze"]}
		ranks := map[string]any{"world": values["worldRank"], "country": values["countryRank"], "countryCode": nil}
		if page.CountryCode != "" {
			ranks["countryCode"] = page.CountryCode
		}
		return map[string]any{"onlineId": p.ID, "displayName": name, "trophyLevel": values["trophyLevel"], "trophyCounts": counts, "ranks": ranks, "recentGames": nil}, nil
	}
	return map[string]any{"steamId64": p.ID, "displayName": name, "achievementCount": values["achievementCount"], "completedGameCount": values["completedGameCount"], "rank": values["rank"], "recentGames": nil}, nil
}

func makeStatusPage(i *importer) []byte {
	seconds, targets := i.status()
	var rows strings.Builder
	for _, item := range targets {
		rows.WriteString("<li><h2>" + template.HTMLEscapeString(fmt.Sprint(item["label"])) + "</h2><strong>" + template.HTMLEscapeString(fmt.Sprint(item["status"])) + "</strong>")
		if detail, ok := item["detail"]; ok {
			rows.WriteString("<p>" + template.HTMLEscapeString(fmt.Sprint(detail)) + "</p>")
		}
		if stamp, ok := item["lastRead"]; ok {
			value := fmt.Sprint(stamp)
			rows.WriteString(`<p>Last import <time datetime="` + template.HTMLEscapeString(value) + `">` + template.HTMLEscapeString(strings.Replace(strings.TrimSuffix(value, "Z"), "T", " ", 1)) + ` UTC</time></p>`)
		}
		rows.WriteString("</li>")
	}
	content := "<p>Set ASSISTED_PSN_ONLINE_ID or ASSISTED_STEAM_ID64 in .env to start importing.</p>"
	if rows.Len() > 0 {
		content = "<ul>" + rows.String() + "</ul>"
	}
	viewerHelp := fmt.Sprintf(`<p>Open Chromium in TrophyDashboard under <strong>Updates → Fly Chromium-Sync → Chromium öffnen</strong>. The dashboard creates a temporary %d-minute session; no separate browser login is needed.</p>`, int(browserSessionLifetime/time.Minute))
	html := fmt.Sprintf(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Profile imports</title><style>body{background:#f0f4f8;color:#18263a;font:16px/1.5 system-ui,sans-serif;margin:0}main{max-width:680px;margin:48px auto;padding:0 20px}h1{font-size:2rem;margin:0 0 12px}ul{list-style:none;padding:0;display:grid;gap:12px}li{background:white;border:1px solid #d5dfe9;border-radius:10px;padding:18px 22px}h2{margin:0 0 6px;font-size:1.15rem}p{margin:8px 0}</style></head><body><main><h1>Profile imports</h1><p>Complete any verification in Chromium and leave the profile tabs open. An API request reads the tab when the cached snapshot is missing or at least %d seconds old.</p><p>Fly Proxy may stop this Machine after inactivity, typically in about 5–10 minutes; a new request starts it again. The exact idle delay is controlled by Fly.</p>%s%s</main></body></html>`, seconds, viewerHelp, content)
	return []byte(html)
}

func (i *importer) handler(env map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		w.Header().Set("Access-Control-Max-Age", "600")
		if i.handleBrowserSession(w, r) || i.handleBrowserSessionCheck(w, r) {
			return
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != "GET" {
			w.Header().Set("Allow", "GET")
			writeFailure(w, 405, "METHOD_NOT_ALLOWED", "Use GET for this API.", 0)
			return
		}
		if r.URL.Path == "/healthz" {
			writeJSON(w, 200, map[string]any{
				"status": "ok",
				"machinePolicy": map[string]string{
					"autoStop":  "when-idle (Fly Proxy default)",
					"autoStart": "on-request",
					"idleDelay": "about 5-10 minutes; Fly Proxy checks every few minutes and the exact delay is not configurable",
				},
			})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				writeFailure(w, 405, "METHOD_NOT_ALLOWED", "Use GET for this API.", 0)
				return
			}
			if !i.authorize(w, r) {
				return
			}
			if i.handleCommunityAPI(w, r) {
				return
			}
			writeFailure(w, 404, "NOT_FOUND", "API route not found.", 0)
			return
		}
		if r.URL.Path == "/" && env["ASSISTED_CDP_HOST"] != "" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
			w.WriteHeader(200)
			_, _ = w.Write(makeStatusPage(i))
			return
		}
		match := regexp.MustCompile(`^/v1/(psnprofiles|steamhunters)/profiles/([^/]+)(/open-tab)?$`).FindStringSubmatch(r.URL.Path)
		if match == nil {
			writeFailure(w, 404, "NOT_FOUND", "API route not found.", 0)
			return
		}
		token := env["PROFILE_API_TOKEN"]
		if token == "" {
			writeFailure(w, 503, "AUTH_UNCONFIGURED", "The service token has not been configured.", 0)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeFailure(w, 401, "UNAUTHORIZED", "A valid bearer token is required.", 0)
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			writeFailure(w, 400, "INVALID_PROFILE", "Supply a valid profile ID without query parameters.", 0)
			return
		}
		p, e := resolveProfile(env, match[1], match[2])
		if e != nil {
			writeFailure(w, e.Status, e.Code, e.Message, e.RetryAfter)
			return
		}
		res := i.lookup(p)
		if res.Error != nil {
			writeFailure(w, res.Error.Status, res.Error.Code, res.Error.Message, res.Error.RetryAfter)
			return
		}
		writeJSON(w, 200, res.Snapshot)
	})
}

func (i *importer) authorize(w http.ResponseWriter, r *http.Request) bool {
	token := i.env["PROFILE_API_TOKEN"]
	if token == "" {
		writeFailure(w, 503, "AUTH_UNCONFIGURED", "The service token has not been configured.", 0)
		return false
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeFailure(w, 401, "UNAUTHORIZED", "A valid bearer token is required.", 0)
		return false
	}
	return true
}

func main() {
	env := make(map[string]string)
	for _, key := range []string{"PROFILE_CACHE_SECONDS", "PAGE_NAVIGATION_DELAY_MS", "ASSISTED_SYNC_SECONDS", "PROFILE_DB_PATH", "PROFILE_API_TOKEN", "ENABLE_PSNPROFILES", "ENABLE_STEAMHUNTERS", "ASSISTED_CDP_HOST", "ASSISTED_CDP_PORT", "ASSISTED_PSN_ONLINE_ID", "ASSISTED_STEAM_ID64"} {
		env[key] = os.Getenv(key)
	}
	i, err := newImporter(env)
	if err != nil {
		fmt.Fprintln(os.Stderr, "profile API init failed:", err)
		os.Exit(1)
	}
	defer i.db.Close()
	host := os.Getenv("HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8787"
	}
	server := &http.Server{Addr: net.JoinHostPort(host, port), Handler: i.handler(env), ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	fmt.Printf("Profile API listening on http://%s\n", server.Addr)
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fmt.Fprintln(os.Stderr, "profile API failed:", err)
		os.Exit(1)
	}
}
