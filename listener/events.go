package listener

import (
	"app/base/database"
	"app/base/models"
	"app/base/mqueue"
	"app/base/telemetry"
	"app/base/utils"
	"context"
	"time"

	"github.com/bytedance/sonic"
	"github.com/pkg/errors"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
)

const (
	WarnEmptyEventType = "empty event type received"
	WarnUnknownType    = "unknown event type received"
	WarnNoRowsModified = "no rows modified on delete event"
)

func EventsMessageHandler(ctx context.Context, m mqueue.KafkaMessage) error {
	var msgData map[string]interface{}
	utils.LogTrace("kafka message data", string(m.Value))
	if err := sonic.Unmarshal(m.Value, &msgData); err != nil {
		utils.LogError("msg", string(m.Value), "message is not a valid JSON")
		// Skip invalid messages
		return nil
	}
	if msgData["type"] == nil {
		utils.LogWarn("inventoryID", msgData["id"], WarnEmptyEventType)
		eventMsgsReceivedCnt.WithLabelValues("", ReceivedErrorOtherType).Inc()
		return nil
	}

	if enableBypass {
		utils.LogInfo("inventoryID", msgData["id"], "Processing bypassed")
		eventMsgsReceivedCnt.WithLabelValues(msgData["type"].(string), ReceivedBypassed).Inc()
		return nil
	}

	switch msgData["type"] {
	case "delete":
		var event mqueue.PlatformEvent
		if err := sonic.Unmarshal(m.Value, &event); err != nil {
			utils.LogError("inventoryID", msgData["id"], "msg", string(m.Value),
				"Invalid 'delete' message format")
		}
		telemetry.SetRHAttributes(trace.SpanFromContext(ctx), event.GetOrgID(), "")
		return HandleDelete(ctx, event)
	case "updated":
		fallthrough
	case "created":
		var event HostEvent
		if err := sonic.Unmarshal(m.Value, &event); err != nil {
			utils.LogError("inventoryID", msgData["id"], "err", err, "msg", string(m.Value),
				"Invalid 'updated' message format")
			return nil
		}
		telemetry.SetRHAttributes(trace.SpanFromContext(ctx), event.Host.GetOrgID(), event.Metadata.RequestID)
		return HandleUpload(ctx, event)
	default:
		utils.LogWarn("msg", string(m.Value), WarnUnknownType)
		return nil
	}
}

func HandleDelete(ctx context.Context, event mqueue.PlatformEvent) error {
	defer utils.ObserveSecondsSince(time.Now(), messageHandlingDuration.WithLabelValues(EventDelete))

	// TODO: Do we need locking here ?
	err := database.OnConflictUpdate(database.DB(ctx), "inventory_id", "when_deleted").
		Create(models.DeletedSystem{
			InventoryID: event.ID,
			WhenDeleted: time.Now(),
		}).Error

	if err != nil {
		utils.LogError("inventoryID", event.ID, "err", err, "Could not delete system")
		eventMsgsReceivedCnt.WithLabelValues(EventDelete, ReceivedErrorProcessing).Inc()
		return errors.Wrap(err, "Could not delete system")
	}

	// Expire the timestamps so system culling marks the system stale before deleting it.
	query := database.DB(ctx).Model(&models.SystemInventory{}).Where("inventory_id = ?", event.ID).
		Updates(map[string]interface{}{
			"stale_timestamp":         gorm.Expr("NOW()"),
			"stale_warning_timestamp": gorm.Expr("NOW()"),
			"culled_timestamp":        gorm.Expr("NOW()"),
		})
	err = query.Error
	if err != nil {
		wrappedErr := errors.Wrap(err, "Could not mark system as deleted")
		utils.LogError("inventoryID", event.ID, "err", wrappedErr)
		eventMsgsReceivedCnt.WithLabelValues(EventDelete, ReceivedErrorProcessing).Inc()
		return wrappedErr
	}

	if query.RowsAffected == 0 {
		utils.LogWarn("inventoryID", event.ID, WarnNoRowsModified)
		eventMsgsReceivedCnt.WithLabelValues(EventDelete, ReceivedWarnNoRows).Inc()
		return nil
	}

	utils.LogInfo("inventoryID", event.ID, "count", query.RowsAffected, "Systems deleted")
	eventMsgsReceivedCnt.WithLabelValues(EventDelete, ReceivedSuccess).Inc()

	return nil
}
