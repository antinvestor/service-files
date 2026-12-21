package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/antinvestor/service-files/apps/redirect/service/capture"
	"github.com/antinvestor/service-files/apps/redirect/service/models"
	"github.com/pitabwire/frame/v3/data"
	"gorm.io/gorm"
)

// errAlreadyRecorded stops the insert transaction when the idempotency key
// is already stored. The original transaction committed the counters.
var errAlreadyRecorded = errors.New("click already recorded")

const (
	purgeBatch     = 500
	hashBatch      = 200
	rollupClickCap = 20000
)

// piiBackup is the pre-hash copy of raw IP and user agent. It is not a
// GORM model of live traffic; retention deletes rows from it directly.
type piiBackup struct {
	ID string `gorm:"column:id;primaryKey"`
}

func (piiBackup) TableName() string { return "clicks_pii_backup" }

// Record persists one click and moves the link counters. The write is one
// short transaction: a duplicate idempotency key rolls nothing forward.
func (repo *clickRepository) Record(ctx context.Context, click *models.Click) error {
	if click.IdempotencyKey == "" {
		return fmt.Errorf("record click: idempotency key is required")
	}
	if !click.ValidXID(click.GetID()) {
		click.GenID(ctx)
	}
	if click.CreatedAt.IsZero() {
		click.CreatedAt = time.Now().UTC()
	}

	err := repo.Pool().DB(ctx, false).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(click).Error; err != nil {
			if data.ErrorIsDuplicateKey(err) {
				return errAlreadyRecorded
			}
			return fmt.Errorf("insert click: %w", err)
		}

		uniqueDelta, err := uniqueDeltaFor(tx, click)
		if err != nil {
			return err
		}
		updates := map[string]any{
			"click_count": gorm.Expr("click_count + ?", 1),
		}
		if uniqueDelta > 0 {
			updates["unique_click_count"] = gorm.Expr("unique_click_count + ?", uniqueDelta)
		}
		result := tx.Model(&models.Link{}).Where("id = ?", click.LinkID).UpdateColumns(updates)
		if result.Error != nil {
			return fmt.Errorf("increment click count: %w", result.Error)
		}
		return nil
	})
	if errors.Is(err, errAlreadyRecorded) {
		return nil
	}
	return err
}

func uniqueDeltaFor(tx *gorm.DB, click *models.Click) (int64, error) {
	if click.IPHash == "" || click.IsBot {
		return 0, nil
	}
	cutoff := click.CreatedAt.Add(-capture.UniqueWindow)
	var prior int64
	err := tx.Model(&models.Click{}).
		Where("link_id = ? AND ip_hash = ? AND id <> ? AND created_at >= ? AND created_at < ?",
			click.LinkID, click.IPHash, click.GetID(), cutoff, click.CreatedAt).
		Count(&prior).Error
	if err != nil {
		return 0, fmt.Errorf("unique check: %w", err)
	}
	if prior == 0 {
		return 1, nil
	}
	return 0, nil
}

// PurgeOlderThan hard-deletes clicks older than before, in short batches.
func (repo *clickRepository) PurgeOlderThan(ctx context.Context, before time.Time, batch int) (int64, error) {
	if batch <= 0 {
		batch = purgeBatch
	}
	var total int64
	db := repo.Pool().DB(ctx, false)
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		var ids []string
		err := db.Model(&models.Click{}).
			Where("created_at < ?", before).
			Order("created_at ASC").
			Limit(batch).
			Pluck("id", &ids).Error
		if err != nil {
			return total, fmt.Errorf("list clicks to purge: %w", err)
		}
		if len(ids) == 0 {
			return total, nil
		}
		result := db.Unscoped().Where("id IN ?", ids).Delete(&models.Click{})
		if result.Error != nil {
			return total, fmt.Errorf("purge clicks: %w", result.Error)
		}
		total += result.RowsAffected
		if len(ids) < batch {
			return total, nil
		}
	}
}

// PurgePIIBackup deletes backup rows past the backup retention once the live
// row no longer holds raw IP or user agent. Rows still waiting to be hashed
// are kept.
func (repo *clickRepository) PurgePIIBackup(ctx context.Context, before time.Time, batch int) (int64, error) {
	if batch <= 0 {
		batch = purgeBatch
	}
	var total int64
	db := repo.Pool().DB(ctx, false)
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		var ids []string
		err := db.Table("clicks_pii_backup AS b").
			Select("b.id").
			Where("b.backed_up_at < ?", before).
			Where(`NOT EXISTS (
				SELECT 1 FROM clicks c
				WHERE c.id = b.id
				  AND COALESCE(c.ip_hash, '') = ''
				  AND (COALESCE(c.ip_address, '') <> '' OR COALESCE(c.user_agent, '') <> '')
			)`).
			Order("b.backed_up_at ASC").
			Limit(batch).
			Pluck("b.id", &ids).Error
		if err != nil {
			return total, fmt.Errorf("list pii backup to purge: %w", err)
		}
		if len(ids) == 0 {
			return total, nil
		}
		result := db.Where("id IN ?", ids).Delete(&piiBackup{})
		if result.Error != nil {
			return total, fmt.Errorf("purge pii backup: %w", result.Error)
		}
		total += result.RowsAffected
		if len(ids) < batch {
			return total, nil
		}
	}
}

type legacyClick struct {
	ID          string
	LinkID      string
	AffiliateID string
	IPAddress   string
	UserAgent   string
	DeviceType  int32
	CreatedAt   time.Time
}

// HashLegacyPII copies nothing (the migration already backed the raw columns
// up) and replaces raw IP and user agent with salted hashes. Rows that are
// already hashed are left alone. An empty salt fails when any raw row remains.
func (repo *clickRepository) HashLegacyPII(ctx context.Context, salt string) (int, error) {
	db := repo.Pool().DB(ctx, false)
	var pending int64
	err := db.Table("clicks").
		Where("(COALESCE(ip_address, '') <> '' OR COALESCE(user_agent, '') <> '') AND COALESCE(ip_hash, '') = ''").
		Count(&pending).Error
	if err != nil {
		return 0, fmt.Errorf("count legacy clicks: %w", err)
	}
	if pending > 0 && salt == "" {
		return 0, fmt.Errorf("hash legacy clicks: CLICK_HASH_SALT is required while %d rows still hold raw ip or user agent", pending)
	}

	hashed := 0
	for {
		if err = ctx.Err(); err != nil {
			return hashed, err
		}
		var rows []legacyClick
		err = db.Table("clicks").
			Select("id, link_id, affiliate_id, ip_address, user_agent, device_type, created_at").
			Where("(COALESCE(ip_address, '') <> '' OR COALESCE(user_agent, '') <> '') AND COALESCE(ip_hash, '') = ''").
			Limit(hashBatch).
			Find(&rows).Error
		if err != nil {
			return hashed, fmt.Errorf("load legacy clicks: %w", err)
		}
		if len(rows) == 0 {
			break
		}
		for i := range rows {
			n, rowErr := repo.hashOneLegacy(ctx, salt, &rows[i])
			if rowErr != nil {
				return hashed, rowErr
			}
			hashed += n
		}
	}

	// A previous run may have written the hash and stopped before blanking.
	blank := db.Table("clicks").
		Where("COALESCE(ip_hash, '') <> '' AND (COALESCE(ip_address, '') <> '' OR COALESCE(user_agent, '') <> '')").
		UpdateColumns(map[string]any{"ip_address": "", "user_agent": ""})
	if blank.Error != nil {
		return hashed, fmt.Errorf("blank hashed raw columns: %w", blank.Error)
	}
	return hashed, nil
}

func (repo *clickRepository) hashOneLegacy(ctx context.Context, salt string, row *legacyClick) (int, error) {
	if err := repo.ensurePIIBackup(ctx, row); err != nil {
		return 0, err
	}
	hints := capture.Classify(row.UserAgent)
	updates := map[string]any{
		"ip_hash":         capture.Hash(salt, row.IPAddress),
		"user_agent_hash": capture.Hash(salt, row.UserAgent),
		"is_bot":          hints.IsBot,
		"ip_address":      "",
		"user_agent":      "",
	}
	if row.DeviceType == 0 && hints.DeviceType != models.DeviceTypeUnspecified {
		updates["device_type"] = hints.DeviceType
		updates["browser"] = hints.Browser
		updates["os"] = hints.OS
	}
	result := repo.Pool().DB(ctx, false).Table("clicks").
		Where("id = ? AND COALESCE(ip_hash, '') = ''", row.ID).
		UpdateColumns(updates)
	if result.Error != nil {
		return 0, fmt.Errorf("hash click %s: %w", row.ID, result.Error)
	}
	return int(result.RowsAffected), nil
}

func (repo *clickRepository) ensurePIIBackup(ctx context.Context, row *legacyClick) error {
	db := repo.Pool().DB(ctx, false)
	var n int64
	if err := db.Model(&piiBackup{}).Where("id = ?", row.ID).Count(&n).Error; err != nil {
		return fmt.Errorf("check pii backup %s: %w", row.ID, err)
	}
	if n > 0 {
		return nil
	}
	created := row.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	err := db.Exec(
		"INSERT INTO clicks_pii_backup (id, link_id, affiliate_id, ip_address, user_agent, created_at) VALUES (?, ?, ?, ?, ?, ?)",
		row.ID, row.LinkID, row.AffiliateID, row.IPAddress, row.UserAgent, created,
	).Error
	if err != nil && !data.ErrorIsDuplicateKey(err) {
		return fmt.Errorf("backup raw click %s: %w", row.ID, err)
	}
	return nil
}

// ReplayUnique counts visitors the same way Record does: one per salted IP
// hash per rolling window, bots and empty hashes excluded.
func (repo *clickRepository) ReplayUnique(ctx context.Context, linkID string) (int64, error) {
	type row struct {
		IPHash    string
		IsBot     bool
		CreatedAt time.Time
	}
	var rows []row
	err := repo.Pool().DB(ctx, false).Model(&models.Click{}).
		Select("ip_hash, is_bot, created_at").
		Where("link_id = ?", linkID).
		Order("created_at ASC, id ASC").
		Limit(rollupClickCap).
		Find(&rows).Error
	if err != nil {
		return 0, fmt.Errorf("replay unique clicks: %w", err)
	}
	var unique int64
	type seen struct {
		at time.Time
	}
	last := map[string]time.Time{}
	for _, row := range rows {
		if row.IsBot || row.IPHash == "" {
			continue
		}
		prev, ok := last[row.IPHash]
		if !ok || row.CreatedAt.Sub(prev) >= capture.UniqueWindow {
			unique++
		}
		last[row.IPHash] = row.CreatedAt
	}
	return unique, nil
}
