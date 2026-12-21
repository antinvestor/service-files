package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/antinvestor/service-files/apps/redirect/service/business"
	"github.com/antinvestor/service-files/apps/redirect/service/capture"
	"github.com/antinvestor/service-files/apps/redirect/service/models"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/pitabwire/util"
)

const linkCacheTTL = 2 * time.Minute

// CacheName is the Frame cache name used by this handler.
const CacheName = "redirect"

// Publisher accepts a durable queue message. The redirect returns after
// Publish, which is the broker ack, and does not wait for the database write.
type Publisher interface {
	Publish(ctx context.Context, reference string, payload any, headers ...map[string]string) error
}

// RedirectHandler serves fast HTTP redirects and publishes clicks.
type RedirectHandler struct {
	linkBiz     business.LinkBusiness
	rawCache    cache.RawCache
	publisher   Publisher
	clickQueue  string
	hashSalt    string
	jobsBaseURL string
	gate        *livenessGate
}

func NewRedirectHandler(
	linkBiz business.LinkBusiness,
	rawCache cache.RawCache,
	publisher Publisher,
	clickQueue string,
	hashSalt string,
	jobsBaseURL string,
) *RedirectHandler {
	return &RedirectHandler{
		linkBiz:     linkBiz,
		rawCache:    rawCache,
		publisher:   publisher,
		clickQueue:  clickQueue,
		hashSalt:    hashSalt,
		jobsBaseURL: jobsBaseURL,
		gate:        newLivenessGate(),
	}
}

// ServeHTTP handles GET /r/{slug}. It resolves the link, publishes a
// privacy-safe click, and answers 302. The database write happens on the
// queue subscriber.
func (rh *RedirectHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	slug := extractSlug(r.URL.Path)
	if slug == "" {
		http.NotFound(w, r)
		return
	}

	link, err := rh.resolveLink(r.Context(), slug)
	if err != nil || link == nil {
		http.NotFound(w, r)
		return
	}

	if !link.IsActive() {
		renderDeadLinkPage(w, deadLinkData{
			Title:       link.Title,
			JobsBaseURL: rh.jobsBaseURL,
		})
		rh.publishClick(r, link, capture.OutcomeInactive, false)
		return
	}

	probeNow := rh.gate.allow(link.GetID())
	if !rh.publishClick(r, link, capture.OutcomeRedirect, probeNow) && probeNow {
		rh.gate.cancel(link.GetID())
	}

	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Location", link.DestinationURL)
	w.WriteHeader(http.StatusFound)
}

// publishClick hashes the client and publishes the result. It returns false
// when the broker did not accept the message. The response is not coupled to
// the subscriber's database write.
func (rh *RedirectHandler) publishClick(r *http.Request, link *models.Link, outcome string, probeNow bool) bool {
	ctx := r.Context()
	if rh.hashSalt == "" {
		util.Log(ctx).Error("click not captured: CLICK_HASH_SALT is empty", "slug", link.Slug)
		return false
	}
	if rh.publisher == nil {
		util.Log(ctx).Error("click not captured: queue publisher is nil", "slug", link.Slug)
		return false
	}
	msg := capture.FromRequest(rh.hashSalt, link, r, outcome, probeNow)
	if msg.IPHash == "" && msg.UserAgentHash == "" && (extractClientIP(r) != "" || r.UserAgent() != "") {
		util.Log(ctx).Error("click not captured: hash produced an empty digest", "slug", link.Slug)
		return false
	}
	if err := rh.publisher.Publish(ctx, rh.clickQueue, msg); err != nil {
		util.Log(ctx).Error("click not captured: queue publish failed", "error", err, "slug", link.Slug)
		return false
	}
	return true
}

func extractClientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return xff
	}
	return r.RemoteAddr
}

func (rh *RedirectHandler) resolveLink(ctx context.Context, slug string) (*models.Link, error) {
	cacheKey := "link:" + slug

	data, found, err := rh.rawCache.Get(ctx, cacheKey)
	if err == nil && found {
		var link models.Link
		if jsonErr := json.Unmarshal(data, &link); jsonErr == nil {
			return &link, nil
		}
	}

	link, err := rh.linkBiz.GetLinkBySlug(ctx, slug)
	if err != nil {
		return nil, err
	}

	if link.IsActive() {
		if encoded, jsonErr := json.Marshal(link); jsonErr == nil {
			_ = rh.rawCache.Set(ctx, cacheKey, encoded, linkCacheTTL)
		}
	}

	return link, nil
}

// InvalidateCache removes a slug from the cache.
func (rh *RedirectHandler) InvalidateCache(ctx context.Context, slug string) {
	_ = rh.rawCache.Delete(ctx, "link:"+slug)
}

func extractSlug(path string) string {
	if len(path) < 4 || path[0] != '/' || path[1] != 'r' || path[2] != '/' {
		return ""
	}
	slug := path[3:]
	if idx := strings.IndexByte(slug, '/'); idx >= 0 {
		slug = slug[:idx]
	}
	if slug == "" {
		return ""
	}
	return slug
}
