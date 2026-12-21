package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/antinvestor/service-files/apps/redirect/service/business"
	"github.com/antinvestor/service-files/apps/redirect/service/capture"
	"github.com/antinvestor/service-files/apps/redirect/service/models"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/stretchr/testify/require"
)

type recordingPublisher struct {
	mu       sync.Mutex
	messages []capture.Click
	err      error
	delay    time.Duration
}

func (p *recordingPublisher) Publish(_ context.Context, _ string, payload any, _ ...map[string]string) error {
	if p.delay > 0 {
		time.Sleep(p.delay)
	}
	if p.err != nil {
		return p.err
	}
	msg, ok := payload.(capture.Click)
	if !ok {
		return io.ErrUnexpectedEOF
	}
	p.mu.Lock()
	p.messages = append(p.messages, msg)
	p.mu.Unlock()
	return nil
}

type linkStub struct {
	link *models.Link
}

func (s linkStub) CreateLink(context.Context, *models.Link) (*models.Link, error) {
	return nil, io.ErrUnexpectedEOF
}
func (s linkStub) GetLink(context.Context, string) (*models.Link, error) {
	return s.link, nil
}
func (s linkStub) GetLinkBySlug(context.Context, string) (*models.Link, error) {
	if s.link == nil {
		return nil, io.EOF
	}
	return s.link, nil
}
func (s linkStub) UpdateLink(context.Context, string, map[string]any) (*models.Link, error) {
	return s.link, nil
}
func (s linkStub) DeleteLink(context.Context, string) error { return nil }
func (s linkStub) ListLinks(context.Context, string, string, string, models.LinkState, int, int) ([]models.Link, error) {
	return nil, nil
}

type memoryCache struct {
	items map[string][]byte
}

func newMemoryCache() *memoryCache { return &memoryCache{items: map[string][]byte{}} }

func (c *memoryCache) Get(_ context.Context, key string) ([]byte, bool, error) {
	val, ok := c.items[key]
	return val, ok, nil
}
func (c *memoryCache) Set(_ context.Context, key string, value []byte, _ time.Duration) error {
	c.items[key] = value
	return nil
}
func (c *memoryCache) Delete(_ context.Context, key string) error {
	delete(c.items, key)
	return nil
}
func (c *memoryCache) Exists(_ context.Context, key string) (bool, error) {
	_, ok := c.items[key]
	return ok, nil
}
func (c *memoryCache) Expire(context.Context, string, time.Duration) error { return nil }
func (c *memoryCache) SupportsPerKeyTTL() bool                             { return true }
func (c *memoryCache) Flush(context.Context) error {
	c.items = map[string][]byte{}
	return nil
}
func (c *memoryCache) Close() error { return nil }
func (c *memoryCache) Increment(context.Context, string, int64) (int64, error) {
	return 0, nil
}
func (c *memoryCache) Decrement(context.Context, string, int64) (int64, error) {
	return 0, nil
}

func TestServeHTTP_PublishesHashAndRedirectsWithoutPersistingRawValues(t *testing.T) {
	link := &models.Link{
		Slug:           "job42",
		DestinationURL: "https://example.com/apply",
		AffiliateID:    "canonical_job_42",
		State:          models.LinkStateActive,
	}
	link.ID = "link-1"
	pub := &recordingPublisher{}
	h := NewRedirectHandler(linkStub{link: link}, newMemoryCache(), pub, "redirect_clicks", "salt", "https://jobs.example/")

	req := httptest.NewRequest(http.MethodGet, "/r/job42", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Googlebot/2.1)")
	req.Header.Set("X-Forwarded-For", "198.51.100.20, 10.0.0.1")
	req.Header.Set("CF-IPCountry", "KE")
	rec := httptest.NewRecorder()

	started := time.Now()
	h.ServeHTTP(rec, req)
	elapsed := time.Since(started)

	require.Equal(t, http.StatusFound, rec.Code)
	require.Equal(t, "https://example.com/apply", rec.Header().Get("Location"))
	require.Less(t, elapsed, 200*time.Millisecond, "the redirect must return after the queue publish, not a database write")
	require.Len(t, pub.messages, 1)
	msg := pub.messages[0]
	require.Equal(t, "canonical_job_42", msg.AffiliateID)
	require.Equal(t, capture.Hash("salt", "198.51.100.20"), msg.IPHash)
	require.Equal(t, capture.Hash("salt", req.UserAgent()), msg.UserAgentHash)
	require.NotContains(t, msg.IPHash, "198.51.100")
	require.NotContains(t, msg.UserAgentHash, "Googlebot")
	require.True(t, msg.IsBot)
	require.Equal(t, "KE", msg.Country)
	require.True(t, msg.Probe)
	require.Equal(t, capture.OutcomeRedirect, msg.Outcome)
}

func TestServeHTTP_SecondClickDoesNotEnqueueAnotherProbe(t *testing.T) {
	link := &models.Link{Slug: "once", DestinationURL: "https://example.com/a", State: models.LinkStateActive}
	link.ID = "link-2"
	pub := &recordingPublisher{}
	h := NewRedirectHandler(linkStub{link: link}, newMemoryCache(), pub, "redirect_clicks", "salt", "")

	for range 2 {
		req := httptest.NewRequest(http.MethodGet, "/r/once", nil)
		req.RemoteAddr = "203.0.113.8:1"
		req.Header.Set("User-Agent", "Mozilla/5.0 Chrome/120")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	require.Len(t, pub.messages, 2)
	require.True(t, pub.messages[0].Probe)
	require.False(t, pub.messages[1].Probe)
}

func TestServeHTTP_InactiveLinkStillCapturesClick(t *testing.T) {
	link := &models.Link{Slug: "gone", Title: "Role", DestinationURL: "https://example.com/gone", State: models.LinkStateExpired}
	link.ID = "link-3"
	pub := &recordingPublisher{}
	h := NewRedirectHandler(linkStub{link: link}, newMemoryCache(), pub, "redirect_clicks", "salt", "https://jobs.example/")
	req := httptest.NewRequest(http.MethodGet, "/r/gone", nil)
	req.RemoteAddr = "203.0.113.8:1"
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusGone, rec.Code)
	require.Len(t, pub.messages, 1)
	require.Equal(t, capture.OutcomeInactive, pub.messages[0].Outcome)
	require.False(t, pub.messages[0].Probe)
	require.NotContains(t, pub.messages[0].IPHash, "203.0.113")
}

func TestServeHTTP_PublishFailureStillRedirects(t *testing.T) {
	link := &models.Link{Slug: "live", DestinationURL: "https://example.com/live", State: models.LinkStateActive}
	link.ID = "link-4"
	pub := &recordingPublisher{err: io.ErrClosedPipe}
	h := NewRedirectHandler(linkStub{link: link}, newMemoryCache(), pub, "redirect_clicks", "salt", "")
	req := httptest.NewRequest(http.MethodGet, "/r/live", nil)
	req.RemoteAddr = "203.0.113.8:1"
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusFound, rec.Code)
	require.Empty(t, pub.messages)
}

// Compile-time check that the test cache matches the Frame interface the handler stores.
var _ cache.RawCache = (*memoryCache)(nil)
var _ business.LinkBusiness = linkStub{}
