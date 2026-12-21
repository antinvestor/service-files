package capture

import (
	"net/http"
	"testing"

	"github.com/antinvestor/service-files/apps/redirect/service/models"
	"github.com/stretchr/testify/require"
)

func TestHash_StableAndSalted(t *testing.T) {
	testCases := []struct {
		name      string
		salt      string
		value     string
		wantEmpty bool
	}{
		{name: "empty value", salt: "salt", value: "  ", wantEmpty: true},
		{name: "empty salt", salt: "", value: "203.0.113.8", wantEmpty: true},
		{name: "ip", salt: "salt-a", value: "203.0.113.8"},
		{name: "user agent", salt: "salt-a", value: "Mozilla/5.0 (compatible; Googlebot/2.1)"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := Hash(tc.salt, tc.value)
			require.Equal(t, got, Hash(tc.salt, tc.value), "the same salt and value must hash identically")
			if tc.wantEmpty {
				require.Empty(t, got)
				return
			}
			require.Len(t, got, HashLength)
			require.NotEqual(t, Hash("other-salt", tc.value), got, "a different salt must change the hash")
			require.NotContains(t, got, tc.value)
			require.False(t, ContainsRaw(got, tc.value))
		})
	}
}

func TestClassify_DeviceClassAndBot(t *testing.T) {
	testCases := []struct {
		name        string
		ua          string
		wantDevice  models.DeviceType
		wantBot     bool
		wantBrowser string
	}{
		{name: "empty", ua: "", wantDevice: models.DeviceTypeUnspecified},
		{name: "desktop chrome", ua: "Mozilla/5.0 Chrome/120.0", wantDevice: models.DeviceTypeDesktop, wantBrowser: "Chrome"},
		{name: "mobile", ua: "Mozilla/5.0 (Linux; Android 14; Mobile) Chrome/120.0", wantDevice: models.DeviceTypeMobile, wantBrowser: "Chrome"},
		{name: "tablet", ua: "Mozilla/5.0 (iPad; CPU OS 17_0 like Mac OS X) Safari/605.1", wantDevice: models.DeviceTypeTablet, wantBrowser: "Safari"},
		{name: "bot", ua: "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)", wantDevice: models.DeviceTypeBot, wantBot: true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.ua)
			require.Equal(t, tc.wantDevice, got.DeviceType)
			require.Equal(t, tc.wantBot, got.IsBot)
			if tc.wantBrowser != "" {
				require.Equal(t, tc.wantBrowser, got.Browser)
			}
		})
	}
}

func TestFromRequest_HashesAndDropsRawValues(t *testing.T) {
	link := &models.Link{Slug: "abc", AffiliateID: "canonical_job_42", DestinationURL: "https://example.com/job"}
	link.ID = "link-1"
	req, err := http.NewRequest(http.MethodGet, "/r/abc", nil)
	require.NoError(t, err)
	req.RemoteAddr = "203.0.113.8:443"
	req.Header.Set("User-Agent", "Mozilla/5.0 Chrome/120.0")
	req.Header.Set("CF-IPCountry", "ke")
	req.Header.Set("Referer", "https://jobs.stawi.org/listing")

	got := FromRequest("test-salt", link, req, OutcomeRedirect, true)

	require.NotEmpty(t, got.IdempotencyKey)
	require.Equal(t, "link-1", got.LinkID)
	require.Equal(t, "canonical_job_42", got.AffiliateID)
	require.Equal(t, "KE", got.Country)
	require.Equal(t, Hash("test-salt", "203.0.113.8"), got.IPHash)
	require.Equal(t, Hash("test-salt", req.UserAgent()), got.UserAgentHash)
	require.NotContains(t, got.IPHash, "203.0.113.8")
	require.NotContains(t, got.UserAgentHash, "Chrome")
	require.True(t, got.Probe)
	require.Equal(t, int32(models.DeviceTypeDesktop), got.DeviceType)
	require.False(t, got.IsBot)
}

func TestCountryCode_RejectsUnknown(t *testing.T) {
	testCases := []struct {
		raw  string
		want string
	}{
		{raw: "ke", want: "KE"},
		{raw: "XX", want: ""},
		{raw: "T1", want: ""},
		{raw: "KEN", want: ""},
		{raw: "", want: ""},
	}
	for _, tc := range testCases {
		t.Run(tc.raw, func(t *testing.T) {
			require.Equal(t, tc.want, countryCode(tc.raw))
		})
	}
}
