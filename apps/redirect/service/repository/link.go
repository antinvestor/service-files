package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/antinvestor/service-files/apps/redirect/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"gorm.io/gorm"
)

type LinkRepository interface {
	datastore.BaseRepository[*models.Link]
	GetBySlug(ctx context.Context, slug string) (*models.Link, error)
	SearchLinks(ctx context.Context, query string, affiliateID string, campaign string, state models.LinkState, limit int, offset int) ([]models.Link, error)
	SoftDelete(ctx context.Context, id string) error
	IncrementClickCount(ctx context.Context, id string, totalDelta int64, uniqueDelta int64) error
	// RecordCheck persists the outcome of a destination probe. Caller
	// supplies the new consecutiveFailures counter (0 on success, n+1
	// on failure) so this one call covers both transitions.
	RecordCheck(ctx context.Context, id string, status int, consecutiveFailures int) error
	// ExpireLink flips state to LinkStateExpired. Used when the probe
	// determines the destination is permanently gone.
	ExpireLink(ctx context.Context, id string) error
	// ApplyProbe records one probe outcome. applied is false when this
	// probe key was already stored or the link is no longer active.
	ApplyProbe(ctx context.Context, id string, probeKey string, status int, reachable bool) (expired bool, applied bool, err error)
	// ReconcileClickCounts sets denormalised counters from the clicks table.
	// One call walks a bounded batch and remembers its place.
	ReconcileClickCounts(ctx context.Context) (int, error)
}

type linkRepository struct {
	datastore.BaseRepository[*models.Link]
}

func NewLinkRepository(dbPool pool.Pool) LinkRepository {
	return &linkRepository{
		BaseRepository: datastore.NewBaseRepository[*models.Link](
			context.Background(), dbPool, nil,
			func() *models.Link { return &models.Link{} },
		),
	}
}

func (repo *linkRepository) GetBySlug(ctx context.Context, slug string) (*models.Link, error) {
	link := models.Link{}
	err := repo.Pool().DB(ctx, true).Where("slug = ?", slug).First(&link).Error
	if err != nil {
		return nil, fmt.Errorf("get link by slug: %w", err)
	}
	return &link, nil
}

func (repo *linkRepository) SearchLinks(ctx context.Context, query string, affiliateID string, campaign string, state models.LinkState, limit int, offset int) ([]models.Link, error) {
	var links []models.Link

	db := repo.Pool().DB(ctx, true).Model(&models.Link{})

	if query != "" {
		q := "%" + query + "%"
		db = db.Where("slug ILIKE ? OR title ILIKE ? OR destination_url ILIKE ?", q, q, q)
	}
	if affiliateID != "" {
		db = db.Where("affiliate_id = ?", affiliateID)
	}
	if campaign != "" {
		db = db.Where("campaign = ?", campaign)
	}
	if state != models.LinkStateUnspecified {
		db = db.Where("state = ?", state)
	}

	if limit <= 0 || limit > 100 {
		limit = 50
	}

	err := db.Order("created_at DESC").Limit(limit).Offset(offset).Find(&links).Error
	if err != nil {
		return nil, fmt.Errorf("search links: %w", err)
	}
	return links, nil
}

func (repo *linkRepository) SoftDelete(ctx context.Context, id string) error {
	if err := repo.updateColumnsByID(ctx, id, stateChange(models.LinkStateDeleted)); err != nil {
		return fmt.Errorf("soft delete link: %w", err)
	}
	return nil
}

// updateColumnsByID applies a partial update to the link with the given id.
//
// It uses UpdateColumns so GORM skips the model hooks: BaseModel.BeforeSave
// calls GenID, which on the empty model passed to Model() assigns a fresh ID
// that GORM then adds to the WHERE clause, so the statement never matches the
// intended row. Callers that change the link's meaning set modified_at and
// bump version explicitly (see stateChange) to keep optimistic locking intact.
func (repo *linkRepository) updateColumnsByID(ctx context.Context, id string, columns map[string]any) error {
	result := repo.Pool().DB(ctx, false).Model(&models.Link{}).Where("id = ?", id).UpdateColumns(columns)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// stateChange returns the columns for a lifecycle transition. Advancing the
// version makes a concurrent read-modify-write Update (which matches on
// version) fail instead of silently reverting the transition.
func stateChange(state models.LinkState) map[string]any {
	return map[string]any{
		"state":       state,
		"modified_at": time.Now().UTC(),
		"version":     gorm.Expr("version + 1"),
	}
}

func (repo *linkRepository) RecordCheck(ctx context.Context, id string, status int, consecutiveFailures int) error {
	updates := map[string]any{
		"last_checked_at":            time.Now().UTC(),
		"last_check_status":          status,
		"consecutive_check_failures": consecutiveFailures,
	}
	if err := repo.updateColumnsByID(ctx, id, updates); err != nil {
		return fmt.Errorf("record link check: %w", err)
	}
	return nil
}

func (repo *linkRepository) ExpireLink(ctx context.Context, id string) error {
	if err := repo.updateColumnsByID(ctx, id, stateChange(models.LinkStateExpired)); err != nil {
		return fmt.Errorf("expire link: %w", err)
	}
	return nil
}

const (
	probeFailuresToExpire = 3
	reconcileBatch        = 100
	reconcileMaxBatches   = 20
	cursorRollupName      = "click_rollup"
)

// ApplyProbe stores one probe. The probe key makes a redelivered message a no-op.
func (repo *linkRepository) ApplyProbe(ctx context.Context, id string, probeKey string, status int, reachable bool) (bool, bool, error) {
	if probeKey == "" {
		return false, false, fmt.Errorf("apply probe: probe key is required")
	}
	now := time.Now().UTC()
	updates := map[string]any{
		"last_checked_at":   now,
		"last_check_status": status,
		"last_probe_key":    probeKey,
	}
	if reachable {
		updates["consecutive_check_failures"] = 0
	} else {
		updates["consecutive_check_failures"] = gorm.Expr("consecutive_check_failures + 1")
		updates["state"] = gorm.Expr(
			"CASE WHEN ? OR consecutive_check_failures + 1 >= ? THEN ? ELSE state END",
			status == 404 || status == 410, probeFailuresToExpire, models.LinkStateExpired,
		)
		updates["modified_at"] = gorm.Expr(
			"CASE WHEN ? OR consecutive_check_failures + 1 >= ? THEN ? ELSE modified_at END",
			status == 404 || status == 410, probeFailuresToExpire, now,
		)
		updates["version"] = gorm.Expr(
			"CASE WHEN ? OR consecutive_check_failures + 1 >= ? THEN version + 1 ELSE version END",
			status == 404 || status == 410, probeFailuresToExpire,
		)
	}

	result := repo.Pool().DB(ctx, false).Model(&models.Link{}).
		Where("id = ? AND state = ? AND (last_probe_key IS NULL OR last_probe_key <> ?)", id, models.LinkStateActive, probeKey).
		UpdateColumns(updates)
	if result.Error != nil {
		return false, false, fmt.Errorf("apply probe: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return false, false, nil
	}
	got, err := repo.GetByID(ctx, id)
	if err != nil {
		return false, true, fmt.Errorf("apply probe read: %w", err)
	}
	return got.State == models.LinkStateExpired, true, nil
}

// ReconcileClickCounts rewrites denormalised counters from stored clicks.
// Each pass walks a bounded id range and saves the cursor, so overlapping
// Trustage fires redo the same rows instead of locking them.
func (repo *linkRepository) ReconcileClickCounts(ctx context.Context) (int, error) {
	changed := 0
	for range reconcileMaxBatches {
		if err := ctx.Err(); err != nil {
			return changed, err
		}
		n, done, err := repo.reconcileBatch(ctx)
		changed += n
		if err != nil {
			return changed, err
		}
		if done {
			return changed, nil
		}
	}
	return changed, nil
}

func (repo *linkRepository) reconcileBatch(ctx context.Context) (int, bool, error) {
	db := repo.Pool().DB(ctx, false)
	position, err := repo.cursorPosition(ctx, cursorRollupName)
	if err != nil {
		return 0, false, err
	}

	var ids []string
	q := db.Model(&models.Link{}).Order("id ASC").Limit(reconcileBatch)
	if position != "" {
		q = q.Where("id > ?", position)
	}
	if err = q.Pluck("id", &ids).Error; err != nil {
		return 0, false, fmt.Errorf("list links to reconcile: %w", err)
	}
	if len(ids) == 0 {
		if err = repo.saveCursor(ctx, cursorRollupName, ""); err != nil {
			return 0, false, err
		}
		return 0, true, nil
	}

	clicks := NewClickRepository(repo.Pool())
	changed := 0
	for _, id := range ids {
		var total int64
		if err = db.Model(&models.Click{}).Where("link_id = ?", id).Count(&total).Error; err != nil {
			return changed, false, fmt.Errorf("count clicks for %s: %w", id, err)
		}
		unique, uniqErr := clicks.ReplayUnique(ctx, id)
		if uniqErr != nil {
			return changed, false, uniqErr
		}
		result := db.Model(&models.Link{}).
			Where("id = ? AND (click_count <> ? OR unique_click_count <> ?)", id, total, unique).
			UpdateColumns(map[string]any{
				"click_count":        total,
				"unique_click_count": unique,
			})
		if result.Error != nil {
			return changed, false, fmt.Errorf("reconcile link %s: %w", id, result.Error)
		}
		if result.RowsAffected > 0 {
			changed++
		}
	}

	next := ""
	done := len(ids) < reconcileBatch
	if !done {
		next = ids[len(ids)-1]
	}
	if err = repo.saveCursor(ctx, cursorRollupName, next); err != nil {
		return changed, false, err
	}
	return changed, done, nil
}

func (repo *linkRepository) cursorPosition(ctx context.Context, name string) (string, error) {
	var row models.MaintenanceCursor
	err := repo.Pool().DB(ctx, false).Where("name = ?", name).First(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", nil
		}
		return "", fmt.Errorf("read maintenance cursor: %w", err)
	}
	return row.Position, nil
}

func (repo *linkRepository) saveCursor(ctx context.Context, name string, position string) error {
	db := repo.Pool().DB(ctx, false)
	var row models.MaintenanceCursor
	err := db.Where("name = ?", name).First(&row).Error
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("load maintenance cursor: %w", err)
		}
		row.Name = name
		row.Position = position
		row.GenID(ctx)
		if err = db.Create(&row).Error; err != nil {
			if data.ErrorIsDuplicateKey(err) {
				return db.Model(&models.MaintenanceCursor{}).Where("name = ?", name).Update("position", position).Error
			}
			return fmt.Errorf("create maintenance cursor: %w", err)
		}
		return nil
	}
	result := db.Model(&models.MaintenanceCursor{}).Where("id = ?", row.GetID()).Update("position", position)
	if result.Error != nil {
		return fmt.Errorf("save maintenance cursor: %w", result.Error)
	}
	return nil
}

func (repo *linkRepository) IncrementClickCount(ctx context.Context, id string, totalDelta int64, uniqueDelta int64) error {
	updates := map[string]any{
		"click_count": gorm.Expr("click_count + ?", totalDelta),
	}
	if uniqueDelta > 0 {
		updates["unique_click_count"] = gorm.Expr("unique_click_count + ?", uniqueDelta)
	}

	// Counters deliberately leave version alone so traffic does not make
	// concurrent admin edits fail their optimistic-lock check.
	if err := repo.updateColumnsByID(ctx, id, updates); err != nil {
		return fmt.Errorf("increment click count: %w", err)
	}
	return nil
}
