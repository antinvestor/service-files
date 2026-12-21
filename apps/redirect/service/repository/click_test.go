package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/antinvestor/service-files/apps/redirect/config"
	"github.com/antinvestor/service-files/apps/redirect/service/business"
	"github.com/antinvestor/service-files/apps/redirect/service/capture"
	"github.com/antinvestor/service-files/apps/redirect/service/models"
	"github.com/antinvestor/service-files/apps/redirect/service/queue"
	"github.com/antinvestor/service-files/apps/redirect/service/repository"
	"github.com/pitabwire/frame/v3"
	fconfig "github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/frametests/deps/testpostgres"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type ClickRepositoryTestSuite struct {
	frametests.FrameBaseTestSuite
}

func TestClickRepositoryTestSuite(t *testing.T) {
	suite.Run(t, new(ClickRepositoryTestSuite))
}

func (s *ClickRepositoryTestSuite) SetupSuite() {
	s.InitResourceFunc = func(_ context.Context) []definition.TestResource {
		return []definition.TestResource{
			testpostgres.NewWithOpts("redirect_click_test", definition.WithUserName("test")),
		}
	}
	s.FrameBaseTestSuite.SetupSuite()
}

type clickFixture struct {
	ctx    context.Context
	clicks repository.ClickRepository
	links  repository.LinkRepository
	biz    business.ClickBusiness
}

func (s *ClickRepositoryTestSuite) open(t *testing.T) clickFixture {
	t.Helper()
	dep := definition.NewDependancyOption("default", util.RandomAlphaNumericString(8), s.Resources())
	ctx := t.Context()
	cfg, err := fconfig.FromEnv[config.RedirectConfig]()
	require.NoError(t, err)
	cfg.ServerPort = ""
	cfg.DatabaseMigrate = true
	cfg.DatabaseMaxOpenConnections = 2
	cfg.DatabaseMaxIdleConnections = 0
	cfg.AuthorizationMode = fconfig.AuthorizationModeDisabled

	testDS, cleanup, err := dep.ByIsDatabase(ctx).GetRandomisedDS(ctx, dep.Prefix())
	require.NoError(t, err)
	t.Cleanup(func() { cleanup(ctx) })
	cfg.DatabasePrimaryURL = []string{testDS.String()}
	cfg.DatabaseReplicaURL = []string{}

	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithName("redirect click tests"),
		frame.WithConfig(&cfg), frame.WithDatastore(), frametests.WithNoopDriver())
	t.Cleanup(func() { svc.Stop(ctx) })

	dbManager := svc.DatastoreManager()
	dbPool := dbManager.GetPool(ctx, datastore.DefaultPoolName)
	migrationPool := dbManager.GetPool(ctx, datastore.DefaultMigrationPoolName)
	require.NotNil(t, migrationPool)
	require.NoError(t, dbManager.Migrate(ctx, migrationPool, "../../migrations/0001",
		models.Link{}, models.Click{}, models.MaintenanceCursor{}))

	biz, err := business.NewClickBusiness(dbPool, business.ClickOptions{
		Retention:       48 * time.Hour,
		BackupRetention: 24 * time.Hour,
	})
	require.NoError(t, err)
	return clickFixture{
		ctx:    ctx,
		clicks: repository.NewClickRepository(dbPool),
		links:  repository.NewLinkRepository(dbPool),
		biz:    biz,
	}
}

func (s *ClickRepositoryTestSuite) TestRecord_StoresHashesAndIsIdempotent() {
	t := s.T()
	fx := s.open(t)
	link := &models.Link{
		Slug:           "s" + util.RandomAlphaNumericString(8),
		DestinationURL: "https://example.com/" + util.IDString(),
		AffiliateID:    "canonical_job_9",
		State:          models.LinkStateActive,
	}
	require.NoError(t, fx.links.Create(fx.ctx, link))

	msg := &capture.Click{
		IdempotencyKey: "click-1",
		LinkID:         link.GetID(),
		AffiliateID:    "canonical_job_9",
		Slug:           link.Slug,
		IPHash:         capture.Hash("salt", "203.0.113.8"),
		UserAgentHash:  capture.Hash("salt", "Mozilla/5.0"),
		Country:        "KE",
		DeviceType:     int32(models.DeviceTypeDesktop),
		Browser:        "Chrome",
		OccurredAt:     time.Now().UTC(),
	}
	require.NoError(t, fx.biz.RecordCaptured(fx.ctx, msg))
	require.NoError(t, fx.biz.RecordCaptured(fx.ctx, msg))

	stored, err := fx.clicks.ListByLinkID(fx.ctx, link.GetID(), time.Time{}, time.Time{}, 10, 0)
	require.NoError(t, err)
	require.Len(t, stored, 1, "a redelivered idempotency key must not insert a second click")
	require.Equal(t, msg.IPHash, stored[0].IPHash)
	require.Equal(t, msg.UserAgentHash, stored[0].UserAgentHash)
	require.Empty(t, stored[0].LegacyIPAddress)
	require.Empty(t, stored[0].LegacyUserAgent)
	require.Equal(t, "canonical_job_9", stored[0].AffiliateID)
	require.NotContains(t, stored[0].IPHash, "203.0.113")

	linkGot, err := fx.links.GetByID(fx.ctx, link.GetID())
	require.NoError(t, err)
	require.EqualValues(t, 1, linkGot.ClickCount)
	require.EqualValues(t, 1, linkGot.UniqueClickCount)
}

func (s *ClickRepositoryTestSuite) TestRecord_BotIsNotAUniqueVisitor() {
	t := s.T()
	fx := s.open(t)
	link := createLink(fx.ctx, t, fx.links)
	msg := &capture.Click{
		IdempotencyKey: "bot-1",
		LinkID:         link.GetID(),
		IPHash:         capture.Hash("salt", "203.0.113.9"),
		IsBot:          true,
		DeviceType:     int32(models.DeviceTypeBot),
		OccurredAt:     time.Now().UTC(),
	}
	require.NoError(t, fx.biz.RecordCaptured(fx.ctx, msg))
	got, err := fx.links.GetByID(fx.ctx, link.GetID())
	require.NoError(t, err)
	require.EqualValues(t, 1, got.ClickCount)
	require.Zero(t, got.UniqueClickCount)
}

func (s *ClickRepositoryTestSuite) TestHashLegacyPII_BacksUpThenBlanksRawValues() {
	t := s.T()
	fx := s.open(t)
	link := createLink(fx.ctx, t, fx.links)
	raw := &models.Click{
		LinkID:          link.GetID(),
		AffiliateID:     "canonical_job_1",
		IdempotencyKey:  "legacy-row",
		LegacyIPAddress: "198.51.100.10",
		LegacyUserAgent: "Mozilla/5.0 (compatible; bingbot/2.0)",
	}
	require.NoError(t, fx.clicks.Create(fx.ctx, raw))

	_, err := fx.clicks.HashLegacyPII(fx.ctx, "")
	require.Error(t, err, "hashing must refuse to run without a salt while raw rows remain")

	n, err := fx.clicks.HashLegacyPII(fx.ctx, "salt")
	require.NoError(t, err)
	require.Equal(t, 1, n)

	stored, err := fx.clicks.GetByID(fx.ctx, raw.GetID())
	require.NoError(t, err)
	require.Empty(t, stored.LegacyIPAddress)
	require.Empty(t, stored.LegacyUserAgent)
	require.Equal(t, capture.Hash("salt", "198.51.100.10"), stored.IPHash)
	require.Equal(t, capture.Hash("salt", raw.LegacyUserAgent), stored.UserAgentHash)
	require.True(t, stored.IsBot)
	require.Equal(t, "canonical_job_1", stored.AffiliateID)

	var backupIP string
	err = fx.clicks.Pool().DB(fx.ctx, false).Table("clicks_pii_backup").
		Select("ip_address").Where("id = ?", raw.GetID()).Scan(&backupIP).Error
	require.NoError(t, err)
	require.Equal(t, "198.51.100.10", backupIP)

	again, err := fx.clicks.HashLegacyPII(fx.ctx, "salt")
	require.NoError(t, err)
	require.Zero(t, again)
}

func (s *ClickRepositoryTestSuite) TestRetention_DeletesOldClicksAndHashedBackupOnly() {
	t := s.T()
	fx := s.open(t)
	link := createLink(fx.ctx, t, fx.links)
	old := &models.Click{
		LinkID:         link.GetID(),
		IdempotencyKey: "old",
		IPHash:         capture.Hash("salt", "203.0.113.1"),
	}
	require.NoError(t, fx.clicks.Create(fx.ctx, old))
	require.NoError(t, fx.clicks.Pool().DB(fx.ctx, false).Model(&models.Click{}).
		Where("id = ?", old.GetID()).
		UpdateColumns(map[string]any{"created_at": time.Now().UTC().Add(-72 * time.Hour)}).Error)
	recent := &capture.Click{
		IdempotencyKey: "recent",
		LinkID:         link.GetID(),
		IPHash:         capture.Hash("salt", "203.0.113.2"),
		OccurredAt:     time.Now().UTC(),
	}
	require.NoError(t, fx.biz.RecordCaptured(fx.ctx, recent))

	raw := &models.Click{
		LinkID:          link.GetID(),
		IdempotencyKey:  "still-raw",
		LegacyIPAddress: "203.0.113.3",
	}
	require.NoError(t, fx.clicks.Create(fx.ctx, raw))
	require.NoError(t, fx.clicks.Pool().DB(fx.ctx, false).Exec(
		"INSERT INTO clicks_pii_backup (id, link_id, ip_address, user_agent, created_at, backed_up_at) VALUES (?, ?, ?, '', ?, ?)",
		raw.GetID(), link.GetID(), "203.0.113.3", raw.CreatedAt, time.Now().UTC().Add(-48*time.Hour),
	).Error)
	require.NoError(t, fx.clicks.Pool().DB(fx.ctx, false).Exec(
		"INSERT INTO clicks_pii_backup (id, link_id, ip_address, user_agent, created_at, backed_up_at) VALUES (?, ?, ?, '', ?, ?)",
		old.GetID(), link.GetID(), "203.0.113.1", old.CreatedAt, time.Now().UTC().Add(-48*time.Hour),
	).Error)

	deleted, err := fx.biz.RunRetention(fx.ctx)
	require.NoError(t, err)
	require.GreaterOrEqual(t, deleted, int64(1))

	_, err = fx.clicks.GetByID(fx.ctx, old.GetID())
	require.Error(t, err, "clicks past retention are removed")
	kept, err := fx.clicks.ListByLinkID(fx.ctx, link.GetID(), time.Time{}, time.Time{}, 10, 0)
	require.NoError(t, err)
	require.NotEmpty(t, kept)

	var rawBackup int64
	require.NoError(t, fx.clicks.Pool().DB(fx.ctx, false).Table("clicks_pii_backup").
		Where("id = ?", raw.GetID()).Count(&rawBackup).Error)
	require.EqualValues(t, 1, rawBackup, "backup of a row that is still raw must be kept")
}

func (s *ClickRepositoryTestSuite) TestRollup_RewritesDriftedCounters() {
	t := s.T()
	fx := s.open(t)
	link := createLink(fx.ctx, t, fx.links)
	require.NoError(t, fx.biz.RecordCaptured(fx.ctx, &capture.Click{
		IdempotencyKey: "r1",
		LinkID:         link.GetID(),
		IPHash:         capture.Hash("salt", "203.0.113.4"),
		OccurredAt:     time.Now().UTC(),
	}))
	require.NoError(t, fx.links.Pool().DB(fx.ctx, false).Model(&models.Link{}).
		Where("id = ?", link.GetID()).
		UpdateColumns(map[string]any{"click_count": 0, "unique_click_count": 0}).Error)

	changed, err := fx.biz.RunRollup(fx.ctx)
	require.NoError(t, err)
	require.Equal(t, 1, changed)
	got, err := fx.links.GetByID(fx.ctx, link.GetID())
	require.NoError(t, err)
	require.EqualValues(t, 1, got.ClickCount)
	require.EqualValues(t, 1, got.UniqueClickCount)
}

func (s *ClickRepositoryTestSuite) TestClickWorker_PersistsPublishedPayload() {
	t := s.T()
	fx := s.open(t)
	link := createLink(fx.ctx, t, fx.links)
	worker := &queue.ClickWorker{Clicks: fx.biz}
	body := []byte(`{"idempotency_key":"q1","link_id":"` + link.GetID() + `","affiliate_id":"canonical_job_7","slug":"` + link.Slug + `","ip_hash":"abc","user_agent_hash":"def","country":"KE","occurred_at":"2026-12-15T00:00:00Z"}`)
	require.NoError(t, worker.Handle(fx.ctx, nil, body))
	require.NoError(t, worker.Handle(fx.ctx, nil, body))
	rows, err := fx.clicks.ListByAffiliateID(fx.ctx, "canonical_job_7", time.Time{}, time.Time{}, 10, 0)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "abc", rows[0].IPHash)
	require.Equal(t, "canonical_job_7", rows[0].AffiliateID)
}
