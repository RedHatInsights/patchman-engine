package aggregator

import (
	"app/base/core"
	"app/base/database"
	"app/base/mqueue"
	ntf "app/base/notification"
	"app/base/utils"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bytedance/sonic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPublishAdvisoryNotificationsBatchesByCount(t *testing.T) {
	advisories := make([]ntf.Advisory, 201)
	wantIDs := make([]int64, len(advisories))
	for i := range advisories {
		wantIDs[i] = int64(i + 1)
		advisories[i] = ntf.Advisory{AdvisoryID: wantIDs[i]}
	}
	writer := &mqueue.MockKafkaWriter{}
	var markedIDs []int64
	err := publishAdvisoryNotifications(writer, "org_1", advisories, func(ids []int64) error {
		markedIDs = append(markedIDs, ids...)
		return nil
	})

	require.NoError(t, err)
	require.Equal(t, 3, len(writer.Messages))
	sentIDs := make([]int64, 0, len(advisories))
	for i, msg := range writer.Messages {
		assert.Equal(t, "org_1", string(msg.Key))
		var notif struct {
			OrgID     string `json:"org_id"`
			EventType string `json:"event_type"`
			Events    []struct {
				Payload ntf.Advisory `json:"payload"`
			}
		}
		require.NoError(t, sonic.Unmarshal(msg.Value, &notif))
		assert.Equal(t, "org_1", notif.OrgID)
		assert.Equal(t, ntf.NewAdvisoryEvent, notif.EventType)
		assert.Len(t, notif.Events, []int{100, 100, 1}[i])
		for _, event := range notif.Events {
			sentIDs = append(sentIDs, event.Payload.AdvisoryID)
		}
	}
	assert.Equal(t, wantIDs, sentIDs)
	assert.Equal(t, wantIDs, markedIDs)
}

type notificationWriteFunc func(...mqueue.KafkaMessage) error

func (write notificationWriteFunc) WriteMessages(_ context.Context, msgs ...mqueue.KafkaMessage) error {
	return write(msgs...)
}

func TestPublishAdvisoryNotificationsChecksSerializedSizeBeforeWriting(t *testing.T) {
	// JSON escapes each newline, so sizing the synopsis strings alone would miss the limit.
	synopsis := strings.Repeat("\n", 260*1024)
	advisories := []ntf.Advisory{{AdvisoryID: 1, Synopsis: synopsis}, {AdvisoryID: 2, Synopsis: synopsis}}

	for _, tc := range []struct {
		name        string
		writeErr    error
		wantBatches [][]int64
	}{
		{name: "both batches acknowledged", wantBatches: [][]int64{{1}, {2}}},
		{name: "second batch fails", writeErr: errors.New("broker unavailable"), wantBatches: [][]int64{{1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sizes []int
			writer := notificationWriteFunc(func(msgs ...mqueue.KafkaMessage) error {
				if len(sizes) > 0 && tc.writeErr != nil {
					return tc.writeErr
				}
				require.Len(t, msgs, 1)
				sizes = append(sizes, len(msgs[0].Value))
				return nil
			})
			var marked [][]int64
			err := publishAdvisoryNotifications(writer, "org_1", advisories, func(ids []int64) error {
				marked = append(marked, ids)
				return nil
			})

			require.ErrorIs(t, err, tc.writeErr)
			require.Len(t, sizes, len(tc.wantBatches))
			for _, size := range sizes {
				assert.LessOrEqual(t, size, 900*1024)
			}
			assert.Equal(t, tc.wantBatches, marked)
		})
	}
}

func TestPublishAdvisoryNotificationsRejectsOversizedSingleAdvisoryBeforeWriting(t *testing.T) {
	advisories := []ntf.Advisory{{AdvisoryID: 42, Synopsis: strings.Repeat("x", 900*1024)}}
	writer := &mqueue.MockKafkaWriter{}
	err := publishAdvisoryNotifications(writer, "org_1", advisories, func([]int64) error {
		t.Fatal("oversized advisory was marked as notified")
		return nil
	})

	require.ErrorContains(t, err, "advisory 42")
	assert.Empty(t, writer.Messages)
}

func TestPublishNewAdvisoryNotificationSkipsAlreadyNotified(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()

	mockWriter := mqueue.MockKafkaWriter{}
	notificationsPublisher = &mockWriter
	enableNotifications = true
	defer func() {
		enableNotifications = false
		notificationsPublisher = nil
	}()

	testWorkspaceID := "00000000-0000-0000-0000-000000000001"
	advisoryIDs := []int64{1, 2}

	database.CreateAccountAdvisory(t, 1, testWorkspaceID, advisoryIDs, 1)
	// Mark them as already notified
	assert.Nil(t, database.TestDB().Table("account_advisory").
		Where("rh_account_id = 1 AND advisory_id IN (?)", advisoryIDs).
		Update("notified", "2026-01-01").Error)
	defer database.DeleteAccountAdvisoryByAccount(t, 1)

	err := publishNewAdvisoryNotification(database.TestDB(), 1, advisoryIDs)
	assert.NoError(t, err)
	assert.Empty(t, mockWriter.Messages)
}

func TestGetUnnotifiedAdvisoriesAcceptsMaximumAdvisoryIDBatch(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()

	const rhAccountID = 1
	clearAdvisories := func() {
		require.NoError(t, database.TestDB().Exec("DELETE FROM account_advisory WHERE rh_account_id = ?", rhAccountID).Error)
	}
	clearAdvisories()
	defer clearAdvisories()
	require.NoError(t, database.TestDB().Exec("SELECT refresh_account_advisory_caches_multi(NULL, ?)", rhAccountID).Error)

	advisoryIDs := make([]int64, 65535)
	for i := range advisoryIDs {
		advisoryIDs[i] = 1
	}

	advisories, err := getUnnotifiedAdvisories(database.TestDB(), rhAccountID, advisoryIDs)
	require.NoError(t, err)
	require.Len(t, advisories, 1)
	assert.Equal(t, int64(1), advisories[0].AdvisoryID)
}

func TestPublishNewAdvisoryNotificationSuccess(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()

	mockWriter := mqueue.MockKafkaWriter{}
	notificationsPublisher = &mockWriter
	enableNotifications = true
	defer func() {
		enableNotifications = false
		notificationsPublisher = nil
	}()

	// populate account_advisory from system_advisories
	assert.Nil(t, database.TestDB().Exec("SELECT refresh_account_advisory_caches_multi(NULL, 1)").Error)
	defer database.DeleteAccountAdvisoryByAccount(t, 1)

	// Advisory IDs 1-8 exist for rh_account_id=1 in test data
	advisoryIDs := []int64{1, 2}

	err := publishNewAdvisoryNotification(database.TestDB(), 1, advisoryIDs)
	assert.NoError(t, err)

	assert.Equal(t, 1, len(mockWriter.Messages))
	assert.Equal(t, "org_1", string(mockWriter.Messages[0].Key))

	var notif ntf.Notification
	assert.Nil(t, sonic.Unmarshal(mockWriter.Messages[0].Value, &notif))
	assert.Equal(t, "org_1", notif.OrgID)
	assert.NotEmpty(t, notif.Events)

	// Verify advisories were marked as notified (count varies by workspace)
	var count int64
	assert.Nil(t, database.TestDB().Table("account_advisory").
		Where("rh_account_id = 1 AND advisory_id IN (?) AND notified IS NOT NULL", advisoryIDs).
		Count(&count).Error)
	assert.True(t, count > 0)
}
