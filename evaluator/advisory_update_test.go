package evaluator

import (
	"app/base"
	"app/base/core"
	"app/base/database"
	"app/base/models"
	"app/base/mqueue"
	"app/base/types"
	"app/base/utils"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestGetChangedAdvisoryIDs(t *testing.T) {
	advisories := extendedAdvisoryMap{
		"RH-1": {change: Add, SystemAdvisories: models.SystemAdvisories{AdvisoryID: 1}},
		"RH-2": {change: Update, SystemAdvisories: models.SystemAdvisories{AdvisoryID: 2}},
		"RH-3": {change: Remove, SystemAdvisories: models.SystemAdvisories{AdvisoryID: 3}},
		"RH-4": {change: Keep, SystemAdvisories: models.SystemAdvisories{AdvisoryID: 4}},
		"RH-5": {change: Keep, SystemAdvisories: models.SystemAdvisories{AdvisoryID: 5}},
	}

	ids := getChangedAdvisoryIDs(advisories)
	assert.ElementsMatch(t, []int64{1, 2, 3}, ids)
}

func TestCreateAdvisoryUpdateEvent(t *testing.T) {
	wsID := uuid.MustParse("d964b282-17f6-47ab-b596-a4a34d711f04")
	wsName := "test-workspace"
	system := &models.SystemPlatformV2{
		Inventory: models.SystemInventory{
			ID:            1,
			RhAccountID:   rhAccountID,
			InventoryID:   uuid.MustParse("00000000-0000-0000-0000-000000000001"),
			WorkspaceID:   wsID,
			WorkspaceName: &wsName,
		},
	}

	changedAdvisoryIDs := []int64{1, 2}
	event := mqueue.AdvisoryUpdateEvent{
		RhAccountID: system.Inventory.RhAccountID,
		WorkspaceID: system.Inventory.WorkspaceID,
		AdvisoryIDs: changedAdvisoryIDs,
		ProducedAt:  types.Rfc3339TimestampWithZ(time.Now()),
	}
	assert.Equal(t, rhAccountID, event.RhAccountID)
	assert.Equal(t, wsID, event.WorkspaceID)
	assert.ElementsMatch(t, changedAdvisoryIDs, event.AdvisoryIDs)
	assert.False(t, event.ProducedAt.Time().IsZero())
}

func TestPublishAdvisoryUpdates(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()

	mockWriter := mqueue.MockKafkaWriter{}
	advisoryUpdatePublisher = &mockWriter

	wsID := uuid.MustParse("d964b282-17f6-47ab-b596-a4a34d711f04")
	wsName := "test-workspace"
	system := &models.SystemPlatformV2{
		Inventory: models.SystemInventory{
			ID:            1,
			RhAccountID:   rhAccountID,
			InventoryID:   uuid.MustParse("00000000-0000-0000-0000-000000000001"),
			WorkspaceID:   wsID,
			WorkspaceName: &wsName,
		},
		Patch: models.SystemPatch{},
	}

	advisories := extendedAdvisoryMap{
		"RH-1": {change: Add, SystemAdvisories: models.SystemAdvisories{AdvisoryID: 1}},
		"RH-2": {change: Keep, SystemAdvisories: models.SystemAdvisories{AdvisoryID: 2}},
		"RH-3": {change: Remove, SystemAdvisories: models.SystemAdvisories{AdvisoryID: 3}},
	}

	tx := database.DB(t.Context()).Begin()
	require.NoError(t, tx.Error)
	defer tx.Rollback()
	require.NoError(t, publishAdvisoryUpdates(tx, system, advisories))
	require.Len(t, mockWriter.Messages, 1)
	assert.Equal(t, []byte("3"), mockWriter.Messages[0].Key)

	var event mqueue.AdvisoryUpdateEvent
	assert.NoError(t, sonic.Unmarshal(mockWriter.Messages[0].Value, &event))
	assert.Equal(t, rhAccountID, event.RhAccountID)
	assert.Equal(t, wsID, event.WorkspaceID)
	assert.ElementsMatch(t, []int64{1, 3}, event.AdvisoryIDs)
	assert.False(t, event.ProducedAt.Time().IsZero())
}

func TestPublishAdvisoryUpdatesNoDelta(t *testing.T) {
	mockWriter := mqueue.MockKafkaWriter{}
	advisoryUpdatePublisher = &mockWriter

	system := &models.SystemPlatformV2{
		Inventory: models.SystemInventory{
			ID:          1,
			RhAccountID: rhAccountID,
			InventoryID: uuid.MustParse("00000000-0000-0000-0000-000000000001"),
		},
		Patch: models.SystemPatch{},
	}

	advisories := extendedAdvisoryMap{
		"RH-1": {change: Keep, SystemAdvisories: models.SystemAdvisories{AdvisoryID: 1}},
		"RH-2": {change: Keep, SystemAdvisories: models.SystemAdvisories{AdvisoryID: 2}},
	}

	err := publishAdvisoryUpdates(nil, system, advisories)
	assert.NoError(t, err)
	assert.Empty(t, mockWriter.Messages)
}

func waitForConsumerGroup(t *testing.T, writer mqueue.Writer, received *mqueue.KafkaMessage) {
	t.Helper()
	err := writer.WriteMessages(t.Context(), mqueue.KafkaMessage{Value: []byte("probe")})
	assert.NoError(t, err, "failed to send probe message")
	utils.AssertEqualWait(t, 10, func() (exp, act interface{}) {
		return true, len(received.Value) > 0
	})
	*received = mqueue.KafkaMessage{}
}

func evaluateWithAdvisoryClockFailure(t *testing.T, message mqueue.KafkaMessage, oldAdvisoryIDs []int64) {
	t.Helper()
	clockErr := errors.New("test database time failure")
	clockReads := 0
	const callbackName = "test_advisory_update_clock"
	rowCallbacks := database.TestDB().Callback().Row()
	require.NoError(t, rowCallbacks.Before("gorm:row").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.SQL.String() == "SELECT clock_timestamp() AS now" {
			clockReads++
			if clockReads == 1 {
				_ = tx.AddError(clockErr)
			}
		}
	}))
	t.Cleanup(func() { assert.NoError(t, rowCallbacks.Remove(callbackName)) })

	handler := mqueue.MakeRetryingHandler(mqueue.AsBatchHandler(func(ctx context.Context, msg mqueue.KafkaMessage) error {
		err := evaluateHandler(ctx, msg)
		if clockReads == 1 {
			require.ErrorIs(t, err, clockErr)
			require.ErrorIs(t, err, base.ErrFatal)
			database.CheckSystemAdvisories(t, testDBID, oldAdvisoryIDs)
		}
		return err
	}))
	require.NoError(t, handler(t.Context(), []mqueue.KafkaMessage{message}))
	require.Equal(t, 2, clockReads)
}

func TestAdvisoryUpdateKafkaRoundTrip(t *testing.T) {
	utils.SkipWithoutDB(t)
	utils.SkipWithoutPlatform(t)
	core.SetupTestEnvironment()

	configure()
	loadCache()

	topic := utils.CoreCfg.AdvisoryUpdateTopic
	if topic == "" {
		t.Skip("ADVISORY_UPDATE_TOPIC not configured")
	}

	advisoryUpdatePublisher = mqueue.NewKeyedKafkaWriterFromEnv(topic)
	reader := mqueue.NewKafkaReaderFromEnv(topic)
	defer func() {
		assert.NoError(t, reader.Close(), "failed to close Kafka reader")
	}()

	var received mqueue.KafkaMessage
	go reader.HandleMessages(t.Context(), 1, 0, func(_ context.Context, m []mqueue.KafkaMessage) error {
		received = m[0]
		return nil
	})

	waitForConsumerGroup(t, advisoryUpdatePublisher, &received)

	// Remove stale rows from previous test runs
	clearAdvisories := func() {
		var additionalIDs []int64
		err := database.TestDB().Model(&models.AdvisoryMetadata{}).
			Where("name = ?", "RH-100").Pluck("id", &additionalIDs).Error
		require.NoError(t, err)
		affectedAdvisoryIDs := append([]int64{1, 2, 3, 4}, additionalIDs...)
		database.DeleteSystemAdvisories(t, testDBID, affectedAdvisoryIDs)
		database.DeleteAdvisoryAccountData(t, rhAccountID, affectedAdvisoryIDs)
	}
	clearAdvisories()
	t.Cleanup(clearAdvisories)

	// Pair system with advisories before evaluation
	oldAdvisoryIDs := []int64{1, 3, 4}
	database.CreateSystemAdvisories(t, rhAccountID, testDBID, oldAdvisoryIDs)
	database.CreateAdvisoryAccountData(t, rhAccountID, oldAdvisoryIDs, 1)
	database.CheckCachesValid(t)

	// A skipped system after the failed evaluation must leave the message eligible for retry.
	data, err := sonic.Marshal(mqueue.PlatformEvent{
		SystemIDs:  []uuid.UUID{testInventoryID, uuid.Nil},
		RequestIDs: []string{"request-1"},
		OrgID:      &orgID,
		AccountID:  rhAccountID})
	require.NoError(t, err)
	evaluateWithAdvisoryClockFailure(t, mqueue.KafkaMessage{Value: data}, oldAdvisoryIDs)

	utils.AssertEqualWait(t, 10, func() (exp, act interface{}) {
		return true, len(received.Value) > 0
	})
	var event mqueue.AdvisoryUpdateEvent
	assert.NoError(t, sonic.Unmarshal(received.Value, &event), "message should be valid AdvisoryUpdateEvent JSON")
	assert.Equal(t, []byte("3"), received.Key)
	assert.Equal(t, rhAccountID, event.RhAccountID)
	assert.NotEqual(t, uuid.Nil, event.WorkspaceID)
	assert.NotEmpty(t, event.AdvisoryIDs)
	assert.False(t, event.ProducedAt.Time().IsZero())
}
