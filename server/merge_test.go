package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The two real yearly files of the Amberg-Sulzbach waste calendar. Their UIDs
// are a running number (22012025<n>@amberg-sulzbach.de) that restarts every
// year, so all 39 UIDs of 2026 reappear in 2027 on different dates.
const (
	waste2026 = "testdata/abfuhrtermine_kalender_2026_sulzbach-rosenberg289.ics"
	waste2027 = "testdata/abfuhrtermine_kalender_2027_sulzbach-rosenberg289.ics"
)

func mustReadTestdata(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- fixed test fixture path
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return data
}

var uidLine = regexp.MustCompile(`(?m)^UID:(.*?)\r?$`)

func uidsOf(ical string) []string {
	var uids []string
	for _, m := range uidLine.FindAllStringSubmatch(ical, -1) {
		uids = append(uids, m[1])
	}
	return uids
}

func assertUniqueUIDs(t *testing.T, ical string) {
	t.Helper()
	seen := map[string]bool{}
	for _, uid := range uidsOf(ical) {
		if seen[uid] {
			t.Errorf("UID %q appears more than once in the merged calendar", uid)
		}
		seen[uid] = true
	}
}

func TestMergeKeepsBothYearsDespiteCollidingUIDs(t *testing.T) {
	a := mustReadTestdata(t, waste2026)
	b := mustReadTestdata(t, waste2027)
	wantEvents := strings.Count(string(a), "BEGIN:VEVENT") + strings.Count(string(b), "BEGIN:VEVENT")

	result, err := ProcessICalSources([][]byte{a, b}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	if got := strings.Count(result, "BEGIN:VEVENT"); got != wantEvents {
		t.Errorf("Expected %d events from both years, got %d", wantEvents, got)
	}
	if got := strings.Count(result, "BEGIN:VTIMEZONE"); got != 1 {
		t.Errorf("Expected the shared VTIMEZONE once, got %d", got)
	}
	if got := strings.Count(result, "BEGIN:VCALENDAR"); got != 1 {
		t.Errorf("Expected one VCALENDAR, got %d", got)
	}
	assertUniqueUIDs(t, result)

	// One event from each side of the year boundary must survive.
	for _, want := range []string{"20261204T060000", "20270109T060000"} {
		if !strings.Contains(result, want) {
			t.Errorf("Expected an event starting %s in the merged calendar", want)
		}
	}
}

// The date filter removes events by UID. Unless merging makes UIDs unique, a
// filter that removes a 2026 event would also take the 2027 event that shares
// its UID.
func TestMergeThenDateFilterKeepsNextYear(t *testing.T) {
	a := mustReadTestdata(t, waste2026)
	b := mustReadTestdata(t, waste2027)
	from := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	result, err := ProcessICalSources([][]byte{a, b}, &from, nil, nil)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	want := strings.Count(string(b), "BEGIN:VEVENT")
	if got := strings.Count(result, "BEGIN:VEVENT"); got != want {
		t.Errorf("Expected the %d events of 2027 to survive from=2027-01-01, got %d", want, got)
	}
}

// The same feed listed twice (or two feeds that overlap) must not double
// every event.
func TestMergeDropsExactDuplicates(t *testing.T) {
	a := mustReadTestdata(t, waste2026)

	result, err := ProcessICalSources([][]byte{a, a}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	want := strings.Count(string(a), "BEGIN:VEVENT")
	if got := strings.Count(result, "BEGIN:VEVENT"); got != want {
		t.Errorf("Expected %d events after merging a feed with itself, got %d", want, got)
	}
	assertUniqueUIDs(t, result)
}

// A recurring event and its override share a UID on purpose. When that UID
// collides with another source, both must be renamed to the same new UID, or
// the override would detach from its series.
func TestMergeRenamesRecurringSeriesConsistently(t *testing.T) {
	first := []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//A//EN\r\n" +
		"BEGIN:VEVENT\r\nUID:series@test\r\nDTSTAMP:20260101T000000Z\r\n" +
		"DTSTART:20260105T080000Z\r\nDTEND:20260105T090000Z\r\nSUMMARY:A\r\nEND:VEVENT\r\n" +
		"END:VCALENDAR\r\n")
	second := []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//B//EN\r\n" +
		"BEGIN:VEVENT\r\nUID:series@test\r\nDTSTAMP:20260101T000000Z\r\n" +
		"DTSTART:20270104T080000Z\r\nDTEND:20270104T090000Z\r\nRRULE:FREQ=WEEKLY;COUNT=3\r\n" +
		"SUMMARY:B\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:series@test\r\nDTSTAMP:20260101T000000Z\r\n" +
		"RECURRENCE-ID:20270111T080000Z\r\n" +
		"DTSTART:20270112T080000Z\r\nDTEND:20270112T090000Z\r\nSUMMARY:B moved\r\nEND:VEVENT\r\n" +
		"END:VCALENDAR\r\n")

	result, err := ProcessICalSources([][]byte{first, second}, nil, nil, nil)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	if got := strings.Count(result, "BEGIN:VEVENT"); got != 3 {
		t.Fatalf("Expected 3 events, got %d:\n%s", got, result)
	}

	counts := map[string]int{}
	for _, uid := range uidsOf(result) {
		counts[uid]++
	}
	if counts["series@test"] != 1 {
		t.Errorf("Expected the first source to keep its UID unchanged, got %v", counts)
	}
	renamed := 0
	for uid, n := range counts {
		if uid == "series@test" {
			continue
		}
		renamed = n
		if !strings.HasPrefix(uid, "series@test") {
			t.Errorf("Expected the renamed UID to keep the original as prefix, got %q", uid)
		}
	}
	if renamed != 2 {
		t.Errorf("Expected master and override of the second source to share one new UID, got %v", counts)
	}
}

func TestProcessICalSourcesRejectsEmptyAndInvalid(t *testing.T) {
	valid := mustReadTestdata(t, waste2026)

	if _, err := ProcessICalSources(nil, nil, nil, nil); err == nil {
		t.Error("Expected an error for no sources")
	}
	if _, err := ProcessICalSources([][]byte{valid, []byte("<html>404</html>")}, nil, nil, nil); err == nil {
		t.Error("Expected an error when one source is not iCalendar")
	}
}

func calendarServer(t *testing.T, body string, status int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/calendar")
		w.WriteHeader(status)
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("Failed to write test response: %v", err)
		}
	}))
}

func singleEventCalendar(uid, start string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Test//EN\r\n" +
		"BEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTAMP:20260101T000000Z\r\n" +
		"DTSTART:" + start + "\r\nDTEND:" + start + "\r\nSUMMARY:Event " + start + "\r\nEND:VEVENT\r\n" +
		"END:VCALENDAR\r\n"
}

func TestHandleProxyMergesMultipleURLs(t *testing.T) {
	s1 := calendarServer(t, singleEventCalendar("1@test", "20261218T060000Z"), http.StatusOK)
	defer s1.Close()
	s2 := calendarServer(t, singleEventCalendar("1@test", "20270108T060000Z"), http.StatusOK)
	defer s2.Close()

	target := "/proxy?url=" + url.QueryEscape(s1.URL) + "&url=" + url.QueryEscape(s2.URL)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	w := httptest.NewRecorder()
	handleProxy(w, req)

	if w.Result().StatusCode != http.StatusOK {
		t.Fatalf("Expected status OK, got %v: %s", w.Result().Status, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{"DTSTART:20261218T060000Z", "DTSTART:20270108T060000Z"} {
		if !strings.Contains(body, want) {
			t.Errorf("Expected %s in merged response, got:\n%s", want, body)
		}
	}
	assertUniqueUIDs(t, body)
}

// Every listed source has to deliver. Silently serving half a calendar would
// hide exactly the gap this feature exists to close.
func TestHandleProxyFailsWhenOneURLFails(t *testing.T) {
	ok := calendarServer(t, singleEventCalendar("1@test", "20261218T060000Z"), http.StatusOK)
	defer ok.Close()
	missing := calendarServer(t, "<html>not found</html>", http.StatusNotFound)
	defer missing.Close()

	target := "/proxy?url=" + url.QueryEscape(ok.URL) + "&url=" + url.QueryEscape(missing.URL)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	w := httptest.NewRecorder()
	handleProxy(w, req)

	if w.Result().StatusCode != http.StatusInternalServerError {
		t.Errorf("Expected 500 when a source fails, got %v", w.Result().Status)
	}
	if !strings.Contains(w.Body.String(), "Failed to fetch iCal file") {
		t.Errorf("Expected a fetch error, got %q", w.Body.String())
	}
}

func TestHandleProxyValidatesEveryURL(t *testing.T) {
	ok := calendarServer(t, singleEventCalendar("1@test", "20261218T060000Z"), http.StatusOK)
	defer ok.Close()

	target := "/proxy?url=" + url.QueryEscape(ok.URL) + "&url=" + url.QueryEscape("file:///etc/passwd")
	req := httptest.NewRequest(http.MethodGet, target, nil)
	w := httptest.NewRecorder()
	handleProxy(w, req)

	if w.Result().StatusCode != http.StatusBadRequest {
		t.Errorf("Expected 400 for a bad second URL, got %v", w.Result().Status)
	}
}

func TestHandleProxyLimitsNumberOfURLs(t *testing.T) {
	var parts []string
	for i := 0; i <= maxSourceURLs; i++ {
		parts = append(parts, "url="+url.QueryEscape(fmt.Sprintf("https://example.com/%d.ics", i)))
	}
	req := httptest.NewRequest(http.MethodGet, "/proxy?"+strings.Join(parts, "&"), nil)
	w := httptest.NewRecorder()
	handleProxy(w, req)

	if w.Result().StatusCode != http.StatusBadRequest {
		t.Errorf("Expected 400 for %d URLs, got %v", maxSourceURLs+1, w.Result().Status)
	}
	if !strings.Contains(w.Body.String(), "at most") {
		t.Errorf("Expected a limit message, got %q", w.Body.String())
	}
}
