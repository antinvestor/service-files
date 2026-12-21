// Package probe checks whether a redirect destination still answers.
// The HTTP client timeout is set when the client is constructed.
package probe

import (
	"context"
	"fmt"
	"net/http"
)

// Destination issues a HEAD, then a ranged GET when HEAD is rejected.
// The caller's HTTP client enforces the deadline.
func Destination(ctx context.Context, client *http.Client, rawURL string) (int, error) {
	if client == nil {
		return 0, fmt.Errorf("probe %s: http client is required", rawURL)
	}
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
		if err != nil {
			return 0, fmt.Errorf("build %s: %w", method, err)
		}
		req.Header.Set("User-Agent", "stawi-redirect-liveness/1.0 (+https://stawi.org)")
		if method == http.MethodGet {
			req.Header.Set("Range", "bytes=0-0")
		}

		resp, err := client.Do(req)
		if err != nil {
			if method == http.MethodHead {
				continue
			}
			return 0, err
		}
		_ = resp.Body.Close()

		if method == http.MethodHead {
			switch {
			case resp.StatusCode >= 200 && resp.StatusCode < 400:
				return resp.StatusCode, nil
			case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
				return resp.StatusCode, nil
			default:
				continue
			}
		}
		return resp.StatusCode, nil
	}
	return 0, fmt.Errorf("probe %s: no successful method", rawURL)
}

// Reachable reports whether a status means the destination is still up.
func Reachable(status int) bool {
	if status >= 200 && status < 400 {
		return true
	}
	return status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusMethodNotAllowed
}

// Terminal reports a status that means the destination is gone.
func Terminal(status int) bool {
	return status == http.StatusNotFound || status == http.StatusGone
}
