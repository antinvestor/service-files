package repository_test

import (
	"context"
	"testing"

	"github.com/antinvestor/service-files/apps/default/service/storage/models"
	"github.com/antinvestor/service-files/apps/default/service/storage/repository"
	"github.com/antinvestor/service-files/apps/default/service/tests"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"gorm.io/gorm"
)

type ObjectReleaseTestSuite struct {
	tests.BaseTestSuite
}

func TestObjectReleaseTestSuite(t *testing.T) {
	suite.Run(t, new(ObjectReleaseTestSuite))
}

// The reference count of a release must see every tenant's rows: an object
// shared by content with another tenant stays until its last reference goes.
// Tenant A's own transactions must still not see tenant B's row.
func (suite *ObjectReleaseTestSuite) TestReleaseObject_CountsEveryTenantsReferences() {
	suite.WithTestDependancies(suite.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, res := suite.CreateService(t, dep)
		repo := res.MediaRepository
		ctxA := tenantCtx(ctx, "tenant-rel-a", "partition-rel-a")
		ctxB := tenantCtx(ctx, "tenant-rel-b", "partition-rel-b")

		key := "a/b/" + util.IDString() + "/file"
		newRow := func(owner string) *models.MediaMetadata {
			return &models.MediaMetadata{
				OwnerID: owner, Hash: "hash-rel", Public: true,
				BucketName: "public-bkt", ObjectKey: key, Properties: data.JSONMap{},
			}
		}
		mine, other := newRow("owner-a"), newRow("owner-b")
		require.NoError(t, repo.Create(ctxA, mine))
		require.NoError(t, repo.Create(ctxB, other))

		// Precondition: a transaction bound to tenant A cannot see B's row.
		require.NoError(t, repo.Pool().DB(ctxA, false).Transaction(func(tx *gorm.DB) error {
			var n int64
			require.NoError(t, tx.Model(&models.MediaMetadata{}).
				Where("bucket_name = ? AND object_key = ?", "public-bkt", key).Count(&n).Error)
			require.Equal(t, int64(1), n, "RLS must hide tenant B's row from tenant A")
			return nil
		}))

		removed := 0
		remove := func(context.Context) error { removed++; return nil }

		ref := repository.ObjectRef{Bucket: "public-bkt", Key: key, ExcludeID: mine.GetID()}
		require.NoError(t, repo.ReleaseObject(ctxA, ref, mine.GetID(), remove))
		require.Zero(t, removed, "tenant B still references the object")

		ref = repository.ObjectRef{Bucket: "public-bkt", Key: key, ExcludeID: other.GetID()}
		require.NoError(t, repo.ReleaseObject(ctxB, ref, other.GetID(), remove))
		require.Equal(t, 1, removed, "the last reference removes the object")
	})
}
