package aggregator

import (
	"app/base"
	"app/base/mqueue"
	ntf "app/base/notification"
	"app/base/utils"
	"fmt"
	"slices"
	"time"

	"github.com/lib/pq"
	"gorm.io/gorm"
)

var notificationsPublisher mqueue.Writer

const (
	maxAdvisoriesPerNotification = 100
	// Leave room below the 1 MiB Kafka writer limit for the key, headers and record overhead.
	maxAdvisoryNotificationBytes = 900 * 1024
)

func configureNotifications() {
	if topic := utils.CoreCfg.NotificationsTopic; topic != "" {
		notificationsPublisher = mqueue.NewKafkaWriterFromEnv(topic)
	}
}

func getUnnotifiedAdvisories(tx *gorm.DB, rhAccountID int, advisoryIDs []int64) ([]ntf.Advisory, error) {
	var advisories []ntf.Advisory
	err := tx.Table("account_advisory aa").
		Select("DISTINCT am.id as advisory_id, am.name as advisory_name, at.name as advisory_type, am.synopsis").
		Joins("INNER JOIN advisory_metadata am ON am.id = aa.advisory_id").
		Joins("INNER JOIN advisory_type at ON at.id = am.advisory_type_id").
		Where("aa.notified IS NULL AND aa.systems_installable > 0").
		Where("aa.rh_account_id = ? AND aa.advisory_id = ANY(?::bigint[])",
			rhAccountID, pq.Array(advisoryIDs)).
		Order("am.name ASC").
		Scan(&advisories).Error
	return advisories, err
}

func publishNewAdvisoryNotification(db *gorm.DB, rhAccountID int, advisoryIDs []int64) error {
	if notificationsPublisher == nil || !enableNotifications {
		return nil
	}

	advisories, err := getUnnotifiedAdvisories(db, rhAccountID, advisoryIDs)
	if err != nil {
		return err
	}
	if len(advisories) == 0 {
		return nil
	}

	var orgID string
	err = db.Table("rh_account").Select("org_id").Where("id = ?", rhAccountID).Scan(&orgID).Error
	if err != nil {
		return err
	}

	err = publishAdvisoryNotifications(notificationsPublisher, orgID, advisories, func(ids []int64) error {
		// Persist each acknowledged batch so a retry selects only the remaining advisories.
		return markAdvisoriesNotified(db, rhAccountID, ids)
	})
	if err != nil {
		return err
	}

	utils.LogInfo("rh_account_id", rhAccountID, "org_id", orgID, "advisory_count", len(advisories),
		"new advisory notification sent")
	return nil
}

func publishAdvisoryNotifications(writer mqueue.Writer, orgID string, advisories []ntf.Advisory,
	markNotified func([]int64) error) error {
	for batch := range slices.Chunk(advisories, maxAdvisoriesPerNotification) {
		if err := publishAdvisoryNotificationBatch(writer, orgID, batch, markNotified); err != nil {
			return err
		}
	}
	return nil
}

func publishAdvisoryNotificationBatch(writer mqueue.Writer, orgID string, advisories []ntf.Advisory,
	markNotified func([]int64) error) error {
	events := make([]ntf.Event, 0, len(advisories))
	for _, advisory := range advisories {
		events = append(events, ntf.Event{Payload: advisory, Metadata: ntf.Metadata{}})
	}
	notif, err := ntf.MakeAccountNotification(orgID, ntf.NewAdvisoryEvent, events)
	if err != nil {
		return err
	}
	msg, err := mqueue.MessageFromJSON(orgID, notif, nil)
	if err != nil {
		return err
	}

	if len(msg.Value) > maxAdvisoryNotificationBytes {
		if len(advisories) == 1 {
			return fmt.Errorf("notification for advisory %d is %d bytes, exceeding the %d-byte limit",
				advisories[0].AdvisoryID, len(msg.Value), maxAdvisoryNotificationBytes)
		}
		mid := len(advisories) / 2
		if err := publishAdvisoryNotificationBatch(writer, orgID, advisories[:mid], markNotified); err != nil {
			return err
		}
		return publishAdvisoryNotificationBatch(writer, orgID, advisories[mid:], markNotified)
	}

	if err := writer.WriteMessages(base.Context, msg); err != nil {
		return err
	}
	advisoryIDs := make([]int64, 0, len(advisories))
	for _, advisory := range advisories {
		advisoryIDs = append(advisoryIDs, advisory.AdvisoryID)
	}
	return markNotified(advisoryIDs)
}

func markAdvisoriesNotified(db *gorm.DB, rhAccountID int, advisoryIDs []int64) error {
	return db.Table("account_advisory").
		Where("rh_account_id = ? AND advisory_id IN (?)", rhAccountID, advisoryIDs).
		Update("notified", time.Now()).Error
}
