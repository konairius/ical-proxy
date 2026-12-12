package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// maxSourceURLs bounds how many feeds one request may merge. Each is a fetch
// the proxy makes on the caller's behalf.
const maxSourceURLs = 5

// parseSourceURLs reads every 'url' parameter. Several may be given; their
// events are merged into one calendar (see mergeCalendars).
func parseSourceURLs(query url.Values) (urls []string, problem string) {
	raw := query["url"]
	if len(raw) == 0 {
		return nil, "Missing 'url' parameter"
	}
	if len(raw) > maxSourceURLs {
		return nil, fmt.Sprintf("Too many 'url' parameters: at most %d are supported", maxSourceURLs)
	}

	for _, value := range raw {
		if value == "" {
			return nil, "Missing 'url' parameter"
		}

		parsed, err := url.Parse(value)
		if err != nil || !parsed.IsAbs() {
			return nil, "Invalid 'url' parameter"
		}

		// Restrict the scheme. Absolute is not enough: url.Parse happily
		// accepts file:///etc/passwd and ftp://, and net/http would follow
		// whatever it has a transport for. A calendar feed is fetched over
		// HTTP or HTTPS and nothing else.
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return nil, "Invalid 'url' parameter: only http and https are supported"
		}
	}

	return raw, ""
}

// fetchSources fetches every URL concurrently and returns the bodies in the
// order the URLs were given. The order matters: the first source supplies the
// calendar-level properties, and UIDs of later sources are the ones renamed
// on a collision.
//
// Fetching in parallel keeps a merged request within the server's write
// timeout; one after the other, two slow upstreams could exceed it.
//
// Any failing source fails the whole request. Serving the rest silently would
// hide a gap in the calendar, which is the problem merging exists to solve.
func fetchSources(urls []string) ([][]byte, error) {
	// Use http.Client with timeout to address gosec G107
	client := &http.Client{
		Timeout: 30 * time.Second,
	}

	bodies := make([][]byte, len(urls))
	errs := make([]error, len(urls))

	var wg sync.WaitGroup
	for i, target := range urls {
		wg.Add(1)
		go func(i int, target string) {
			defer wg.Done()
			bodies[i], errs[i] = fetchSource(client, target)
		}(i, target)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			// Only the position is logged, not the URL: the URL is caller
			// input and would allow log injection (gosec G706).
			log.Printf("Fetching source %d failed: %v", i+1, err)
			return nil, fmt.Errorf("source %d: %w", i+1, err)
		}
	}

	return bodies, nil
}

func fetchSource(client *http.Client, target string) ([]byte, error) {
	// #nosec G704 -- fetching a caller-supplied URL is what this service is
	// for; a proxy that only fetched a fixed address would not be a proxy.
	// The request is constrained to what that job needs: the URL must be
	// absolute and http/https (checked in parseSourceURLs), the client has a
	// 30s timeout, and the response is parsed as iCalendar rather than
	// returned raw. Anything further — an upstream allowlist, or refusing
	// private address ranges — is a deployment decision, and this one runs
	// behind a CiliumNetworkPolicy that already bounds where it may connect.
	resp, err := client.Get(target)
	if err != nil {
		return nil, fmt.Errorf("request failed")
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			log.Printf("Error closing response body: %v", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream returned %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading response failed")
	}
	return body, nil
}
