package evaluator

import (
	"app/base"
	"app/base/database"
	"app/base/models"
	"app/base/mqueue"
	"app/base/types"
	"app/base/utils"
	"time"

	"gorm.io/gorm"
)

var advisoryUpdatePublisher mqueue.Writer

func configureAdvisoryUpdates() {
	if topic := utils.CoreCfg.AdvisoryUpdateTopic; topic != "" {
		advisoryUpdatePublisher = mqueue.NewKeyedKafkaWriterFromEnv(topic)
	}
}

func getChangedAdvisoryIDs(advisoriesByName extendedAdvisoryMap) []int64 {
	ids := make([]int64, 0, len(advisoriesByName))
	for _, advisory := range advisoriesByName {
		if advisory.change != Keep {
			ids = append(ids, advisory.AdvisoryID)
		}
	}
	return ids
}

func publishAdvisoryUpdates(tx *gorm.DB, system *models.SystemPlatformV2, advisoriesByName extendedAdvisoryMap) error {
	if advisoryUpdatePublisher == nil {
		return nil
	}

	if len(advisoriesByName) == 0 {
		return nil
	}

	defer utils.ObserveSecondsSince(time.Now(), evaluationPartDuration.WithLabelValues("advisory-update-publish"))

	// Extract only the changed advisory IDs (delta) for the aggregator
	advisoryIDs := getChangedAdvisoryIDs(advisoriesByName)
	if len(advisoryIDs) == 0 {
		return nil
	}

	// Use the database server time to ensure consistency across pods
	producedAt, err := database.Now(tx)
	if err != nil {
		return base.WrapFatalDBError(err, "reading database time for advisory update")
	}
	event := mqueue.AdvisoryUpdateEvent{
		RhAccountID: system.Inventory.RhAccountID,
		WorkspaceID: system.Inventory.WorkspaceID,
		AdvisoryIDs: advisoryIDs,
		ProducedAt:  types.Rfc3339TimestampWithZ(producedAt),
	}
	if err := mqueue.SendMessages(base.Context, advisoryUpdatePublisher, &mqueue.AdvisoryUpdateEvents{event}); err != nil {
		return base.WrapFatalKafkaError(err, "writing advisory update events")
	}

	utils.LogInfo("inventoryID", system.GetInventoryID(), "advisory update event sent successfully")
	return nil
}
