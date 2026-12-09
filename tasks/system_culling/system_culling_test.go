package system_culling

import (
	"app/base/core"
	"app/base/database"
	"app/base/models"
	"app/base/mqueue"
	"app/base/types"
	"app/base/utils"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"gorm.io/gorm"
)

var staleDate, _ = time.Parse(types.Rfc3339NoTz, "2006-01-02T15:04:05-07:00")

func loadAllSystemInventories(t *testing.T, db *gorm.DB) []models.SystemInventory {
	t.Helper()
	var rows []models.SystemInventory
	assert.NoError(t, db.Model(&models.SystemInventory{}).Order("rh_account_id, id").Find(&rows).Error)
	return rows
}

func updateInventoryStaleFields(t *testing.T, db *gorm.DB, inv *models.SystemInventory,
	staleTS, staleWarnTS *time.Time, stale bool,
) {
	t.Helper()
	assert.NoError(t, db.Model(&models.SystemInventory{}).
		Where("id = ? AND rh_account_id = ?", inv.ID, inv.RhAccountID).
		Updates(map[string]interface{}{
			"stale_timestamp":         staleTS,
			"stale_warning_timestamp": staleWarnTS,
			"stale":                   stale,
		}).Error)
}

func TestSingleSystemStale(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()

	var inv models.SystemInventory
	assert.NotNil(t, staleDate)
	assert.NoError(t, database.TestDB().Where("stale = ?", false).Order("rh_account_id, id").First(&inv).Error)

	updateInventoryStaleFields(t, database.TestDB(), &inv, &staleDate, &staleDate, false)

	nMarked, err := markSystemsStale(database.TestDB(), 0, &mqueue.MockKafkaWriter{})
	assert.NoError(t, err)
	assert.Equal(t, int64(0), nMarked)

	nMarked, err = markSystemsStale(database.TestDB(), 1, &mqueue.MockKafkaWriter{})
	assert.NoError(t, err)
	assert.Equal(t, int64(1), nMarked)

	var updated models.SystemInventory
	assert.NoError(t, database.TestDB().First(&updated, "rh_account_id = ? AND id = ?", inv.RhAccountID, inv.ID).Error)
	assert.True(t, updated.Stale, "System should be marked stale")

	futureDate := time.Now().Add(24 * time.Hour)
	updateInventoryStaleFields(t, database.TestDB(), &inv, &futureDate, &futureDate, true)

	nMarked, err = markSystemsStale(database.TestDB(), 1, &mqueue.MockKafkaWriter{})
	assert.NoError(t, err)
	assert.Equal(t, int64(1), nMarked)

	assert.NoError(t, database.TestDB().First(&updated, "rh_account_id = ? AND id = ?", inv.RhAccountID, inv.ID).Error)
	assert.False(t, updated.Stale, "System should be marked not stale")

	// Cleanup fixture state
	updateInventoryStaleFields(t, database.TestDB(), &inv, nil, nil, false)
}

func TestMarkSystemsStale(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()

	assert.NotNil(t, staleDate)
	inventories := loadAllSystemInventories(t, database.TestDB())
	for i := range inventories {
		assert.NotEqual(t, 0, inventories[i].ID)
		assert.False(t, inventories[i].Stale, "No systems should start stale")
		updateInventoryStaleFields(t, database.TestDB(), &inventories[i], &staleDate, &staleDate, false)
	}

	nMarked, err := markSystemsStale(database.TestDB(), 500, &mqueue.MockKafkaWriter{})
	assert.NoError(t, err)
	assert.Equal(t, int64(18), nMarked)

	inventories = loadAllSystemInventories(t, database.TestDB())
	for i := range inventories {
		assert.True(t, inventories[i].Stale, "All systems should be marked stale")
		// Clean up fixture
		updateInventoryStaleFields(t, database.TestDB(), &inventories[i], nil, nil, false)
	}
}

func TestMarkSystemsNotStale(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()

	assert.NotNil(t, staleDate)
	futureDate := time.Now().Add(24 * time.Hour)

	inventories := loadAllSystemInventories(t, database.TestDB())
	for i := range inventories {
		assert.False(t, inventories[i].Stale, "fixture: systems should start non-stale")
		updateInventoryStaleFields(t, database.TestDB(), &inventories[i], &staleDate, &staleDate, inventories[i].Stale)
	}
	nMarked, err := markSystemsStale(database.TestDB(), 500, &mqueue.MockKafkaWriter{})
	assert.NoError(t, err)
	assert.Equal(t, int64(18), nMarked)

	inventories = loadAllSystemInventories(t, database.TestDB())
	for i := range inventories {
		assert.True(t, inventories[i].Stale, "all systems should be stale before un-staling")
		updateInventoryStaleFields(t, database.TestDB(), &inventories[i], &futureDate, &futureDate, true)
	}

	nMarked, err = markSystemsStale(database.TestDB(), 500, &mqueue.MockKafkaWriter{})
	assert.NoError(t, err)
	assert.Equal(t, int64(18), nMarked)

	inventories = loadAllSystemInventories(t, database.TestDB())
	for i := range inventories {
		assert.False(t, inventories[i].Stale, "all systems should be marked not stale")
	}
}

type staleRecountTestWriter struct {
	t             *testing.T
	systemID      int64
	accountID     int
	workspace     uuid.UUID
	expectedStale bool
	writeErr      error
	events        []mqueue.AdvisoryUpdateEvent
}

var _ mqueue.Writer = (*staleRecountTestWriter)(nil)

func (w *staleRecountTestWriter) WriteMessages(_ context.Context, messages ...mqueue.KafkaMessage) error {
	w.t.Helper()
	var stale bool
	assert.NoError(w.t, database.TestDB().Model(&models.SystemInventory{}).
		Select("stale").Where("rh_account_id = ? AND id = ?", w.accountID, w.systemID).
		Scan(&stale).Error)
	assert.Equal(w.t, w.expectedStale, stale, "the system change must be committed before the event is published")

	for _, message := range messages {
		var event mqueue.AdvisoryUpdateEvent
		assert.NoError(w.t, sonic.Unmarshal(message.Value, &event))
		assert.Equal(w.t, fmt.Sprint(w.accountID), string(message.Key))
		assert.Equal(w.t, w.accountID, event.RhAccountID)
		assert.Equal(w.t, w.workspace, event.WorkspaceID)
		assert.NotEmpty(w.t, event.AdvisoryIDs)
		assert.False(w.t, event.ProducedAt.Time().IsZero())
		w.events = append(w.events, event)
	}
	return w.writeErr
}

func createStaleRecountFixture(t *testing.T, stale bool, warning time.Time) *models.SystemInventory {
	t.Helper()
	inventory := &models.SystemInventory{
		InventoryID:           uuid.New(),
		RhAccountID:           1,
		DisplayName:           uuid.NewString(),
		Tags:                  []byte("[]"),
		WorkspaceID:           uuid.New(),
		Stale:                 stale,
		StaleWarningTimestamp: &warning,
	}
	assert.NoError(t, database.TestDB().Create(inventory).Error)
	assert.NoError(t, database.TestDB().Create(&models.SystemAdvisories{
		RhAccountID: inventory.RhAccountID,
		SystemID:    inventory.ID,
		AdvisoryID:  1,
		StatusID:    0,
	}).Error)
	t.Cleanup(func() {
		assert.NoError(t, database.TestDB().Where("rh_account_id = ? AND system_id = ?",
			inventory.RhAccountID, inventory.ID).Delete(&models.SystemAdvisories{}).Error)
		assert.NoError(t, database.TestDB().Where("rh_account_id = ? AND id = ?",
			inventory.RhAccountID, inventory.ID).Delete(&models.SystemInventory{}).Error)
	})
	return inventory
}

func TestMarkSystemsStalePublishesAfterCommit(t *testing.T) {
	utils.SkipWithoutDB(t)
	utils.TestLoadEnv("conf/test.env")
	core.SetupTestEnvironment()

	for _, initialState := range []struct {
		stale   bool
		warning time.Time
	}{
		{stale: false, warning: time.Now().Add(-time.Hour)},
		{stale: true, warning: time.Now().Add(time.Hour)},
	} {
		inventory := createStaleRecountFixture(t, initialState.stale, initialState.warning)
		writer := &staleRecountTestWriter{
			t:             t,
			systemID:      inventory.ID,
			accountID:     inventory.RhAccountID,
			workspace:     inventory.WorkspaceID,
			expectedStale: !initialState.stale,
		}

		nMarked, err := markSystemsStale(database.TestDB(), 1, writer)
		assert.NoError(t, err)
		assert.Equal(t, int64(1), nMarked)
		assert.Len(t, writer.events, 1)
		assert.Equal(t, []int64{1}, writer.events[0].AdvisoryIDs)
	}
}

func TestUpdateSystemStaleKeepsRenewedSystemActive(t *testing.T) {
	utils.SkipWithoutDB(t)
	utils.TestLoadEnv("conf/test.env")
	core.SetupTestEnvironment()

	warning := time.Now().Add(-time.Hour)
	inventory := createStaleRecountFixture(t, false, warning)
	cutoff := time.Now()
	newWarning := cutoff.Add(time.Hour)
	assert.NoError(t, database.TestDB().Model(&models.SystemInventory{}).
		Where("rh_account_id = ? AND id = ?", inventory.RhAccountID, inventory.ID).
		Update("stale_warning_timestamp", newWarning).Error)

	change, err := updateSystemStale(database.TestDB(), staleSystemCandidate{
		RhAccountID: inventory.RhAccountID,
		ID:          inventory.ID,
	}, cutoff)

	assert.NoError(t, err)
	assert.Nil(t, change, "a renewed warning timestamp should cancel the stale transition")
}

func TestPublishAdvisoryRecountsChunksIDs(t *testing.T) {
	writer := &mqueue.MockKafkaWriter{}
	advisoryIDs := make([]int64, advisoryUpdateBatchSize+1)
	for i := range advisoryIDs {
		advisoryIDs[i] = int64(i + 1)
	}
	producedAt := time.Now().UTC()
	event := mqueue.AdvisoryUpdateEvent{
		RhAccountID: 1,
		WorkspaceID: uuid.New(),
		AdvisoryIDs: advisoryIDs,
		ProducedAt:  types.Rfc3339TimestampWithZ(producedAt),
	}

	assert.NoError(t, publishAdvisoryRecounts(context.Background(), writer, event))
	assert.Len(t, writer.Messages, 2)
	var first, second mqueue.AdvisoryUpdateEvent
	assert.NoError(t, sonic.Unmarshal(writer.Messages[0].Value, &first))
	assert.NoError(t, sonic.Unmarshal(writer.Messages[1].Value, &second))
	assert.Len(t, first.AdvisoryIDs, advisoryUpdateBatchSize)
	assert.Equal(t, []int64{int64(advisoryUpdateBatchSize + 1)}, second.AdvisoryIDs)
	assert.Equal(t, event.RhAccountID, first.RhAccountID)
	assert.Equal(t, event.WorkspaceID, second.WorkspaceID)
	assert.Equal(t, producedAt, *first.ProducedAt.Time())
}

func TestMarkSystemsStalePublishFailureStopsBeforeNextCandidate(t *testing.T) {
	utils.SkipWithoutDB(t)
	utils.TestLoadEnv("conf/test.env")
	core.SetupTestEnvironment()

	warning := time.Now().Add(-time.Hour)
	first := createStaleRecountFixture(t, false, warning)
	second := createStaleRecountFixture(t, false, warning)
	writer := &staleRecountTestWriter{
		t:             t,
		systemID:      first.ID,
		accountID:     first.RhAccountID,
		workspace:     first.WorkspaceID,
		expectedStale: true,
		writeErr:      errors.New("kafka unavailable"),
	}

	nMarked, err := markSystemsStale(database.TestDB(), 2, writer)

	assert.Error(t, err)
	assert.Equal(t, int64(1), nMarked)
	assert.Len(t, writer.events, 1)
	var firstStale, secondStale bool
	assert.NoError(t, database.TestDB().Model(&models.SystemInventory{}).
		Select("stale").Where("rh_account_id = ? AND id = ?", first.RhAccountID, first.ID).
		Scan(&firstStale).Error)
	assert.NoError(t, database.TestDB().Model(&models.SystemInventory{}).
		Select("stale").Where("rh_account_id = ? AND id = ?", second.RhAccountID, second.ID).
		Scan(&secondStale).Error)
	assert.True(t, firstStale, "the committed change remains when publication fails")
	assert.False(t, secondStale, "later candidates are not processed after publication fails")
}

func TestCullingPublishesBeforeDeletingActiveSystem(t *testing.T) {
	utils.SkipWithoutDB(t)
	utils.TestLoadEnv("conf/test.env")
	core.SetupTestEnvironment()

	// An older inventory delete event only set the culling timestamp.
	inventory := createStaleRecountFixture(t, false, time.Now().Add(time.Hour))
	db := database.TestDB()
	assert.NoError(t, db.Model(inventory).Updates(map[string]interface{}{
		"culled_timestamp":        staleDate,
		"stale_warning_timestamp": nil,
	}).Error)

	deleted, err := deleteCulledSystems(db, 1)
	assert.NoError(t, err)
	assert.Zero(t, deleted, "the deletion pass must leave active systems for the stale pass")

	writer := &staleRecountTestWriter{
		t:             t,
		systemID:      inventory.ID,
		accountID:     inventory.RhAccountID,
		workspace:     inventory.WorkspaceID,
		expectedStale: true,
	}
	assert.NoError(t, runSystemCulling(writer))
	assert.Len(t, writer.events, 1)
	var remaining int64
	assert.NoError(t, db.Model(&models.SystemInventory{}).
		Where("rh_account_id = ? AND id = ?", inventory.RhAccountID, inventory.ID).Count(&remaining).Error)
	assert.Zero(t, remaining)
}

func TestCullSystems(t *testing.T) {
	utils.SkipWithoutDB(t)
	utils.TestLoadEnv("conf/test.env")
	core.SetupTestEnvironment()
	utils.TestLoadEnv("conf/vmaas_sync.env")

	nToDelete := 4
	for i := 0; i < nToDelete; i++ {
		invID := fmt.Sprintf("00000000-0000-0000-0000-000000000de%d", i+1)
		inv := models.SystemInventory{
			InventoryID:     uuid.MustParse(invID),
			RhAccountID:     1,
			DisplayName:     invID,
			Tags:            []byte("[]"),
			WorkspaceID:     database.TestWorkspace1UUID(),
			WorkspaceName:   database.TestWorkspace1NamePtr(),
			CulledTimestamp: &staleDate,
			Stale:           true,
		}
		assert.NoError(t, database.TestDB().Create(&inv).Error)
		assert.NoError(t, database.TestDB().Create(&models.SystemPatch{
			SystemID:    inv.ID,
			RhAccountID: 1,
		}).Error)
	}

	var cnt int64
	var cntAfter int64
	assert.NoError(t, database.TestDB().Model(&models.SystemInventory{}).Count(&cnt).Error)
	// first batch
	nDeleted, err := deleteCulledSystems(database.TestDB(), 3)
	assert.Nil(t, err)
	assert.Equal(t, int64(3), nDeleted)

	// second batch
	nDeleted, err = deleteCulledSystems(database.TestDB(), 3)
	assert.Nil(t, err)
	assert.Equal(t, int64(1), nDeleted)

	assert.NoError(t, database.TestDB().Model(&models.SystemInventory{}).Count(&cntAfter).Error)
	assert.Equal(t, cnt-int64(nToDelete), cntAfter)
}

func TestPruneDeletedSystems(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()

	nToDelete := 4
	for i := 0; i < nToDelete; i++ {
		invID := fmt.Sprintf("00000000-0000-0000-0000-000000000de%d", i+1)
		assert.NoError(t, database.TestDB().Create(&models.DeletedSystem{
			InventoryID: uuid.MustParse(invID),
			WhenDeleted: staleDate,
		}).Error)
	}
	assert.NoError(t, database.TestDB().Create(&models.DeletedSystem{
		InventoryID: uuid.MustParse("00000000-0000-0000-0000-0000000000de"),
		WhenDeleted: time.Now(),
	}).Error)

	var cnt int64
	var cntAfter int64
	assert.NoError(t, database.TestDB().Model(&models.DeletedSystem{}).Count(&cnt).Error)
	assert.Equal(t, int64(nToDelete+1), cnt)

	nDeleted, err := pruneDeletedSystems(database.TestDB(), 3)
	assert.Nil(t, err)
	assert.Equal(t, int64(3), nDeleted)

	// remove rest except last system (below threshold)
	nDeleted, err = pruneDeletedSystems(database.TestDB(), 3)
	assert.Nil(t, err)
	assert.Equal(t, int64(1), nDeleted)

	assert.NoError(t, database.TestDB().Model(&models.DeletedSystem{}).Count(&cntAfter).Error)
	assert.Equal(t, int64(1), cntAfter)

	// clean data from table
	assert.NoError(t, database.TestDB().Delete(&models.DeletedSystem{}, "1=1").Error)
}
