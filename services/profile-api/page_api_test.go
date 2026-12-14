package main

import (
	"bytes"
	"log"
	"strings"
	"testing"
)

func TestLeaderboardParseFailureDoesNotLogPageData(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)

	page := &scrapedPage{
		URL:   "https://psnprofiles.com/leaderboard/all?private-query-value",
		Title: "private-page-title",
		Text:  "private-user-name\nprivate-page-content",
	}
	_, err := parseLeaderboardPage(page, "de")
	if err == nil || err.Status != 502 || err.Code != "SOURCE_PARSE_FAILED" {
		t.Fatalf("unexpected parse result: %v", err)
	}
	logged := output.String()
	for _, private := range []string{"private-query-value", page.Title, "private-user-name", "private-page-content"} {
		if strings.Contains(logged, private) {
			t.Fatalf("diagnostic contains private page data")
		}
	}
	for _, expected := range []string{`mode="de"`, "text_lines=2", "country_row_matches=0", "world_row_matches=0"} {
		if !strings.Contains(logged, expected) {
			t.Fatalf("diagnostic is missing %q", expected)
		}
	}
}

func TestSuccessfulLeaderboardParseDoesNotLogDiagnostic(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)

	page := &scrapedPage{
		URL:  "https://psnprofiles.com/leaderboard/all/de?page=1",
		Text: "1 Country 1 World example 10 1 Bronze 2 Silver 3 Gold 4 Platinum 10 Trophies 100 Points",
	}
	parsed, err := parseLeaderboardPage(page, "de")
	if err != nil || len(parsed.Rows) != 1 {
		t.Fatalf("valid leaderboard did not parse: %v", err)
	}
	if output.Len() != 0 {
		t.Fatal("successful parse logged a diagnostic")
	}
}

func TestLeaderboardParsesFourDigitLevels(t *testing.T) {
	tests := []struct {
		mode string
		text string
	}{
		{"de", "1 Country 1 World example 1,234 1 Bronze 2 Silver 3 Gold 4 Platinum 10 Trophies 100 Points"},
		{"world", "1 World example 1234 1 Bronze 2 Silver 3 Gold 4 Platinum 10 Trophies 100 Points"},
	}
	for _, test := range tests {
		t.Run(test.mode, func(t *testing.T) {
			page := &scrapedPage{URL: "https://psnprofiles.com/leaderboard/all?page=1", Text: test.text}
			parsed, err := parseLeaderboardPage(page, test.mode)
			if err != nil || len(parsed.Rows) != 1 {
				t.Fatalf("leaderboard did not parse: %v", err)
			}
			if parsed.Rows[0].Level != 1234 {
				t.Fatalf("level = %d, want 1234", parsed.Rows[0].Level)
			}
		})
	}
}
