// Package capture builds the privacy-safe click record published to the
// durable queue. Raw IP addresses and user agents are hashed here and never
// leave the request process.
package capture

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/antinvestor/service-files/apps/redirect/service/models"
	"github.com/pitabwire/util"
)

const (
	// UniqueWindow is how long a salted IP hash counts as the same visitor
	// for a link. Bots are excluded from the unique counter.
	UniqueWindow = 24 * time.Hour

	OutcomeRedirect = "redirect"
	OutcomeInactive = "link_inactive"

	// HashLength is the hex length of HMAC-SHA256.
	HashLength = 64
)

// Click is the durable queue payload. It contains no raw IP or user agent.
type Click struct {
	IdempotencyKey string    `json:"idempotency_key"`
	LinkID         string    `json:"link_id"`
	AffiliateID    string    `json:"affiliate_id"`
	Slug           string    `json:"slug"`
	IPHash         string    `json:"ip_hash"`
	UserAgentHash  string    `json:"user_agent_hash"`
	Referer        string    `json:"referer"`
	AcceptLanguage string    `json:"accept_language"`
	Country        string    `json:"country"`
	DeviceType     int32     `json:"device_type"`
	Browser        string    `json:"browser"`
	OS             string    `json:"os"`
	IsBot          bool      `json:"is_bot"`
	Outcome        string    `json:"outcome"`
	Probe          bool      `json:"probe"`
	DestinationURL string    `json:"destination_url"`
	Campaign       string    `json:"campaign"`
	Source         string    `json:"source"`
	Medium         string    `json:"medium"`
	OccurredAt     time.Time `json:"occurred_at"`
}

// Probe is a destination liveness check, published by the click worker so
// the redirect response does not wait on it.
type Probe struct {
	IdempotencyKey string `json:"idempotency_key"`
	LinkID         string `json:"link_id"`
	Slug           string `json:"slug"`
	AffiliateID    string `json:"affiliate_id"`
	DestinationURL string `json:"destination_url"`
}

// Hints are coarse device fields derived from a user agent before it is hashed.
type Hints struct {
	DeviceType models.DeviceType
	Browser    string
	OS         string
	IsBot      bool
}

// Hash returns HMAC-SHA256(salt, value) as hex. An empty value hashes to
// empty so missing clients do not collapse into one visitor.
func Hash(salt, value string) string {
	value = strings.TrimSpace(value)
	if value == "" || salt == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(salt))
	_, _ = mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))
}

// Classify reads a user agent into coarse analytics fields.
func Classify(userAgent string) Hints {
	ua := strings.ToLower(userAgent)
	if ua == "" {
		return Hints{}
	}
	device := detectDevice(ua)
	return Hints{
		DeviceType: device,
		Browser:    detectBrowser(ua),
		OS:         detectOS(ua),
		IsBot:      device == models.DeviceTypeBot,
	}
}

// FromRequest builds a queue payload. salt must be non-empty or both hashes
// are empty and the caller should refuse to publish.
func FromRequest(salt string, link *models.Link, r *http.Request, outcome string, probe bool) Click {
	rawIP := extractIP(r)
	rawUA := r.UserAgent()
	hints := Classify(rawUA)
	occurred := time.Now().UTC()
	return Click{
		IdempotencyKey: util.IDString(),
		LinkID:         link.GetID(),
		AffiliateID:    link.AffiliateID,
		Slug:           link.Slug,
		IPHash:         Hash(salt, rawIP),
		UserAgentHash:  Hash(salt, rawUA),
		Referer:        truncate(r.Referer(), 2048),
		AcceptLanguage: truncate(r.Header.Get("Accept-Language"), 250),
		Country:        countryCode(r.Header.Get("CF-IPCountry")),
		DeviceType:     int32(hints.DeviceType),
		Browser:        hints.Browser,
		OS:             hints.OS,
		IsBot:          hints.IsBot,
		Outcome:        outcome,
		Probe:          probe,
		DestinationURL: link.DestinationURL,
		Campaign:       link.Campaign,
		Source:         link.Source,
		Medium:         link.Medium,
		OccurredAt:     occurred,
	}
}

func extractIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if idx := strings.IndexByte(xff, ','); idx >= 0 {
			return strings.TrimSpace(xff[:idx])
		}
		return strings.TrimSpace(xff)
	}
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		return strings.TrimSpace(xri)
	}
	addr := r.RemoteAddr
	if idx := strings.LastIndexByte(addr, ':'); idx >= 0 {
		return addr[:idx]
	}
	return addr
}

func countryCode(raw string) string {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if len(code) != 2 {
		return ""
	}
	for _, r := range code {
		if r < 'A' || r > 'Z' {
			return ""
		}
	}
	// Cloudflare uses XX for unknown and T1 for Tor. Neither is a country.
	if code == "XX" || code == "T1" {
		return ""
	}
	return code
}

func truncate(value string, maxLen int) string {
	if maxLen <= 0 || len(value) <= maxLen {
		return value
	}
	end := 0
	for i := range value {
		if end == maxLen {
			return value[:i]
		}
		end++
	}
	return value
}

func detectDevice(ua string) models.DeviceType {
	switch {
	case strings.Contains(ua, "bot") || strings.Contains(ua, "crawler") || strings.Contains(ua, "spider"):
		return models.DeviceTypeBot
	case strings.Contains(ua, "tablet") || strings.Contains(ua, "ipad"):
		return models.DeviceTypeTablet
	case strings.Contains(ua, "mobile") || strings.Contains(ua, "android"):
		return models.DeviceTypeMobile
	default:
		return models.DeviceTypeDesktop
	}
}

func detectBrowser(ua string) string {
	switch {
	case strings.Contains(ua, "edg"):
		return "Edge"
	case strings.Contains(ua, "opr") || strings.Contains(ua, "opera"):
		return "Opera"
	case strings.Contains(ua, "chrome") || strings.Contains(ua, "crios"):
		return "Chrome"
	case strings.Contains(ua, "firefox") || strings.Contains(ua, "fxios"):
		return "Firefox"
	case strings.Contains(ua, "safari") && !strings.Contains(ua, "chrome"):
		return "Safari"
	default:
		return "Other"
	}
}

func detectOS(ua string) string {
	switch {
	case strings.Contains(ua, "windows"):
		return "Windows"
	case strings.Contains(ua, "mac os") || strings.Contains(ua, "macos"):
		return "macOS"
	case strings.Contains(ua, "android"):
		return "Android"
	case strings.Contains(ua, "iphone") || strings.Contains(ua, "ipad") || strings.Contains(ua, "ios"):
		return "iOS"
	case strings.Contains(ua, "linux"):
		return "Linux"
	default:
		return "Other"
	}
}

// ContainsRaw reports whether value still holds a raw IP or user agent.
// Used by tests to prove a payload does not leak the source string.
func ContainsRaw(hashed, raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || hashed == "" {
		return false
	}
	if strings.Contains(hashed, raw) {
		return true
	}
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return strings.Contains(strings.ToLower(hashed), strings.ToLower(raw))
		}
	}
	return false
}
