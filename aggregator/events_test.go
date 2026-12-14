package aggregator

import (
	"app/base"
	"app/base/core"
	"app/base/database"
	"app/base/models"
	"app/base/mqueue"
	"app/base/types"
	"app/base/utils"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"gorm.io/gorm"
)

var (
	recountWorkspace = uuid.MustParse("00000000-0000-0000-0000-000000000001")
	otherWorkspace   = uuid.MustParse("00000000-0000-0000-0000-000000000002")
)

func TestSameSecondProducedAtIsNotOlderAfterRoundTrip(t *testing.T) {
	second := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	updated := second.Add(400 * time.Millisecond)
	producedAt := second.Add(800 * time.Millisecond)
	msg := toKafkaMessage(t, mqueue.AdvisoryUpdateEvent{
		RhAccountID: 1,
		WorkspaceID: recountWorkspace,
		AdvisoryIDs: []int64{1},
		ProducedAt:  types.Rfc3339TimestampWithZ(producedAt),
	})

	var event mqueue.AdvisoryUpdateEvent
	assert.NoError(t, sonic.Unmarshal(msg.Value, &event))
	got := event.ProducedAt.Time()
	assert.NotNil(t, got)
	assert.True(t, got.Equal(producedAt))
	assert.False(t, updated.After(*got))
}

func TestDedupeAdvisoryUpdatesKeepsYoungestProducedAt(t *testing.T) {
	older := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	newer := older.Add(time.Minute)
	events := []mqueue.AdvisoryUpdateEvent{
		{RhAccountID: 2, WorkspaceID: recountWorkspace, AdvisoryIDs: []int64{5},
			ProducedAt: types.Rfc3339TimestampWithZ(older)},
		{RhAccountID: 1, WorkspaceID: otherWorkspace, AdvisoryIDs: []int64{2, 1},
			ProducedAt: types.Rfc3339TimestampWithZ(older)},
		{RhAccountID: 1, WorkspaceID: recountWorkspace, AdvisoryIDs: []int64{2, 1},
			ProducedAt: types.Rfc3339TimestampWithZ(older)},
		{RhAccountID: 1, WorkspaceID: recountWorkspace, AdvisoryIDs: []int64{1},
			ProducedAt: types.Rfc3339TimestampWithZ(newer)},
	}

	got := groupAdvisoryUpdates(events)

	assert.Equal(t, []advisoryRecount{
		{RhAccountID: 1, WorkspaceID: recountWorkspace, AdvisoryID: 1, ProducedAt: newer},
		{RhAccountID: 1, WorkspaceID: recountWorkspace, AdvisoryID: 2, ProducedAt: older},
		{RhAccountID: 1, WorkspaceID: otherWorkspace, AdvisoryID: 1, ProducedAt: older},
		{RhAccountID: 1, WorkspaceID: otherWorkspace, AdvisoryID: 2, ProducedAt: older},
		{RhAccountID: 2, WorkspaceID: recountWorkspace, AdvisoryID: 5, ProducedAt: older},
	}, got)
}

func toKafkaMessage(t *testing.T, event mqueue.AdvisoryUpdateEvent) mqueue.KafkaMessage {
	t.Helper()
	data, err := sonic.Marshal(event)
	assert.Nil(t, err)
	return mqueue.KafkaMessage{Value: data}
}

func TestBufferedEventsProcessedOnBatchThreshold(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()

	defer database.DeleteAccountAdvisoryByAccount(t, 1)

	assert.Nil(t, database.TestDB().
		Where("rh_account_id = 1 AND workspace_id = ? AND advisory_id = 1", otherWorkspace).
		Delete(&models.AccountAdvisory{}).Error)
	assert.Nil(t, database.TestDB().Create(&models.AccountAdvisory{
		AdvisoryID: 1, RhAccountID: 1, WorkspaceID: otherWorkspace,
		SystemsInstallable: 77, SystemsApplicable: 77,
	}).Error)

	msg := toKafkaMessage(t, mqueue.AdvisoryUpdateEvent{
		RhAccountID: 1, WorkspaceID: recountWorkspace, AdvisoryIDs: []int64{2, 1},
		ProducedAt: types.Rfc3339TimestampWithZ(time.Now().Add(time.Hour)),
	})
	assert.Nil(t, advisoryUpdateHandler(base.Context, []mqueue.KafkaMessage{msg, msg, msg}))

	var count int64
	assert.Nil(t, database.TestDB().Table("account_advisory").
		Where("rh_account_id = 1 AND workspace_id = ? AND advisory_id IN (?)", recountWorkspace, []int64{1, 2}).
		Count(&count).Error)
	assert.Equal(t, int64(2), count)

	installable := database.PluckInt(database.TestDB().Table("account_advisory").
		Where("rh_account_id = 1 AND workspace_id = ? AND advisory_id = 1", otherWorkspace),
		"systems_installable")
	assert.Equal(t, 77, installable)
}

func TestRecountUpdatesCountsAndDeletesEmpty(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()

	database.DeleteAccountAdvisory(t, 1, recountWorkspace.String(), []int64{1, 9})
	t.Cleanup(func() {
		database.DeleteAccountAdvisory(t, 1, recountWorkspace.String(), []int64{1, 9})
	})

	assert.Nil(t, database.TestDB().Create(&models.AccountAdvisory{
		AdvisoryID: 1, RhAccountID: 1, WorkspaceID: recountWorkspace,
		SystemsInstallable: 99, SystemsApplicable: 99,
	}).Error)

	assert.Nil(t, recountAdvisory(database.TestDB(), 1, recountWorkspace, 1, time.Now().Add(time.Hour)))

	var expected int
	assert.Nil(t, database.TestDB().Raw(`
		SELECT count(sa.*) FILTER (WHERE sa.status_id = 0)
		  FROM system_advisories sa
		  JOIN system_inventory si
		    ON sa.rh_account_id = si.rh_account_id AND sa.system_id = si.id
		  JOIN system_patch sp
		    ON si.id = sp.system_id AND sp.rh_account_id = si.rh_account_id
		 WHERE sp.last_evaluation IS NOT NULL
		   AND si.stale = FALSE
		   AND sa.rh_account_id = ?
		   AND si.workspace_id = ?
		   AND sa.advisory_id = ?`,
		1, recountWorkspace, 1).Scan(&expected).Error)

	got := database.PluckInt(database.TestDB().Table("account_advisory").
		Where("rh_account_id = 1 AND workspace_id = ? AND advisory_id = 1", recountWorkspace),
		"systems_installable")
	assert.Equal(t, expected, got)
	assert.NotEqual(t, 99, got)

	assert.Nil(t, database.TestDB().Create(&models.AccountAdvisory{
		AdvisoryID: 9, RhAccountID: 1, WorkspaceID: recountWorkspace,
		SystemsInstallable: 1, SystemsApplicable: 1,
	}).Error)
	assert.Nil(t, recountAdvisory(database.TestDB(), 1, recountWorkspace, 9, time.Now().Add(time.Hour)))

	var left int64
	assert.Nil(t, database.TestDB().Table("account_advisory").
		Where("rh_account_id = 1 AND workspace_id = ? AND advisory_id = 9", recountWorkspace).
		Count(&left).Error)
	assert.Equal(t, int64(0), left)
}

func setAdvisoryUpdated(t *testing.T, advisoryID int64, installable int, updated time.Time) {
	t.Helper()
	database.DeleteAccountAdvisory(t, 1, recountWorkspace.String(), []int64{advisoryID})
	assert.Nil(t, database.TestDB().Create(&models.AccountAdvisory{
		AdvisoryID: advisoryID, RhAccountID: 1, WorkspaceID: recountWorkspace,
		SystemsInstallable: installable, SystemsApplicable: installable,
	}).Error)
	assert.Nil(t, database.TestDB().Model(&models.AccountAdvisory{}).
		Where("rh_account_id = 1 AND workspace_id = ? AND advisory_id = ?", recountWorkspace, advisoryID).
		UpdateColumns(map[string]interface{}{
			"systems_installable": installable,
			"systems_applicable":  installable,
			"updated":             updated,
		}).Error)
}

// nolint: funlen
func TestRecountUsesCountSnapshotTimestamp(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()

	db := database.TestDB()
	workspaceID := uuid.New()
	inventory := models.SystemInventory{
		InventoryID: uuid.New(),
		RhAccountID: 1,
		DisplayName: uuid.NewString(),
		Tags:        []byte("[]"),
		WorkspaceID: workspaceID,
	}
	assert.NoError(t, db.Create(&inventory).Error)
	assert.NoError(t, db.Create(&models.SystemAdvisories{
		RhAccountID: inventory.RhAccountID,
		SystemID:    inventory.ID,
		AdvisoryID:  1,
		StatusID:    0,
	}).Error)
	t.Cleanup(func() {
		assert.NoError(t, db.Where("rh_account_id = ? AND workspace_id = ? AND advisory_id = ?",
			inventory.RhAccountID, workspaceID, 1).Delete(&models.AccountAdvisory{}).Error)
		assert.NoError(t, db.Where("rh_account_id = ? AND system_id = ?",
			inventory.RhAccountID, inventory.ID).Delete(&models.SystemAdvisories{}).Error)
		assert.NoError(t, db.Where("rh_account_id = ? AND id = ?",
			inventory.RhAccountID, inventory.ID).Delete(&models.SystemInventory{}).Error)
	})

	var producedAt time.Time
	var injected bool
	callbackName := "test_recount_uses_count_snapshot_timestamp"
	assert.NoError(t, db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table != "account_advisory" || injected {
			return
		}
		injected = true
		if err := database.TestDB().Model(&models.SystemInventory{}).
			Where("rh_account_id = ? AND id = ?", inventory.RhAccountID, inventory.ID).
			Update("stale", true).Error; err != nil {
			_ = tx.AddError(err)
			return
		}
		var err error
		producedAt, err = database.Now(database.TestDB())
		if err != nil {
			_ = tx.AddError(err)
		}
	}))
	t.Cleanup(func() {
		assert.NoError(t, db.Callback().Create().Remove(callbackName))
	})

	assert.NoError(t, recountAdvisory(db, inventory.RhAccountID, workspaceID, 1, time.Now()))
	assert.True(t, injected, "the test callback should run during the first cache upsert")
	assert.False(t, producedAt.IsZero())
	assert.NoError(t, db.Callback().Create().Remove(callbackName))
	assert.NoError(t, recountAdvisory(db, inventory.RhAccountID, workspaceID, 1, producedAt))

	var rows int64
	assert.NoError(t, db.Model(&models.AccountAdvisory{}).
		Where("rh_account_id = ? AND workspace_id = ? AND advisory_id = ?",
			inventory.RhAccountID, workspaceID, 1).Count(&rows).Error)
	assert.Zero(t, rows, "the follow-up event should remove the aggregate after the host becomes stale")
}

func TestRecountSkipsWhenUpdatedIsYoungerThanProducedAt(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()
	t.Cleanup(func() { database.DeleteAccountAdvisory(t, 1, recountWorkspace.String(), []int64{1}) })

	producedAt := time.Now().UTC().Truncate(time.Microsecond)
	setAdvisoryUpdated(t, 1, 99, producedAt.Add(time.Hour))

	assert.Nil(t, recountAdvisory(database.TestDB(), 1, recountWorkspace, 1, producedAt))

	got := database.PluckInt(database.TestDB().Table("account_advisory").
		Where("rh_account_id = 1 AND workspace_id = ? AND advisory_id = 1", recountWorkspace),
		"systems_installable")
	assert.Equal(t, 99, got)
}

func TestRecountRunsWhenUpdatedIsOlderOrEqual(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()
	t.Cleanup(func() { database.DeleteAccountAdvisory(t, 1, recountWorkspace.String(), []int64{1}) })

	producedAt := time.Now().UTC().Truncate(time.Microsecond)
	var counts []advisoryRecountCount
	assert.Nil(t, database.TestDB().Raw(advisoryCountSQL, 1, int64(1), 1, recountWorkspace).Scan(&counts).Error)
	if !assert.NotEmpty(t, counts) {
		return
	}
	expected := counts[0].SystemsInstallable

	assertRecounted := func() {
		t.Helper()
		var rows int64
		assert.Nil(t, database.TestDB().Table("account_advisory").
			Where("rh_account_id = 1 AND workspace_id = ? AND advisory_id = 1", recountWorkspace).
			Count(&rows).Error)
		assert.Equal(t, int64(1), rows)
		got := database.PluckInt(database.TestDB().Table("account_advisory").
			Where("rh_account_id = 1 AND workspace_id = ? AND advisory_id = 1", recountWorkspace),
			"systems_installable")
		assert.Equal(t, expected, got)
	}

	setAdvisoryUpdated(t, 1, 99, producedAt.Add(-time.Hour))
	assert.Nil(t, recountAdvisory(database.TestDB(), 1, recountWorkspace, 1, producedAt))
	assertRecounted()

	setAdvisoryUpdated(t, 1, 99, producedAt)
	assert.Nil(t, recountAdvisory(database.TestDB(), 1, recountWorkspace, 1, producedAt))
	assertRecounted()
}

func TestRecountAdvisoryWaitsForKeyLock(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()
	database.DeleteAccountAdvisory(t, 1, recountWorkspace.String(), []int64{1})
	t.Cleanup(func() { database.DeleteAccountAdvisory(t, 1, recountWorkspace.String(), []int64{1}) })

	hold := database.TestDB().Begin()
	t.Cleanup(func() { _ = hold.Rollback().Error })
	lockKey := advisoryRecountLockKey(1, recountWorkspace, 1)
	assert.Nil(t, hold.Exec("SELECT pg_advisory_xact_lock(?::integer, hashtext(?))",
		accountAdvisoryLockNamespace, lockKey).Error)

	done := make(chan error, 1)
	go func() {
		done <- recountAdvisory(database.TestDB(), 1, recountWorkspace, 1, time.Now().Add(time.Hour))
	}()

	deadline := time.Now().Add(2 * time.Second)
	waiting := 0
	for time.Now().Before(deadline) {
		assert.Nil(t, database.TestDB().Raw(`
			SELECT count(*) FROM pg_stat_activity
			 WHERE wait_event_type = 'Lock'
			   AND wait_event = 'advisory'
			   AND query LIKE 'SELECT pg_advisory_xact_lock%'`).Scan(&waiting).Error)
		if waiting > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	assert.Greater(t, waiting, 0, "recount should wait on the key lock")

	var beforeRelease time.Time
	assert.Nil(t, hold.Raw("SELECT statement_timestamp()").Scan(&beforeRelease).Error)
	assert.Nil(t, hold.Rollback().Error)
	select {
	case err := <-done:
		assert.Nil(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("recount did not finish after the key lock was released")
	}

	var row models.AccountAdvisory
	assert.Nil(t, database.TestDB().
		Where("rh_account_id = 1 AND workspace_id = ? AND advisory_id = 1", recountWorkspace).
		Take(&row).Error)
	assert.False(t, row.Updated.Before(beforeRelease), "recount should record when it upserts after the lock wait")
}
