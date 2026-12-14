package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	browserSessionCookieName = "td_browser_session"
	browserSessionLifetime   = 30 * time.Minute
)

func (i *importer) handleBrowserSession(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/browser/session" {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Use POST to open a temporary browser session.", http.StatusMethodNotAllowed)
		return true
	}
	if r.URL.RawQuery != "" {
		http.Error(w, "Query parameters are not accepted.", http.StatusBadRequest)
		return true
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil || len(r.PostForm) != 1 || len(r.PostForm["token"]) != 1 {
		http.Error(w, "Submit the saved API token from TrophyDashboard.", http.StatusBadRequest)
		return true
	}
	apiToken := i.env["PROFILE_API_TOKEN"]
	if apiToken == "" || subtle.ConstantTimeCompare([]byte(r.PostForm.Get("token")), []byte(apiToken)) != 1 {
		http.Error(w, "A valid API token is required. Open Chromium from TrophyDashboard.", http.StatusUnauthorized)
		return true
	}
	value, err := issueBrowserSession(apiToken, time.Now())
	if err != nil {
		http.Error(w, "Could not create a browser session.", http.StatusInternalServerError)
		return true
	}
	now := time.Now()
	http.SetCookie(w, &http.Cookie{
		Name:     browserSessionCookieName,
		Value:    value,
		Path:     "/browser/",
		Expires:  now.Add(browserSessionLifetime),
		MaxAge:   int(browserSessionLifetime / time.Second),
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/browser/", http.StatusSeeOther)
	return true
}

func (i *importer) handleBrowserSessionCheck(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/internal/browser-session-check" {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return true
	}
	cookie, err := r.Cookie(browserSessionCookieName)
	if err != nil || !validBrowserSession(cookie.Value, i.env["PROFILE_API_TOKEN"], time.Now()) {
		w.WriteHeader(http.StatusUnauthorized)
		return true
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}

func issueBrowserSession(apiToken string, now time.Time) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	payload := strconv.FormatInt(now.Add(browserSessionLifetime).Unix(), 10) + "." + base64.RawURLEncoding.EncodeToString(nonce)
	mac := hmac.New(sha256.New, []byte(apiToken))
	_, _ = mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func validBrowserSession(value, apiToken string, now time.Time) bool {
	if apiToken == "" {
		return false
	}
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return false
	}
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || expires <= now.Unix() || expires > now.Add(browserSessionLifetime).Unix() {
		return false
	}
	nonce, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(nonce) != 16 {
		return false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(signature) != sha256.Size {
		return false
	}
	payload := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, []byte(apiToken))
	_, _ = mac.Write([]byte(payload))
	return hmac.Equal(signature, mac.Sum(nil))
}
