package controllers

import (
	"app/base/models"
	"app/base/utils"
	"app/manager/middlewares"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pkg/errors"
)

// nolint:lll
// @Summary Export applicable advisories for all my systems
// @Description  Export applicable advisories for all my systems. Export endpoints are not paginated.
// @ID exportSystemAdvisories
// @Security RhIdentity
// @Accept   json
// @Produce  json,text/csv
// @Param    inventory_id   path    string  true    "Inventory ID"
// @Param    sort           query   string  false   "Sort field" Enums(id,advisory_type_name,synopsis,public_date,severity,status,reboot_required)
// @Param    search         query   string  false   "Find matching text"
// @Param    filter[id]                  query   string  false "Filter"
// @Param    filter[description]         query   string  false "Filter"
// @Param    filter[public_date]         query   string  false "Filter"
// @Param    filter[synopsis]            query   string  false "Filter"
// @Param    filter[reboot_required]     query   bool    false "Filter"
// @Param    filter[status]              query   string  false "Filter"
// @Param    filter[advisory_type_name]  query   string  false "Filter" Enums(unknown,unspecified,other,enhancement,bugfix,security)
// @Param    filter[severity]            query   int  	 false "Filter" minimum(1) maximum(4)
// @Param    filter[severity_name]       query   string  false "Filter" Enums(Low,Medium,High,Critical)
// @Success 200 {array} SystemAdvisoriesDBLookup
// @Failure 400 {object} utils.ErrorResponse
// @Failure 404 {object} utils.ErrorResponse
// @Failure 415 {object} utils.ErrorResponse
// @Failure 500 {object} utils.ErrorResponse
// @Router /export/systems/{inventory_id}/advisories [get]
func SystemAdvisoriesExportHandler(c *gin.Context) {
	account := c.GetInt(utils.KeyAccount)
	workspaceIDs := c.GetStringSlice(utils.KeyInventoryWorkspaces)

	inventoryID, err := uuid.Parse(c.Param("inventory_id"))
	if err != nil {
		utils.LogAndRespBadRequest(c, err, "incorrect inventory_id format")
		return
	}

	db := middlewares.DB(c)
	var exists int64
	err = db.Model(&models.SystemInventory{}).Where("inventory_id = ?", inventoryID).
		Count(&exists).Error

	if err != nil {
		utils.LogAndRespError(c, err, "database error")
		return
	}
	if exists == 0 {
		utils.LogAndRespNotFound(c, errors.New("System not found"), "System not found")
		return
	}

	query := buildSystemAdvisoriesQuery(db, account, workspaceIDs, inventoryID)
	query = query.Order("id")
	query, err = ExportListCommon(query, c, SystemAdvisoriesOpts)
	if err != nil {
		// Error handling and setting of result code & content is done in ListCommon
		return
	}

	var advisories []SystemAdvisoriesDBLookup
	err = query.Find(&advisories).Error
	if err != nil {
		utils.LogAndRespError(c, err, "db error")
		return
	}

	OutputExportData(c, advisories)
}
