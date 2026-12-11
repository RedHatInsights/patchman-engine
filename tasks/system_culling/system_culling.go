package system_culling

import (
	"app/base"
	"app/base/database"
	"app/base/models"
	"app/base/mqueue"
	"app/base/types"
	"app/base/utils"
	"app/tasks"
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

func runSystemCulling(writer mqueue.Writer) error {
	return tasks.WithTx(func(tx *gorm.DB) error {
		// Publish recounts while the affected advisory IDs are still available.
		nMarked, err := markSystemsStale(tx, tasks.DeleteCulledSystemsLimit, writer)
		utils.LogInfo("nMarked", nMarked, "Stale systems marked")
		staleSystemsMarkedCnt.Add(float64(nMarked))
		if err != nil {
			return errors.Wrap(err, "Mark stale")
		}

		nDeleted, err := deleteCulledSystems(tx, tasks.DeleteCulledSystemsLimit)
		if err != nil {
			return errors.Wrap(err, "Delete culled")
		}
		utils.LogInfo("nDeleted", nDeleted, "Culled systems deleted")
		deletedCulledSystemsCnt.Add(float64(nDeleted))

		// pruning deleted_system
		nPruned, err := pruneDeletedSystems(tx, tasks.DeleteCulledSystemsLimit)
		if err != nil {
			return errors.Wrap(err, "Prune deleted_systems")
		}
		utils.LogInfo("nPruned", nPruned, "Deleted_systems items pruned")

		return nil
	})
}

// systems are deleted in independent transactions to avoid locking multiple rows for long time
func deleteCulledSystems(tx *gorm.DB, limitDeleted int) (nDeleted int64, err error) {
	var inventoryIDs []uuid.UUID
	cutoff := time.Now()
	err = tx.Model(&models.SystemInventory{}).
		Where("stale AND culled_timestamp < ?", cutoff).
		Order("id").
		Limit(limitDeleted).
		Pluck("inventory_id", &inventoryIDs).Error
	if err != nil {
		return 0, err
	}

	for _, id := range inventoryIDs {
		var rowsAffected int64
		delErr := tasks.CancelableDB().Transaction(func(tx2 *gorm.DB) error {
			// Recheck eligibility while locking the row in case a host renewed after the scan.
			res := tx2.Exec(`
				WITH culled AS MATERIALIZED (
					SELECT inventory_id FROM system_inventory
					 WHERE inventory_id = ? AND stale AND culled_timestamp < ?
					 FOR UPDATE
				)
				SELECT delete_system(inventory_id) FROM culled`, id, cutoff)
			if res.Error != nil {
				return res.Error
			}
			rowsAffected = res.RowsAffected
			return nil
		})
		if delErr != nil {
			utils.LogWarn("inventoryID", id, "err", delErr, "Delete culled system")
			continue
		}
		nDeleted += rowsAffected
	}

	return nDeleted, nil
}

const advisoryUpdateBatchSize = 1000

// Older inventory delete events may have set only the culling timestamp.
const staleAtCutoffSQL = `(CASE WHEN culled_timestamp < @cutoff THEN TRUE ELSE stale_warning_timestamp < @cutoff END)`

type staleSystemCandidate struct {
	RhAccountID int   `gorm:"column:rh_account_id"`
	ID          int64 `gorm:"column:id"`
}

type staleSystemChange struct {
	Candidate   staleSystemCandidate
	WorkspaceID uuid.UUID
	AdvisoryIDs []int64
}

func markSystemsStale(tx *gorm.DB, markedLimit int, writer mqueue.Writer) (nMarked int64, err error) {
	var candidates []staleSystemCandidate
	now, err := database.Now(tx)
	if err != nil {
		return 0, err
	}
	err = tx.Model(&models.SystemInventory{}).
		Select("rh_account_id, id").
		Where("stale <> "+staleAtCutoffSQL, sql.Named("cutoff", now)).
		Order("rh_account_id").Order("id").
		Limit(markedLimit).
		Find(&candidates).Error
	if err != nil {
		return 0, err
	}

	for _, c := range candidates {
		change, markErr := updateSystemStale(tasks.CancelableDB(), c, now)
		if markErr != nil {
			utils.LogWarn("rhAccountID", c.RhAccountID, "systemID", c.ID, "err", markErr, "Mark stale system")
			continue
		}
		if change == nil {
			continue
		}
		nMarked++
		if len(change.AdvisoryIDs) == 0 {
			continue
		}

		producedAt, err := database.Now(tasks.CancelableDB())
		if err != nil {
			logAdvisoryRecountFailure(change, err)
			return nMarked, err
		}
		event := mqueue.AdvisoryUpdateEvent{
			RhAccountID: c.RhAccountID,
			WorkspaceID: change.WorkspaceID,
			AdvisoryIDs: change.AdvisoryIDs,
			ProducedAt:  types.Rfc3339TimestampWithZ(producedAt),
		}
		if err := publishAdvisoryRecounts(base.Context, writer, event); err != nil {
			logAdvisoryRecountFailure(change, err)
			return nMarked, err
		}
	}

	return nMarked, nil
}

// Update one system per transaction to avoid holding locks across many rows.
func updateSystemStale(db *gorm.DB, candidate staleSystemCandidate, cutoff time.Time) (*staleSystemChange, error) {
	change := &staleSystemChange{Candidate: candidate}
	updated := false
	err := db.Transaction(func(tx *gorm.DB) error {
		var row struct {
			WorkspaceID uuid.UUID `gorm:"column:workspace_id"`
		}
		result := tx.Raw(`
			UPDATE system_inventory
			   SET stale = `+staleAtCutoffSQL+`
			 WHERE rh_account_id = @accountID AND id = @systemID
			   AND stale <> `+staleAtCutoffSQL+`
			RETURNING workspace_id`, sql.Named("cutoff", cutoff), sql.Named("accountID", candidate.RhAccountID),
			sql.Named("systemID", candidate.ID)).Scan(&row)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return nil
		}
		updated = true
		change.WorkspaceID = row.WorkspaceID
		return tx.Model(&models.SystemAdvisories{}).
			Where("rh_account_id = ? AND system_id = ?", candidate.RhAccountID, candidate.ID).
			Order("advisory_id").Pluck("advisory_id", &change.AdvisoryIDs).Error
	})
	if err != nil {
		return nil, err
	}
	if !updated {
		return nil, nil
	}
	return change, nil
}

func publishAdvisoryRecounts(ctx context.Context, writer mqueue.Writer, event mqueue.AdvisoryUpdateEvent) error {
	events := make(mqueue.AdvisoryUpdateEvents, 0,
		(len(event.AdvisoryIDs)+advisoryUpdateBatchSize-1)/advisoryUpdateBatchSize)
	for advisoryBatch := range slices.Chunk(event.AdvisoryIDs, advisoryUpdateBatchSize) {
		chunkedEvent := event
		chunkedEvent.AdvisoryIDs = advisoryBatch
		events = append(events, chunkedEvent)
	}
	return mqueue.SendMessages(ctx, writer, &events)
}

func logAdvisoryRecountFailure(change *staleSystemChange, err error) {
	for advisoryBatch := range slices.Chunk(change.AdvisoryIDs, advisoryUpdateBatchSize) {
		utils.LogError("rh_account_id", change.Candidate.RhAccountID, "system_id", change.Candidate.ID,
			"workspace_id", change.WorkspaceID, "advisory_ids", advisoryBatch, "err", err,
			"failed to prepare or publish stale system advisory recounts")
	}
}

func pruneDeletedSystems(tx *gorm.DB, limitDeleted int) (int64, error) {
	// postgres delete does not support limit
	subQ := tx.Model(&models.DeletedSystem{}).
		Where("when_deleted < ?", time.Now().Add(-tasks.DeletedSystemsThreshold)).
		Limit(limitDeleted).
		Select("inventory_id")
	query := tx.Delete(&models.DeletedSystem{}, "inventory_id in (?)", subQ)
	return query.RowsAffected, query.Error
}
