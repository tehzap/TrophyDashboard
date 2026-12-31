package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type pageLink struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

type scrapedPage struct {
	URL       string     `json:"url"`
	Title     string     `json:"title"`
	Text      string     `json:"text"`
	HTML      string     `json:"html"`
	Links     []pageLink `json:"links,omitempty"`
	FetchedAt time.Time  `json:"fetchedAt"`
}

var (
	psnpTrophyURL         = regexp.MustCompile(`^/trophy/\d+-[^/?#]+/\d+-[^/?#]+/?$`)
	psnpGameURL           = regexp.MustCompile(`^/trophies/\d+-[^/?#]+/?$`)
	psnpGuideURL          = regexp.MustCompile(`^/guide/\d+-[^/?#]+/?$`)
	shTrophyURL           = regexp.MustCompile(`^/(?:(?:profiles/\d+|id/[A-Za-z0-9_-]+)/)?apps/\d+/achievements/\d+/users/?$`)
	leaderboardURL        = regexp.MustCompile(`^/leaderboard/all(?:/[a-z]{2})?/?$`)
	psnpDateLine          = regexp.MustCompile(`(?i)^(\d{1,2})(?:st|nd|rd|th)?\s+([A-Za-z]{3,9})\s+(\d{4})(?:[\s,]+(\d{1,2}:\d{2}(?::\d{2})?\s*(?:AM|PM)?))?$`)
	shDateLine            = regexp.MustCompile(`(?i)^(\d{1,2})\s+([A-Za-z]{3})\s+['’](\d{2})\s+@\s+(\d{1,2}):(\d{2})(?:\s*([ap]m))?$`)
	leaderboardCountryRow = regexp.MustCompile(`(?i)([\d,]+)\s+Country\s+([\d,]+)\s+World\s+(?:\[[^\]]+\]\s+)?([A-Za-z0-9_.-]{2,32})\s+([\d,]+)\s+([\d,]+)\s+Bronze\s+([\d,]+)\s+Silver\s+([\d,]+)\s+Gold\s+([\d,]+)\s+Platinum\s+([\d,]+)\s+Trophies\s+([\d,]+)\s+Points`)
	leaderboardWorldRow   = regexp.MustCompile(`(?i)([\d,]+)\s+(?:World\s+)?(?:\[[^\]]+\]\s+)?([A-Za-z0-9_.-]{2,32})\s+([\d,]+)\s+([\d,]+)\s+Bronze\s+([\d,]+)\s+Silver\s+([\d,]+)\s+Gold\s+([\d,]+)\s+Platinum\s+([\d,]+)\s+Trophies\s+([\d,]+)\s+Points`)
)

var apiPageBlockedURLPatterns = []string{
	"*://*:*/*.png*", "*://*:*/*.jpg*", "*://*:*/*.jpeg*", "*://*:*/*.gif*",
	"*://*:*/*.webp*", "*://*:*/*.avif*", "*://*:*/*.svg*", "*://*:*/*.ico*",
	"*://*:*/*.woff*", "*://*:*/*.ttf*", "*://*:*/*.otf*", "*://*:*/*.eot*",
	"*://*:*/*.mp4*", "*://*:*/*.webm*", "*://*:*/*.mov*", "*://*:*/*.mp3*",
	"*://*:*/*.m4a*", "*://*:*/*.ogg*", "*://*:*/*.wav*",
}

func canonicalSourceURL(raw string, allowed ...*regexp.Regexp) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" && strings.Contains(raw, "#") {
		return "", errors.New("url must be an HTTPS source page")
	}
	host := strings.ToLower(u.Hostname())
	if host != "psnprofiles.com" && host != "www.psnprofiles.com" && host != "steamhunters.com" && host != "www.steamhunters.com" {
		return "", errors.New("url host must be PSNProfiles or SteamHunters")
	}
	if port := u.Port(); port != "" && port != "443" {
		return "", errors.New("custom ports are not supported")
	}
	if host == "www.psnprofiles.com" {
		host = "psnprofiles.com"
	}
	if host == "www.steamhunters.com" {
		host = "steamhunters.com"
	}
	path := u.Path
	valid := false
	for _, pattern := range allowed {
		if pattern.MatchString(path) {
			valid = true
			break
		}
	}
	if !valid {
		return "", errors.New("url path is not a supported profile data page")
	}
	isPSNPPath := psnpTrophyURL.MatchString(path) || psnpGameURL.MatchString(path) || psnpGuideURL.MatchString(path) || leaderboardURL.MatchString(path)
	isSteamHuntersPath := shTrophyURL.MatchString(path)
	if (host == "psnprofiles.com" && !isPSNPPath) || (host == "steamhunters.com" && !isSteamHuntersPath) {
		return "", errors.New("url host and path do not match a supported source page")
	}
	if host == "psnprofiles.com" && strings.HasPrefix(path, "/leaderboard/") {
		for key := range u.Query() {
			if key != "page" {
				return "", errors.New("unsupported leaderboard url parameter")
			}
		}
		if value := u.Query().Get("page"); value != "" {
			if _, err := validPositiveInt(value, "page"); err != nil {
				return "", err
			}
		}
	}
	u.Scheme = "https"
	u.Host = host
	u.Path = path
	u.RawPath = ""
	u.Fragment = ""
	u.ForceQuery = false
	query := u.Query()
	if strings.HasPrefix(path, "/trophy/") || strings.HasPrefix(path, "/trophies/") || strings.HasPrefix(path, "/guide/") {
		query = nil
	}
	u.RawQuery = query.Encode()
	return u.String(), nil
}

func positiveInt(text string, min, max int64) (int64, error) {
	value, err := strconv.ParseInt(strings.ReplaceAll(strings.TrimSpace(text), ",", ""), 10, 64)
	if err != nil || value < min || value > max {
		return 0, fmt.Errorf("value must be between %d and %d", min, max)
	}
	return value, nil
}

func validPositiveInt(text, name string) (int64, error) {
	v, err := positiveInt(text, 1, 10000000)
	if err != nil {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return v, nil
}

func (i *importer) handleCommunityAPI(w http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case "/api/inbox":
		rawURL, ok := oneQueryValue(r, "url")
		if !ok {
			writeFailure(w, 400, "INVALID_URL", "Supply exactly one url query parameter.", 0)
			return true
		}
		canonical, err := canonicalSourceURL(rawURL, psnpTrophyURL, psnpGameURL, psnpGuideURL, leaderboardURL, shTrophyURL)
		if err != nil {
			writeFailure(w, 400, "INVALID_URL", err.Error(), 0)
			return true
		}
		page, e := i.readPage(canonical)
		if e != nil {
			writeLookupFailure(w, e)
			return true
		}
		writeJSON(w, 200, map[string]string{"url": page.URL, "title": page.Title, "text": page.Text, "html": page.HTML})
		return true
	case "/api/trophy":
		rawURL, ok := oneQueryValue(r, "url")
		if !ok {
			writeFailure(w, 400, "INVALID_URL", "Supply exactly one url query parameter.", 0)
			return true
		}
		canonical, err := canonicalSourceURL(rawURL, psnpTrophyURL, shTrophyURL)
		if err != nil {
			writeFailure(w, 400, "INVALID_URL", err.Error(), 0)
			return true
		}
		page, e := i.readPage(canonical)
		if e != nil {
			writeLookupFailure(w, e)
			return true
		}
		data, e := parseTrophyPage(page)
		if e != nil {
			writeLookupFailure(w, e)
			return true
		}
		if data["source"] == "psnprofiles" {
			if gameURL, ok := data["gameTrophiesUrl"].(string); ok && gameURL != "" {
				if gamePage, gameErr := i.readPage(gameURL); gameErr == nil {
					data["gameInfo"] = extractGameInfo(gamePage.Text)
				}
			}
		}
		writeJSON(w, 200, data)
		return true
	case "/api/game":
		rawURL, ok := oneQueryValue(r, "url")
		if !ok {
			writeFailure(w, 400, "INVALID_URL", "Supply exactly one url query parameter.", 0)
			return true
		}
		canonical, err := canonicalSourceURL(rawURL, psnpGameURL)
		if err != nil {
			writeFailure(w, 400, "INVALID_URL", err.Error(), 0)
			return true
		}
		page, e := i.readPage(canonical)
		if e != nil {
			writeLookupFailure(w, e)
			return true
		}
		guideURL := ""
		for _, link := range page.Links {
			if strings.HasPrefix(link.URL, "https://psnprofiles.com") {
				u, _ := url.Parse(link.URL)
				if u != nil && psnpGuideURL.MatchString(u.Path) {
					guideURL = "https://psnprofiles.com" + u.EscapedPath()
					break
				}
			}
		}
		game := extractGameInfo(page.Text)
		payload := map[string]any{
			"sourceUrl": page.URL, "guideUrl": nullableString(guideURL), "importedUtc": page.FetchedAt.UTC().Format(time.RFC3339Nano),
			"gameOwners": game.GameOwners, "platinumAchievers": game.PlatinumAchievers, "platinumPercent": game.PlatinumPercent,
			"averageCompletion": game.AverageCompletion, "hundredPercentCompleted": game.HundredPercentCompleted,
			"hundredPercentPercent": game.HundredPercentPercent,
		}
		if trophyGrades := extractPsnpGameTrophyGrades(page.HTML); len(trophyGrades) > 0 {
			payload["trophyGrades"] = trophyGrades
		}
		writeJSON(w, 200, payload)
		return true
	case "/api/leaderboard":
		data, e := i.lookupLeaderboard(r)
		if e != nil {
			writeLookupFailure(w, e)
			return true
		}
		writeJSON(w, 200, data)
		return true
	default:
		return false
	}
}

var (
	psnpTrRe          = regexp.MustCompile(`(?is)<tr\b[^>]*>(.*?)</tr>`)
	psnpTrophyLinkRe  = regexp.MustCompile(`(?is)<a\b[^>]*href=["'][^"']*/trophy/\d+-[^"']*["'][^>]*>(.*?)</a>`)
	psnpGradeAttrRe   = regexp.MustCompile(`(?is)(?:title|alt|src|class)\s*=\s*["'][^"']*\b(platinum|gold|silver|bronze)\b[^"']*["']`)
	psnpHTMLTagStrip  = regexp.MustCompile(`<[^>]+>`)
	psnpSpaceCollapse = regexp.MustCompile(`\s+`)
)

func normalizeTrophyGradeKey(name string) string {
	clean := strings.ReplaceAll(strings.ReplaceAll(name, "\u2018", "'"), "\u2019", "'")
	clean = psnpSpaceCollapse.ReplaceAllString(strings.TrimSpace(clean), " ")
	return strings.ToLower(clean)
}

func extractPsnpGameTrophyGrades(rawHTML string) map[string]string {
	if strings.TrimSpace(rawHTML) == "" {
		return nil
	}
	grades := make(map[string]string)
	for _, tr := range psnpTrRe.FindAllStringSubmatch(rawHTML, -1) {
		rowHTML := tr[1]
		linkMatch := psnpTrophyLinkRe.FindStringSubmatch(rowHTML)
		if len(linkMatch) < 2 {
			continue
		}
		rawTitle := html.UnescapeString(psnpHTMLTagStrip.ReplaceAllString(linkMatch[1], ""))
		key := normalizeTrophyGradeKey(rawTitle)
		if key == "" {
			continue
		}
		gradeMatch := psnpGradeAttrRe.FindStringSubmatch(rowHTML)
		if len(gradeMatch) < 2 {
			continue
		}
		grades[key] = strings.ToLower(gradeMatch[1])
	}
	if len(grades) == 0 {
		return nil
	}
	return grades
}

func oneQueryValue(r *http.Request, name string) (string, bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(values) != 1 || len(values[name]) != 1 || strings.TrimSpace(values.Get(name)) == "" {
		return "", false
	}
	return strings.TrimSpace(values.Get(name)), true
}

func writeLookupFailure(w http.ResponseWriter, e *lookupError) {
	writeFailure(w, e.Status, e.Code, e.Message, e.RetryAfter)
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func (i *importer) readPage(targetURL string) (*scrapedPage, *lookupError) {
	cached, fetchedMS, found, cacheErr := i.readCachedPage(targetURL)
	if cacheErr != nil {
		return nil, cacheErr
	}
	if found && time.Since(time.UnixMilli(fetchedMS)) < i.freshFor {
		return cached, nil
	}

	i.pageMu.Lock()
	defer i.pageMu.Unlock()
	cached, fetchedMS, found, cacheErr = i.readCachedPage(targetURL)
	if cacheErr != nil {
		return nil, cacheErr
	}
	if found && time.Since(time.UnixMilli(fetchedMS)) < i.freshFor {
		return cached, nil
	}
	now := time.Now()
	if !found {
		_, _ = i.db.Exec(`DELETE FROM pages WHERE expires <= ?`, now.UnixMilli())
	}
	page, lookupErr := i.navigatePage(targetURL)
	if lookupErr != nil && lookupErr.Status >= 500 {
		page, lookupErr = i.navigatePage(targetURL)
	}
	if lookupErr != nil {
		if found {
			_, _ = i.db.Exec(`DELETE FROM pages WHERE url = ?`, targetURL)
		}
		return nil, lookupErr
	}
	page.FetchedAt = time.Now().UTC()
	encoded, marshalErr := json.Marshal(page)
	if marshalErr != nil {
		return nil, fail(503, "SOURCE_UNAVAILABLE", "The source page could not be read.")
	}
	_, err := i.db.Exec(`INSERT OR REPLACE INTO pages(url, fetched_at, expires, payload) VALUES(?, ?, ?, ?)`, targetURL, page.FetchedAt.UnixMilli(), page.FetchedAt.Add(i.freshFor).UnixMilli(), string(encoded))
	if err != nil {
		return nil, fail(503, "SOURCE_UNAVAILABLE", "The source page could not be read.")
	}
	return page, nil
}

func (i *importer) readCachedPage(targetURL string) (*scrapedPage, int64, bool, *lookupError) {
	var payload string
	var fetchedMS int64
	err := i.db.QueryRow(`SELECT fetched_at, payload FROM pages WHERE url = ?`, targetURL).Scan(&fetchedMS, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, fail(503, "SOURCE_UNAVAILABLE", "The source page could not be read.")
	}
	var cached scrapedPage
	if json.Unmarshal([]byte(payload), &cached) != nil {
		return nil, 0, false, nil
	}
	return &cached, fetchedMS, true, nil
}

func (i *importer) navigatePage(targetURL string) (*scrapedPage, *lookupError) {
	host := i.env["ASSISTED_CDP_HOST"]
	if host == "" {
		return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser is unavailable.")
	}
	endpoint, err := browserEndpoint(host, i.env["ASSISTED_CDP_PORT"])
	if err != nil {
		return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser is unavailable.")
	}
	versionPath, err := browserVersionPath(endpoint)
	if err != nil {
		return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser is unavailable.")
	}
	if i.challengePageURL != "" && i.challengePageURL != targetURL && i.pendingChallengeStillOpen(endpoint, versionPath) {
		return nil, fail(409, "CHALLENGE_REQUIRED", "Complete the existing site verification in the visible browser before requesting another page.")
	}
	targetID := i.pendingPages[targetURL]
	if targetID != "" {
		if exists, known := browserTargetStatus(endpoint, targetID); known && !exists {
			delete(i.pendingPages, targetURL)
			if i.challengePageURL == targetURL {
				i.challengePageURL = ""
			}
			targetID = ""
		}
	}
	if targetID == "" {
		var target struct {
			TargetID string `json:"targetId"`
		}
		if err := withCDP(endpoint, versionPath, func(c *cdpClient) error {
			return c.command("Target.createTarget", map[string]any{"url": "about:blank", "newWindow": false}, &target)
		}); err != nil {
			log.Printf("CDP Target.createTarget failed: %v", err)
			return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser could not open a new tab.")
		}
		if !pageIDPattern.MatchString(target.TargetID) {
			log.Printf("Chromium returned an unsupported target ID")
			return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser could not open a new tab.")
		}
		targetID = target.TargetID
		i.pendingPages[targetURL] = targetID
	}
	pagePath := "/devtools/page/" + targetID
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, cdpURL(endpoint, pagePath), nil)
	cancel()
	if err != nil {
		i.discardPendingPage(endpoint, versionPath, targetURL, targetID)
		return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser could not connect to the requested tab.")
	}
	defer conn.Close()
	c := &cdpClient{conn: conn}
	if err := c.command("Page.enable", map[string]any{}, nil); err != nil {
		i.discardPendingPage(endpoint, versionPath, targetURL, targetID)
		return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The visible browser could not navigate to the source page.")
	}
	filteredResources := enableLightweightPageResources(c)
	if wait := time.Until(i.lastPageNavigation.Add(i.pageDelay)); !i.lastPageNavigation.IsZero() && wait > 0 {
		time.Sleep(wait)
	}
	i.lastPageNavigation = time.Now()
	if err := c.command("Page.navigate", map[string]any{"url": targetURL}, nil); err != nil {
		i.discardPendingPage(endpoint, versionPath, targetURL, targetID)
		return nil, fail(503, "SOURCE_UNAVAILABLE", "The source page could not be opened.")
	}
	deadline := time.Now().Add(35 * time.Second)
	stableText := ""
	stableSince := time.Time{}
	var lastObservedPage scrapedPage
	lastReadyState := ""
	lastEvalError := ""
	for time.Now().Before(deadline) {
		var evaluation struct {
			Result struct {
				Value struct {
					scrapedPage
					ReadyState string `json:"readyState"`
				} `json:"value"`
			} `json:"result"`
			Exception json.RawMessage `json:"exceptionDetails"`
		}
		expression := `(() => { const body=document.body; const links=[...document.querySelectorAll("a[href]")].slice(0,2500).map(a=>({text:(a.innerText||a.textContent||"").replace(/\s+/g," ").trim(),url:a.href})).filter(a=>/psnprofiles\.com\/|steamhunters\.com\//i.test(a.url)); return {url:location.href,title:document.title||"",readyState:document.readyState,text:body?(body.innerText||""):"",html:body?(body.innerHTML||""):"",links}; })()`
		err := c.command("Runtime.evaluate", map[string]any{"expression": expression, "returnByValue": true, "awaitPromise": true}, &evaluation)
		if err != nil {
			lastEvalError = err.Error()
		} else if len(evaluation.Exception) != 0 {
			lastEvalError = "Runtime.evaluate returned exception details"
		} else {
			page := evaluation.Result.Value.scrapedPage
			lastObservedPage = page
			lastReadyState = evaluation.Result.Value.ReadyState
			lastEvalError = ""
			if page.URL != "" {
				u, parseErr := url.Parse(page.URL)
				want, _ := url.Parse(targetURL)
				if parseErr != nil || want == nil || u.Scheme != "https" || u.Host != want.Host {
					i.discardPendingPage(endpoint, versionPath, targetURL, targetID)
					return nil, fail(502, "UNEXPECTED_REDIRECT", "The source redirected outside its supported site.")
				}
				if isVerificationPage(page.Title, page.Text) {
					if filteredResources {
						restoreFullPageResources(c)
					}
					i.challengePageURL = targetURL
					return nil, fail(409, "CHALLENGE_REQUIRED", "Complete the site verification in the visible Chromium tab, then retry the request.")
				}
				if evaluation.Result.Value.ReadyState == "complete" && pageContentReady(page, targetURL) {
					if page.Text != stableText {
						stableText = page.Text
						stableSince = time.Now()
					} else if !stableSince.IsZero() && time.Since(stableSince) >= 2*time.Second {
						if closeErr := closeBrowserTarget(endpoint, versionPath, targetID); closeErr != nil {
							return nil, fail(503, "ASSISTED_BROWSER_UNAVAILABLE", "The source was read, but its browser tab could not be closed.")
						}
						delete(i.pendingPages, targetURL)
						if i.challengePageURL == targetURL {
							i.challengePageURL = ""
						}
						return &page, nil
					}
				} else {
					stableText = ""
					stableSince = time.Time{}
				}
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	log.Printf("Source page timed out: requested_url=%q current_url=%q title=%q ready_state=%q text_bytes=%d content_ready=%t verification_marker=%t evaluate_error=%q",
		targetURL, lastObservedPage.URL, lastObservedPage.Title, lastReadyState, len(lastObservedPage.Text), pageContentReady(lastObservedPage, targetURL), isVerificationPage(lastObservedPage.Title, lastObservedPage.Text), lastEvalError)
	i.discardPendingPage(endpoint, versionPath, targetURL, targetID)
	return nil, fail(504, "SOURCE_TIMEOUT", "The source page did not finish loading. Retry the request.")
}

func (i *importer) pendingChallengeStillOpen(endpoint, browserPath string) bool {
	targetURL := i.challengePageURL
	targetID := i.pendingPages[targetURL]
	if targetURL == "" || targetID == "" {
		i.challengePageURL = ""
		return false
	}
	exists, known := browserTargetStatus(endpoint, targetID)
	if !known {
		return true
	}
	if !exists {
		delete(i.pendingPages, targetURL)
		i.challengePageURL = ""
		return false
	}
	var evaluation struct {
		Result struct {
			Value struct {
				scrapedPage
				ReadyState string `json:"readyState"`
			} `json:"value"`
		} `json:"result"`
		Exception json.RawMessage `json:"exceptionDetails"`
	}
	expression := `(() => { const body=document.body; return {url:location.href,title:document.title||"",readyState:document.readyState,text:body?(body.innerText||""):"",html:body?(body.innerHTML||""):"",links:[]}; })()`
	err := withCDP(endpoint, "/devtools/page/"+targetID, func(c *cdpClient) error {
		return c.command("Runtime.evaluate", map[string]any{"expression": expression, "returnByValue": true, "awaitPromise": true}, &evaluation)
	})
	if err != nil || len(evaluation.Exception) != 0 {
		return true
	}
	page := evaluation.Result.Value.scrapedPage
	u, parseErr := url.Parse(page.URL)
	want, _ := url.Parse(targetURL)
	if parseErr == nil && want != nil && u.Scheme == "https" && u.Host == want.Host && !isVerificationPage(page.Title, page.Text) && evaluation.Result.Value.ReadyState == "complete" && pageContentReady(page, targetURL) {
		return !i.discardPendingPage(endpoint, browserPath, targetURL, targetID)
	}
	return true
}

func (i *importer) discardPendingPage(endpoint, browserPath, targetURL, targetID string) bool {
	if targetID == "" {
		return true
	}
	if err := closeBrowserTarget(endpoint, browserPath, targetID); err != nil {
		exists, known := browserTargetStatus(endpoint, targetID)
		if !known || exists {
			log.Printf("CDP could not close temporary page tab %s: %v", targetID, err)
			return false
		}
	}
	if i.pendingPages[targetURL] == targetID {
		delete(i.pendingPages, targetURL)
	}
	if i.challengePageURL == targetURL {
		i.challengePageURL = ""
	}
	return true
}

func enableLightweightPageResources(c *cdpClient) bool {
	if err := c.command("Network.enable", map[string]any{}, nil); err != nil {
		log.Printf("CDP Network.enable failed; loading all page resources: %v", err)
		return false
	}
	if err := c.command("Network.setBlockedURLs", map[string]any{"urls": apiPageBlockedURLPatterns}, nil); err != nil {
		log.Printf("CDP resource filtering unavailable; loading all page resources: %v", err)
		return false
	}
	return true
}

func restoreFullPageResources(c *cdpClient) {
	if err := c.command("Network.setBlockedURLs", map[string]any{"urls": []string{}}, nil); err != nil {
		log.Printf("CDP could not clear page resource filter: %v", err)
		return
	}
	if err := c.command("Page.reload", map[string]any{}, nil); err != nil {
		log.Printf("CDP could not reload full verification page: %v", err)
	}
}

func pageContentReady(page scrapedPage, targetURL string) bool {
	if len(page.Text) < 200 {
		return false
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		return false
	}
	text := strings.ToUpper(page.Text)
	switch {
	case psnpTrophyURL.MatchString(u.Path):
		return strings.Contains(text, "ACHIEVERS")
	case psnpGameURL.MatchString(u.Path):
		return strings.Contains(text, "GAME OWNERS")
	default:
		return true
	}
}

func browserTargetStatus(endpoint, targetID string) (exists, known bool) {
	resp, err := noRedirectClient.Get(endpoint + "/json/list")
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	var tabs []cdpTab
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || json.NewDecoder(resp.Body).Decode(&tabs) != nil {
		return false, false
	}
	for _, tab := range tabs {
		if tab.ID == targetID && tab.Type == "page" {
			return true, true
		}
	}
	return false, true
}

func closeBrowserTarget(endpoint, browserPath, targetID string) error {
	return withCDP(endpoint, browserPath, func(c *cdpClient) error {
		return c.command("Target.closeTarget", map[string]any{"targetId": targetID}, nil)
	})
}

func isVerificationPage(title, text string) bool {
	check := strings.ToLower(title + "\n" + text)
	for _, marker := range []string{"sorry, you have been blocked", "enable javascript and cookies", "verify you are human", "checking your browser", "just a moment", "attention required", "cf-chl-", "cloudflare ray id"} {
		if strings.Contains(check, marker) {
			return true
		}
	}
	return false
}

type achiever struct {
	Rank       int     `json:"rank"`
	Name       string  `json:"name"`
	TS         int64   `json:"ts"`
	ISO        string  `json:"iso"`
	ProfileURL *string `json:"profileUrl"`
}

func parseTrophyPage(page *scrapedPage) (map[string]any, *lookupError) {
	psnp := strings.Contains(page.URL, "psnprofiles.com/")
	source := "steamhunters"
	if psnp {
		source = "psnprofiles"
	}
	text := strings.ReplaceAll(page.Text, "\r", "")
	clean := strings.NewReplacer("\u2009", " ", "\u200a", " ", "\u202f", " ").Replace(strings.TrimSpace(text))
	achievers := firstIntegerMatch(clean, regexp.MustCompile(`(?i)([\d,]+)\s*Achievers\b`))
	var steamHuntersRarity *float64
	if psnp {
		matches := regexp.MustCompile(`(?i)([\d,]+)\s*Achievers\b`).FindAllStringSubmatchIndex(clean, -1)
		for _, match := range matches {
			prefix := clean[maxInt(0, match[0]-28):match[0]]
			if regexp.MustCompile(`(?i)platinum\s*$|\)\s*$`).MatchString(prefix) {
				continue
			}
			if v := parseCommaInt(clean[match[2]:match[3]]); v != nil && *v > 0 {
				achievers = v
				break
			}
		}
	} else if m := regexp.MustCompile(`(?m)^\s*([\d.,]+)\s*/\s*[\d.,]+\s+[\d.,]+\s+([\d.,]+)\s*%\s*$`).FindStringSubmatch(clean); len(m) == 3 {
		achievers = parseCommaInt(m[1])
		steamHuntersRarity = parseDecimal(m[2])
	}
	var rarityPct *float64
	rarityLabel := ""
	if m := regexp.MustCompile(`(?i)([\d.,]+)\s*%\s*(Ultra Rare|Very Rare|Rare|Uncommon|Common)\b`).FindStringSubmatch(clean); len(m) == 3 {
		rarityPct = parseDecimal(m[1])
		rarityLabel = m[2]
	} else if !psnp && steamHuntersRarity != nil {
		rarityPct = steamHuntersRarity
		switch {
		case *rarityPct <= 5:
			rarityLabel = "Ultra Rare"
		case *rarityPct <= 15:
			rarityLabel = "Very Rare"
		case *rarityPct <= 40:
			rarityLabel = "Rare"
		default:
			rarityLabel = "Common"
		}
	}
	var gameOwners *int64
	if m := regexp.MustCompile(`(?i)([\d,]+)\s*Game Owners`).FindStringSubmatch(clean); len(m) == 2 {
		gameOwners = parseCommaInt(m[1])
	} else if !psnp {
		gameOwners = firstIntegerMatch(clean, regexp.MustCompile(`(?i)([\d,]+)\s*Players\s*&\s*Owners\b`))
	}
	var gameURL string
	if psnp {
		for _, link := range page.Links {
			u, err := url.Parse(link.URL)
			if err == nil && u.Hostname() == "psnprofiles.com" && psnpGameURL.MatchString(u.Path) {
				gameURL = "https://psnprofiles.com" + u.EscapedPath()
				break
			}
		}
	}
	first, latest := []achiever{}, []achiever{}
	if psnp {
		first, latest = parsePSNLists(clean, page.Links)
	} else {
		entries, start := parseSteamHuntersEntries(clean, page.Links)
		if regexp.MustCompile(`(?i)(?:Early|First)\s+Achievers\s+of`).MatchString(clean) || (len(entries) > 1 && entries[0].TS < entries[len(entries)-1].TS && !regexp.MustCompile(`(?i)Latest\s+Achievers\s+of`).MatchString(clean)) {
			first = entries
		} else {
			latest = entries
		}
		if start > 1 {
			for idx := range first {
				first[idx].Rank += start - 1
			}
			for idx := range latest {
				latest[idx].Rank += start - 1
			}
		}
	}
	if achievers == nil && len(first)+len(latest) == 0 {
		return nil, fail(502, "SOURCE_PARSE_FAILED", "The source page loaded, but no trophy achiever data was recognized.")
	}
	stamp := page.FetchedAt.UTC().Format(time.RFC3339Nano)
	result := map[string]any{
		"source": source, "sourceUrl": page.URL, "importedUtc": stamp,
		"achievers": achievers, "rarityPct": rarityPct, "rarityLabel": nullableString(rarityLabel),
		"firstTotal": len(first), "latestTotal": len(latest),
		"firstAchievers": first, "latestAchievers": latest,
	}
	if psnp {
		result["gameTrophiesUrl"] = nullableString(gameURL)
		result["gameOwners"] = gameOwners
		result["gameInfo"] = extractGameInfo(clean)
	} else {
		result["gameOwners"] = gameOwners
	}
	return result, nil
}

func parsePSNLists(text string, links []pageLink) ([]achiever, []achiever) {
	firstHeader := regexp.MustCompile(`(?im)^\s*First Achievers\s*$`).FindStringIndex(text)
	latestHeader := regexp.MustCompile(`(?im)^\s*Latest Achievers\s*$`).FindStringIndex(text)
	first, latest := []achiever{}, []achiever{}
	if firstHeader != nil || latestHeader != nil {
		if firstHeader != nil && latestHeader != nil && firstHeader[0] < latestHeader[0] {
			first = parsePSNEntries(text[firstHeader[1]:latestHeader[0]], links)
			latest = parsePSNEntries(text[latestHeader[1]:], links)
		} else if firstHeader != nil && latestHeader != nil {
			latest = parsePSNEntries(text[latestHeader[1]:firstHeader[0]], links)
			first = parsePSNEntries(text[firstHeader[1]:], links)
		} else if firstHeader != nil {
			first = parsePSNEntries(text[firstHeader[1]:], links)
		} else {
			latest = parsePSNEntries(text[latestHeader[1]:], links)
		}
	} else {
		entries := parsePSNEntries(text, links)
		if len(entries) > 1 && entries[0].TS > entries[len(entries)-1].TS {
			latest = entries
		} else {
			first = entries
		}
	}
	return first, latest
}

func parsePSNEntries(block string, links []pageLink) []achiever {
	lines := cleanLines(block)
	out := make([]achiever, 0, 50)
	for idx, line := range lines {
		match := psnpDateLine.FindStringSubmatch(strings.TrimSpace(line))
		if len(match) == 0 || idx == 0 {
			continue
		}
		name := strings.TrimSpace(lines[idx-1])
		name = regexp.MustCompile(`^\d{1,4}\s+`).ReplaceAllString(name, "")
		name = strings.TrimSpace(name)
		if name == "" || regexp.MustCompile(`^\d{1,4}$`).MatchString(name) || strings.Contains(strings.ToLower(name), "achiever") {
			continue
		}
		dateStr := match[1] + " " + match[2] + " " + match[3]
		timeStr := match[4]
		if timeStr == "" && idx+1 < len(lines) && regexp.MustCompile(`(?i)^\d{1,2}:\d{2}(?::\d{2})?\s*(?:AM|PM)?$`).MatchString(strings.TrimSpace(lines[idx+1])) {
			timeStr = lines[idx+1]
		}
		ts, ok := parsePSNTime(dateStr, timeStr)
		if !ok {
			continue
		}
		rank := len(out) + 1
		if idx >= 2 {
			if n, err := strconv.Atoi(strings.TrimSpace(lines[idx-2])); err == nil && n > 0 {
				rank = n
			}
		}
		out = append(out, achiever{Rank: rank, Name: name, TS: ts.UnixMilli(), ISO: ts.UTC().Format(time.RFC3339Nano), ProfileURL: linkPointer(profileLink(links, name))})
		if len(out) >= 50 {
			break
		}
	}
	return out
}

func parsePSNTime(dateText, timeText string) (time.Time, bool) {
	match := psnpDateLine.FindStringSubmatch(strings.TrimSpace(dateText + func() string {
		if timeText == "" {
			return ""
		}
		return " " + timeText
	}()))
	if len(match) == 0 {
		return time.Time{}, false
	}
	monthNames := map[string]time.Month{"jan": time.January, "feb": time.February, "mar": time.March, "apr": time.April, "may": time.May, "jun": time.June, "jul": time.July, "aug": time.August, "sep": time.September, "oct": time.October, "nov": time.November, "dec": time.December}
	month, ok := monthNames[strings.ToLower(match[2][:3])]
	if !ok {
		return time.Time{}, false
	}
	day, _ := strconv.Atoi(match[1])
	year, _ := strconv.Atoi(match[3])
	hour, minute, second := 0, 0, 0
	if match[4] != "" {
		timeMatch := regexp.MustCompile(`(?i)^(\d{1,2}):(\d{2})(?::(\d{2}))?\s*(AM|PM)?$`).FindStringSubmatch(match[4])
		if len(timeMatch) > 0 {
			hour, _ = strconv.Atoi(timeMatch[1])
			minute, _ = strconv.Atoi(timeMatch[2])
			if timeMatch[3] != "" {
				second, _ = strconv.Atoi(timeMatch[3])
			}
			if strings.EqualFold(timeMatch[4], "AM") && hour == 12 {
				hour = 0
			} else if strings.EqualFold(timeMatch[4], "PM") && hour < 12 {
				hour += 12
			}
		}
	}
	return time.Date(year, month, day, hour, minute, second, 0, time.Local), true
}

func parseSteamHuntersEntries(text string, links []pageLink) ([]achiever, int) {
	start := 1
	if m := regexp.MustCompile(`(?i)Showing\s+([\d.,]+)\s*[–-]`).FindStringSubmatch(text); len(m) == 2 {
		if value, err := strconv.Atoi(strings.ReplaceAll(strings.ReplaceAll(m[1], ",", ""), ".", "")); err == nil && value > 0 {
			start = value
		}
	}
	body := text
	if m := regexp.MustCompile(`(?is)Showing\s+[\d.,]+\s*[–-]\s*[\d.,]+\s+of\s+[\d.,]+\s+players[^\n]*\n`).FindStringIndex(body); m != nil {
		body = body[m[1]:]
	} else if m := regexp.MustCompile(`(?is)(?:Latest|Early|First)\s+Achievers\s+of[^\n]*\n`).FindStringIndex(body); m != nil {
		body = body[m[1]:]
	}
	if m := regexp.MustCompile(`(?is)(?:Showing\s+[\d.,]+\s*[–-]\s*[\d.,]+\s+of\s+[\d.,]+\s+players|©\s*20\d{2})`).FindStringIndex(body); m != nil {
		body = body[:m[0]]
	}
	tokens := cleanLines(strings.ReplaceAll(body, "\t", "\n"))
	out := make([]achiever, 0, 50)
	for idx := 2; idx < len(tokens)-1; idx++ {
		if !regexp.MustCompile(`^[\d.,]+\s*/\s*[\d.,]+$`).MatchString(tokens[idx]) || !regexp.MustCompile(`^[\d.,]+%$`).MatchString(tokens[idx+1]) {
			continue
		}
		date := shDateLine.FindStringSubmatch(tokens[idx-1])
		if len(date) == 0 {
			continue
		}
		name := strings.TrimSpace(tokens[idx-2])
		if name == "" || strings.Contains(strings.ToLower(name), "showing") || strings.Contains(strings.ToLower(name), "page") {
			continue
		}
		ts, ok := parseSteamHuntersTime(date)
		if !ok {
			continue
		}
		rank := start + len(out)
		out = append(out, achiever{Rank: rank, Name: name, TS: ts.UnixMilli(), ISO: ts.UTC().Format(time.RFC3339Nano), ProfileURL: linkPointer(profileLink(links, name))})
		if len(out) >= 50 {
			break
		}
	}
	return out, start
}

func parseSteamHuntersTime(match []string) (time.Time, bool) {
	if len(match) != 7 {
		return time.Time{}, false
	}
	monthNames := map[string]time.Month{"jan": time.January, "feb": time.February, "mar": time.March, "apr": time.April, "may": time.May, "jun": time.June, "jul": time.July, "aug": time.August, "sep": time.September, "oct": time.October, "nov": time.November, "dec": time.December}
	month := monthNames[strings.ToLower(match[2])]
	day, _ := strconv.Atoi(match[1])
	year, _ := strconv.Atoi(match[3])
	year += 2000
	hour, _ := strconv.Atoi(match[4])
	minute, _ := strconv.Atoi(match[5])
	if strings.EqualFold(match[6], "pm") && hour < 12 {
		hour += 12
	} else if strings.EqualFold(match[6], "am") && hour == 12 {
		hour = 0
	}
	return time.Date(year, month, day, hour, minute, 0, 0, time.Local), month != 0
}

func cleanLines(text string) []string {
	lines := strings.Split(strings.ReplaceAll(text, "\r", ""), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func profileLink(links []pageLink, name string) string {
	for _, link := range links {
		if !strings.EqualFold(strings.TrimSpace(link.Text), strings.TrimSpace(name)) {
			continue
		}
		u, err := url.Parse(link.URL)
		if err != nil || (u.Hostname() != "psnprofiles.com" && u.Hostname() != "steamhunters.com") {
			continue
		}
		if strings.HasPrefix(u.Path, "/profiles/") || strings.HasPrefix(u.Path, "/id/") || (u.Hostname() == "psnprofiles.com" && len(strings.Split(strings.Trim(u.Path, "/"), "/")) == 1) {
			return u.String()
		}
	}
	return ""
}

func linkPointer(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func parseCommaInt(raw string) *int64 {
	clean := strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	value, err := strconv.ParseInt(clean, 10, 64)
	if err != nil {
		return nil
	}
	return &value
}

func firstIntegerMatch(text string, pattern *regexp.Regexp) *int64 {
	if match := pattern.FindStringSubmatch(text); len(match) > 1 {
		return parseCommaInt(match[1])
	}
	return nil
}

func parseDecimal(raw string) *float64 {
	value, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(raw), ",", "."), 64)
	if err != nil {
		return nil
	}
	return &value
}

type gameMetrics struct {
	GameOwners              *int64   `json:"gameOwners"`
	PlatinumAchievers       *int64   `json:"platinumAchievers"`
	PlatinumPercent         *float64 `json:"platinumPercent"`
	AverageCompletion       *float64 `json:"averageCompletion"`
	HundredPercentCompleted *int64   `json:"hundredPercentCompleted"`
	HundredPercentPercent   *float64 `json:"hundredPercentPercent"`
}

func extractGameInfo(text string) gameMetrics {
	normalized := strings.Join(cleanLines(text), "\n")
	gameOwnersLabel := regexp.MustCompile(`(?i)Game Owners`)
	platinumLabel := regexp.MustCompile(`(?i)Platinum Achievers`)
	hundredLabel := regexp.MustCompile(`(?i)(?:100\s*%|Hundred Percent)\s*(?:Completed|Complete)`)
	return gameMetrics{
		GameOwners:              integerNearLabel(normalized, gameOwnersLabel),
		PlatinumAchievers:       integerNearLabel(normalized, platinumLabel),
		PlatinumPercent:         firstDecimalNear(normalized, platinumLabel),
		AverageCompletion:       firstDecimalNear(normalized, regexp.MustCompile(`(?i)Average Completion`)),
		HundredPercentCompleted: integerNearLabel(normalized, hundredLabel),
		HundredPercentPercent:   firstDecimalNear(normalized, hundredLabel),
	}
}

func integerNearLabel(text string, label *regexp.Regexp) *int64 {
	line := metricLineNearLabel(text, label)
	return firstIntegerMatch(line, regexp.MustCompile(`([\d,]+)`))
}

func firstDecimalNear(text string, label *regexp.Regexp) *float64 {
	line := metricLineNearLabel(text, label)
	if match := regexp.MustCompile(`([\d]+(?:\.\d+)?)\s*%`).FindStringSubmatch(line); len(match) == 2 {
		return parseDecimal(match[1])
	}
	return nil
}

func metricLineNearLabel(text string, label *regexp.Regexp) string {
	lines := cleanLines(text)
	for index, line := range lines {
		match := label.FindStringIndex(line)
		if match == nil {
			continue
		}
		prefix := strings.TrimSpace(line[:match[0]])
		if regexp.MustCompile(`\d`).MatchString(prefix) {
			return prefix
		}
		if index > 0 && regexp.MustCompile(`\d`).MatchString(lines[index-1]) {
			return lines[index-1]
		}
		suffix := strings.TrimSpace(line[match[1]:])
		if regexp.MustCompile(`\d`).MatchString(suffix) {
			return suffix
		}
		if index+1 < len(lines) && regexp.MustCompile(`\d`).MatchString(lines[index+1]) {
			return lines[index+1]
		}
		return ""
	}
	return ""
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

type leaderboardPlayer struct {
	Name        string `json:"name"`
	Level       int64  `json:"level"`
	CountryRank *int64 `json:"countryRank"`
	WorldRank   int64  `json:"worldRank"`
	Platinum    int64  `json:"platinum"`
	Gold        int64  `json:"gold"`
	Silver      int64  `json:"silver"`
	Bronze      int64  `json:"bronze"`
	Points      int64  `json:"points"`
	Trophies    int64  `json:"-"`
}

type leaderboardPage struct {
	Mode       string
	Country    string
	Page       int64
	TotalPages int64
	Rows       []leaderboardPlayer
}

func parseLeaderboardPage(page *scrapedPage, mode string) (leaderboardPage, *lookupError) {
	text := strings.ReplaceAll(page.Text, "\r", "")
	parsed := leaderboardPage{Mode: mode}
	if m := regexp.MustCompile(`(?i)PSN Trophy Leaderboard\s*(?:\(([^)]+)\))?\s*[•·-]\s*Page\s+([\d,]+)`).FindStringSubmatch(text); len(m) == 3 {
		parsed.Country = strings.TrimSpace(m[1])
		parsed.Page, _ = strconv.ParseInt(strings.ReplaceAll(m[2], ",", ""), 10, 64)
	}
	if parsed.Page == 0 {
		u, _ := url.Parse(page.URL)
		parsed.Page, _ = strconv.ParseInt(u.Query().Get("page"), 10, 64)
		if parsed.Page == 0 {
			parsed.Page = 1
		}
	}
	if m := regexp.MustCompile(`(?i)[•·]\s*([\d,]+)\s*›`).FindStringSubmatch(text); len(m) == 2 {
		parsed.TotalPages, _ = strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64)
	}
	for _, match := range leaderboardCountryRow.FindAllStringSubmatch(text, -1) {
		parsed.Rows = append(parsed.Rows, leaderboardPlayer{
			CountryRank: parseCommaInt(match[1]), WorldRank: mustInt(match[2]), Name: match[3], Level: mustInt(match[4]),
			Bronze: mustInt(match[5]), Silver: mustInt(match[6]), Gold: mustInt(match[7]), Platinum: mustInt(match[8]), Trophies: mustInt(match[9]), Points: mustInt(match[10]),
		})
	}
	if mode == "world" || len(parsed.Rows) == 0 {
		parsed.Rows = nil
		for _, match := range leaderboardWorldRow.FindAllStringSubmatch(text, -1) {
			parsed.Rows = append(parsed.Rows, leaderboardPlayer{
				WorldRank: mustInt(match[1]), Name: match[2], Level: mustInt(match[3]), Bronze: mustInt(match[4]), Silver: mustInt(match[5]),
				Gold: mustInt(match[6]), Platinum: mustInt(match[7]), Trophies: mustInt(match[8]), Points: mustInt(match[9]),
			})
		}
	}
	if parsed.TotalPages == 0 {
		for _, link := range page.Links {
			u, err := url.Parse(link.URL)
			if err != nil || !strings.Contains(u.Path, "/leaderboard/all") {
				continue
			}
			if n, err := strconv.ParseInt(u.Query().Get("page"), 10, 64); err == nil && n > parsed.TotalPages {
				parsed.TotalPages = n
			}
		}
	}
	if len(parsed.Rows) == 0 {
		countryMatches := len(leaderboardCountryRow.FindAllStringSubmatch(text, -1))
		worldMatches := len(leaderboardWorldRow.FindAllStringSubmatch(text, -1))
		log.Printf("Leaderboard rows not recognized: mode=%q text_bytes=%d text_lines=%d country_row_matches=%d world_row_matches=%d",
			mode, len(page.Text), len(cleanLines(text)), countryMatches, worldMatches)
		return leaderboardPage{}, fail(502, "SOURCE_PARSE_FAILED", "The source page loaded, but no leaderboard rows were recognized.")
	}
	return parsed, nil
}

func mustInt(raw string) int64 {
	value, _ := strconv.ParseInt(strings.ReplaceAll(raw, ",", ""), 10, 64)
	return value
}

func compareStanding(a, b leaderboardPlayer) int {
	for _, pair := range [][2]int64{{a.Points, b.Points}, {a.Platinum, b.Platinum}, {a.Gold, b.Gold}, {a.Silver, b.Silver}, {a.Bronze, b.Bronze}} {
		if pair[0] < pair[1] {
			return -1
		}
		if pair[0] > pair[1] {
			return 1
		}
	}
	return 0
}

func findInsertionOnPage(me leaderboardPlayer, rows []leaderboardPlayer) int {
	idx := sort.Search(len(rows), func(i int) bool { return compareStanding(me, rows[i]) >= 0 })
	if idx == len(rows) && idx > 0 {
		idx--
	}
	return idx
}

func searchLeaderboardPages(me leaderboardPlayer, hintPage int64, fetchPage func(int64) (leaderboardPage, *lookupError)) (leaderboardPage, int, *lookupError) {
	fetched := make(map[int64]leaderboardPage)
	var knownTotalPages int64
	getPage := func(n int64) (leaderboardPage, *lookupError) {
		if n < 1 {
			n = 1
		}
		if p, ok := fetched[n]; ok {
			return p, nil
		}
		p, err := fetchPage(n)
		if err != nil {
			return leaderboardPage{}, err
		}
		if p.Page == 0 {
			p.Page = n
		}
		if p.TotalPages > knownTotalPages {
			knownTotalPages = p.TotalPages
		}
		if p.Page > knownTotalPages {
			knownTotalPages = p.Page
		}
		fetched[n] = p
		fetched[p.Page] = p
		return p, nil
	}
	finalize := func(p leaderboardPage, insertion int) (leaderboardPage, int, *lookupError) {
		if p.TotalPages == 0 && knownTotalPages > 0 {
			p.TotalPages = knownTotalPages
		}
		return p, insertion, nil
	}

	var low, high int64
	hasBracket := false

	if hintPage > 0 {
		cur, err := getPage(hintPage)
		if err != nil {
			return leaderboardPage{}, 0, err
		}
		actual := cur.Page
		topCmp := compareStanding(me, cur.Rows[0])
		bottomCmp := compareStanding(me, cur.Rows[len(cur.Rows)-1])
		if topCmp <= 0 && bottomCmp >= 0 {
			return finalize(cur, findInsertionOnPage(me, cur.Rows))
		}
		dir := int64(1)
		if topCmp > 0 {
			dir = -1
		}
		prevPage := actual
		for step := int64(1); step <= 32; step *= 2 {
			probe := prevPage + dir*step
			if probe < 1 {
				probe = 1
			}
			if knownTotalPages > 0 && probe > knownTotalPages {
				probe = knownTotalPages
			}
			if probe == prevPage {
				if dir < 0 {
					return finalize(cur, 0)
				}
				return finalize(cur, len(cur.Rows))
			}
			cand, err := getPage(probe)
			if err != nil {
				return leaderboardPage{}, 0, err
			}
			cTop := compareStanding(me, cand.Rows[0])
			cBottom := compareStanding(me, cand.Rows[len(cand.Rows)-1])
			if cTop <= 0 && cBottom >= 0 {
				return finalize(cand, findInsertionOnPage(me, cand.Rows))
			}
			if dir < 0 && cBottom < 0 {
				if probe+1 > prevPage-1 {
					return finalize(cur, 0)
				}
				low, high = probe+1, prevPage-1
				hasBracket = true
				break
			}
			if dir > 0 && cTop > 0 {
				if prevPage+1 > probe-1 {
					return finalize(cand, 0)
				}
				low, high = prevPage+1, probe-1
				hasBracket = true
				break
			}
			if dir < 0 && probe == 1 && cTop > 0 {
				return finalize(cand, 0)
			}
			if dir > 0 && knownTotalPages > 0 && probe == knownTotalPages && cBottom < 0 {
				return finalize(cand, len(cand.Rows))
			}
			cur = cand
			prevPage = probe
		}
		if !hasBracket {
			if knownTotalPages == 0 {
				if _, err := getPage(1); err != nil {
					return leaderboardPage{}, 0, err
				}
			}
			if knownTotalPages < 1 {
				knownTotalPages = 1
			}
			if dir < 0 {
				low, high = 1, prevPage-1
			} else {
				low, high = prevPage+1, knownTotalPages
			}
			hasBracket = true
		}
	}

	if !hasBracket {
		if _, err := getPage(1); err != nil {
			return leaderboardPage{}, 0, err
		}
		if knownTotalPages < 1 {
			knownTotalPages = 1
		}
		low, high = 1, knownTotalPages
	}

	for low <= high {
		mid := low + (high-low)/2
		current, err := getPage(mid)
		if err != nil {
			return leaderboardPage{}, 0, err
		}
		topCmp := compareStanding(me, current.Rows[0])
		bottomCmp := compareStanding(me, current.Rows[len(current.Rows)-1])
		if topCmp > 0 {
			high = mid - 1
			continue
		}
		if bottomCmp < 0 {
			low = mid + 1
			continue
		}
		return finalize(current, findInsertionOnPage(me, current.Rows))
	}

	if knownTotalPages < 1 {
		knownTotalPages = 1
	}
	boundaryPage := low
	if boundaryPage < 1 {
		boundaryPage = 1
	} else if boundaryPage > knownTotalPages {
		boundaryPage = knownTotalPages
	}
	chosen, err := getPage(boundaryPage)
	if err != nil {
		return leaderboardPage{}, 0, err
	}
	if low > knownTotalPages {
		return finalize(chosen, len(chosen.Rows))
	}
	return finalize(chosen, 0)
}

func (i *importer) lookupLeaderboard(r *http.Request) (map[string]any, *lookupError) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, fail(400, "INVALID_LEADERBOARD_QUERY", "Leaderboard query parameters are invalid.")
	}
	for key, value := range values {
		if len(value) != 1 || !contains([]string{"mode", "country", "points", "platinum", "gold", "silver", "bronze", "hintPage"}, key) {
			return nil, fail(400, "INVALID_LEADERBOARD_QUERY", "Supply mode, country, points and trophy counts once each.")
		}
	}
	mode := values.Get("mode")
	if mode != "de" && mode != "world" {
		return nil, fail(400, "INVALID_LEADERBOARD_QUERY", "mode must be de or world.")
	}
	country := strings.ToLower(values.Get("country"))
	if country == "" {
		country = "de"
	}
	if mode == "de" && !regexp.MustCompile(`^[a-z]{2}$`).MatchString(country) {
		return nil, fail(400, "INVALID_LEADERBOARD_QUERY", "country must be a two-letter code.")
	}
	if mode == "world" {
		country = ""
	}
	me := leaderboardPlayer{}
	for key, target := range map[string]*int64{"points": &me.Points, "platinum": &me.Platinum, "gold": &me.Gold, "silver": &me.Silver, "bronze": &me.Bronze} {
		value, parseErr := positiveInt(values.Get(key), 0, 2000000000)
		if parseErr != nil {
			return nil, fail(400, "INVALID_LEADERBOARD_QUERY", key+" must be a non-negative integer.")
		}
		*target = value
	}
	var hintPage int64
	if rawHint := strings.TrimSpace(values.Get("hintPage")); rawHint != "" {
		parsedHint, parseErr := positiveInt(rawHint, 1, 10000000)
		if parseErr != nil {
			return nil, fail(400, "INVALID_LEADERBOARD_QUERY", "hintPage must be a positive integer.")
		}
		hintPage = parsedHint
	}
	pageURL := func(n int64) string {
		path := "/leaderboard/all"
		if mode == "de" {
			path += "/" + country
		}
		return "https://psnprofiles.com" + path + "?page=" + strconv.FormatInt(n, 10)
	}
	chosen, insertion, e := searchLeaderboardPages(me, hintPage, func(n int64) (leaderboardPage, *lookupError) {
		page, pageErr := i.readPage(pageURL(n))
		if pageErr != nil {
			return leaderboardPage{}, pageErr
		}
		return parseLeaderboardPage(page, mode)
	})
	if e != nil {
		return nil, e
	}
	countryRank, worldRank := (*int64)(nil), int64(0)
	worldEstimated := mode == "de"
	switch {
	case insertion == 0:
		countryRank = chosen.Rows[0].CountryRank
		worldRank = chosen.Rows[0].WorldRank
	case insertion >= len(chosen.Rows):
		last := chosen.Rows[len(chosen.Rows)-1]
		if mode == "de" && last.CountryRank != nil {
			value := *last.CountryRank + 1
			countryRank = &value
		}
		worldRank = last.WorldRank + 1
	default:
		if mode == "de" {
			countryRank = chosen.Rows[insertion].CountryRank
		}
		prev, next := chosen.Rows[insertion-1], chosen.Rows[insertion]
		if mode == "de" {
			worldRank = (prev.WorldRank + next.WorldRank + 1) / 2
		} else {
			worldRank = next.WorldRank
			worldEstimated = false
		}
	}
	aboveStart := maxInt(0, insertion-5)
	above := append([]leaderboardPlayer{}, chosen.Rows[aboveStart:insertion]...)
	belowEnd := minInt(len(chosen.Rows), insertion+5)
	below := append([]leaderboardPlayer{}, chosen.Rows[insertion:belowEnd]...)
	var countryName any
	if mode == "de" {
		countryName = chosen.Country
		if country == "de" {
			countryName = "Deutschland"
		}
	}
	return map[string]any{
		"mode": mode, "country": countryName, "page": chosen.Page, "totalPages": chosen.TotalPages,
		"countryRank": countryRank, "worldRank": worldRank, "worldEstimated": worldEstimated,
		"savedUtc": time.Now().UTC().Format(time.RFC3339Nano), "above": above, "below": below,
	}, nil
}
