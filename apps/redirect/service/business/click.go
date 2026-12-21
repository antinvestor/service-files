package business

import (
	"context"
	"fmt"
	"time"

	"github.com/antinvestor/service-files/apps/redirect/service/capture"
	"github.com/antinvestor/service-files/apps/redirect/service/models"
	"github.com/antinvestor/service-files/apps/redirect/service/repository"
	"github.com/pitabwire/util"
)

type clickBusiness struct {
	clickRepo repository.ClickRepository
	linkRepo  repository.LinkRepository
	opts      ClickOptions
}

func (cb *clickBusiness) RecordCaptured(ctx context.Context, msg *capture.Click) error {
	if msg == nil || msg.IdempotencyKey == "" || msg.LinkID == "" {
		return fmt.Errorf("record click: idempotency key and link id are required")
	}
	click := &models.Click{
		LinkID:         msg.LinkID,
		AffiliateID:    msg.AffiliateID,
		Slug:           msg.Slug,
		IdempotencyKey: msg.IdempotencyKey,
		IPHash:         msg.IPHash,
		UserAgentHash:  msg.UserAgentHash,
		Referer:        msg.Referer,
		AcceptLanguage: msg.AcceptLanguage,
		Country:        msg.Country,
		DeviceType:     models.DeviceType(msg.DeviceType),
		Browser:        msg.Browser,
		OS:             msg.OS,
		IsBot:          msg.IsBot,
	}
	click.CreatedAt = msg.OccurredAt
	if err := cb.clickRepo.Record(ctx, click); err != nil {
		return fmt.Errorf("record click for link %s: %w", msg.LinkID, err)
	}
	return nil
}

func (cb *clickBusiness) RunRetention(ctx context.Context) (int64, error) {
	now := time.Now().UTC()
	clicks, err := cb.clickRepo.PurgeOlderThan(ctx, now.Add(-cb.opts.Retention), 0)
	if err != nil {
		return clicks, fmt.Errorf("purge clicks: %w", err)
	}
	backup, err := cb.clickRepo.PurgePIIBackup(ctx, now.Add(-cb.opts.BackupRetention), 0)
	if err != nil {
		return clicks + backup, fmt.Errorf("purge pii backup: %w", err)
	}
	util.Log(ctx).Info("click retention pass", "clicks_deleted", clicks, "backup_deleted", backup)
	return clicks + backup, nil
}

func (cb *clickBusiness) RunRollup(ctx context.Context) (int, error) {
	changed, err := cb.linkRepo.ReconcileClickCounts(ctx)
	if err != nil {
		return changed, fmt.Errorf("reconcile click counts: %w", err)
	}
	util.Log(ctx).Info("click rollup pass", "links_updated", changed)
	return changed, nil
}

func (cb *clickBusiness) GetStats(ctx context.Context, linkID string, startTime time.Time, endTime time.Time) (*LinkStats, error) {
	log := util.Log(ctx)

	total, err := cb.clickRepo.CountByLinkID(ctx, linkID, startTime, endTime)
	if err != nil {
		return nil, fmt.Errorf("get stats for link %s: %w", linkID, err)
	}

	unique, err := cb.clickRepo.CountUniqueByLinkID(ctx, linkID, startTime, endTime)
	if err != nil {
		return nil, fmt.Errorf("get unique stats for link %s: %w", linkID, err)
	}

	referrers, err := cb.clickRepo.AggregateByField(ctx, linkID, "referer", startTime, endTime)
	if err != nil {
		log.Warn("failed to aggregate referrers", "error", err, "link_id", linkID)
	}
	countries, err := cb.clickRepo.AggregateByField(ctx, linkID, "country", startTime, endTime)
	if err != nil {
		log.Warn("failed to aggregate countries", "error", err, "link_id", linkID)
	}
	devices, err := cb.clickRepo.AggregateByField(ctx, linkID, "device_type", startTime, endTime)
	if err != nil {
		log.Warn("failed to aggregate devices", "error", err, "link_id", linkID)
	}
	browsers, err := cb.clickRepo.AggregateByField(ctx, linkID, "browser", startTime, endTime)
	if err != nil {
		log.Warn("failed to aggregate browsers", "error", err, "link_id", linkID)
	}
	oses, err := cb.clickRepo.AggregateByField(ctx, linkID, "os", startTime, endTime)
	if err != nil {
		log.Warn("failed to aggregate operating systems", "error", err, "link_id", linkID)
	}
	perDay, err := cb.clickRepo.AggregateByDay(ctx, linkID, startTime, endTime)
	if err != nil {
		log.Warn("failed to aggregate clicks per day", "error", err, "link_id", linkID)
	}

	return &LinkStats{
		LinkID:           linkID,
		TotalClicks:      total,
		UniqueClicks:     unique,
		Referrers:        referrers,
		Countries:        countries,
		Devices:          devices,
		Browsers:         browsers,
		OperatingSystems: oses,
		ClicksPerDay:     perDay,
	}, nil
}

func (cb *clickBusiness) ListClicks(ctx context.Context, linkID string, affiliateID string, startTime time.Time, endTime time.Time, limit int, offset int) ([]models.Click, error) {
	if affiliateID != "" {
		clicks, err := cb.clickRepo.ListByAffiliateID(ctx, affiliateID, startTime, endTime, limit, offset)
		if err != nil {
			return nil, fmt.Errorf("list clicks by affiliate %s: %w", affiliateID, err)
		}
		return clicks, nil
	}

	clicks, err := cb.clickRepo.ListByLinkID(ctx, linkID, startTime, endTime, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list clicks for link %s: %w", linkID, err)
	}
	return clicks, nil
}
