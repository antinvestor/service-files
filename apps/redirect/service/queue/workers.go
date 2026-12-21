// Package queue consumes durable redirect work. Publishers accept a message
// before the HTTP redirect returns; these workers perform the database write
// and any outbound HTTP afterwards.
package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/antinvestor/service-files/apps/redirect/service/analytics"
	"github.com/antinvestor/service-files/apps/redirect/service/business"
	"github.com/antinvestor/service-files/apps/redirect/service/capture"
	"github.com/antinvestor/service-files/apps/redirect/service/probe"
	"github.com/antinvestor/service-files/apps/redirect/service/repository"
	"github.com/pitabwire/frame/v3/cache"
	framequeue "github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"
)

// Publisher is the subset of the Frame queue manager the click worker uses
// to hand a liveness probe to its own subscriber.
type Publisher interface {
	Publish(ctx context.Context, reference string, payload any, headers ...map[string]string) error
}

// ClickWorker persists a captured click and, when asked, enqueues a probe.
type ClickWorker struct {
	Clicks     business.ClickBusiness
	Analytics  *analytics.Client
	Publisher  Publisher
	ProbeQueue string
}

func (w *ClickWorker) Handle(ctx context.Context, _ map[string]string, payload []byte) error {
	var msg capture.Click
	if err := json.Unmarshal(payload, &msg); err != nil {
		return fmt.Errorf("decode click: %w", err)
	}
	if err := w.Clicks.RecordCaptured(ctx, &msg); err != nil {
		return err
	}
	w.emitAnalytics(ctx, &msg)
	if !msg.Probe || msg.Outcome != capture.OutcomeRedirect {
		return nil
	}
	if w.Publisher == nil || w.ProbeQueue == "" {
		return nil
	}
	err := w.Publisher.Publish(ctx, w.ProbeQueue, capture.Probe{
		IdempotencyKey: msg.IdempotencyKey,
		LinkID:         msg.LinkID,
		Slug:           msg.Slug,
		AffiliateID:    msg.AffiliateID,
		DestinationURL: msg.DestinationURL,
	})
	if err != nil {
		return fmt.Errorf("publish probe for %s: %w", msg.LinkID, err)
	}
	return nil
}

func (w *ClickWorker) emitAnalytics(ctx context.Context, msg *capture.Click) {
	if w.Analytics == nil {
		return
	}
	err := w.Analytics.Send(ctx, "stawi_jobs_applies", map[string]any{
		"event":           msg.Outcome,
		"link_id":         msg.LinkID,
		"affiliate_id":    msg.AffiliateID,
		"slug":            msg.Slug,
		"campaign":        msg.Campaign,
		"source":          msg.Source,
		"medium":          msg.Medium,
		"ip_hash":         msg.IPHash,
		"user_agent_hash": msg.UserAgentHash,
		"country":         msg.Country,
		"device_type":     msg.DeviceType,
		"is_bot":          msg.IsBot,
		"referer":         msg.Referer,
	})
	if err != nil {
		util.Log(ctx).Warn("click analytics send failed", "error", err, "link_id", msg.LinkID)
	}
}

// ProbeWorker checks a destination and expires the link when it is gone.
type ProbeWorker struct {
	Links           repository.LinkRepository
	HTTPClient      *http.Client
	WebhookClient   *http.Client
	ExpiredWebhooks []string
	Cache           cache.RawCache
	Analytics       *analytics.Client
}

func (w *ProbeWorker) Handle(ctx context.Context, _ map[string]string, payload []byte) error {
	var msg capture.Probe
	if err := json.Unmarshal(payload, &msg); err != nil {
		return fmt.Errorf("decode probe: %w", err)
	}
	status, perr := probe.Destination(ctx, w.HTTPClient, msg.DestinationURL)
	reachable := perr == nil && probe.Reachable(status)
	expired, applied, err := w.Links.ApplyProbe(ctx, msg.LinkID, msg.IdempotencyKey, status, reachable)
	if err != nil {
		return err
	}
	if !applied {
		return nil
	}
	if expired {
		if w.Cache != nil {
			_ = w.Cache.Delete(ctx, "link:"+msg.Slug)
		}
		w.postExpired(ctx, &msg)
	}
	w.emit(ctx, &msg, status, perr, reachable, expired)
	return nil
}

func (w *ProbeWorker) postExpired(ctx context.Context, msg *capture.Probe) {
	if len(w.ExpiredWebhooks) == 0 || w.WebhookClient == nil {
		return
	}
	body, err := json.Marshal(map[string]any{
		"link_id":         msg.LinkID,
		"slug":            msg.Slug,
		"affiliate_id":    msg.AffiliateID,
		"destination_url": msg.DestinationURL,
		"expired_at":      time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		util.Log(ctx).Warn("link.expired webhook: marshal failed", "error", err, "link_id", msg.LinkID)
		return
	}
	for _, rawURL := range w.ExpiredWebhooks {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
		if reqErr != nil {
			util.Log(ctx).Warn("link.expired webhook: build request failed", "error", reqErr, "url", rawURL)
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, doErr := w.WebhookClient.Do(req)
		if doErr != nil {
			util.Log(ctx).Warn("link.expired webhook: request failed", "error", doErr, "url", rawURL, "link_id", msg.LinkID)
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 {
			util.Log(ctx).Warn("link.expired webhook: non-2xx", "status", resp.StatusCode, "url", rawURL, "link_id", msg.LinkID)
		}
	}
}

func (w *ProbeWorker) emit(ctx context.Context, msg *capture.Probe, status int, perr error, reachable bool, expired bool) {
	if w.Analytics == nil {
		return
	}
	errStr := ""
	if perr != nil {
		errStr = perr.Error()
	}
	err := w.Analytics.Send(ctx, "stawi_jobs_events", map[string]any{
		"event":        "redirect_probe",
		"link_id":      msg.LinkID,
		"affiliate_id": msg.AffiliateID,
		"slug":         msg.Slug,
		"destination":  msg.DestinationURL,
		"probe_status": status,
		"probe_error":  errStr,
		"reachable":    reachable,
		"link_expired": expired,
	})
	if err != nil {
		util.Log(ctx).Warn("probe analytics send failed", "error", err, "link_id", msg.LinkID)
	}
}

// Ensure the workers satisfy the Frame subscriber contract.
var (
	_ framequeue.SubscribeWorker = (*ClickWorker)(nil)
	_ framequeue.SubscribeWorker = (*ProbeWorker)(nil)
)
