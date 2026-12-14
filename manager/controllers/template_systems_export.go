package controllers

import (
	"app/base/utils"

	"github.com/gin-gonic/gin"
)

// nolint: lll
// @Summary Export systems belonging to a template
// @Description  Export systems applicable to a template. Export endpoints are not paginated.
// @ID exportTemplateSystems
// @Security RhIdentity
// @Accept   json
// @Produce  json,text/csv
// @Param    template_id                                         path  string   true  "Template ID"
// @Param    sort                                                query string   false "Sort field" Enums(id,display_name,os,installable_rhsa_count,installable_rhba_count,installable_rhea_count,installable_other_count,applicable_rhsa_count,applicable_rhba_count,applicable_rhea_count,applicable_other_count,last_upload,groups)
// @Param    search                                              query string   false "Find matching text"
// @Param    filter[display_name]                                query string   false "Filter"
// @Param    filter[os]                                          query string   false "Filter"
// @Param    tags                                                query []string false "Tag filter"
// @Param    filter[group_name]                                  query []string false "Filter systems by inventory groups"
// @Param    filter[system_profile][sap_system]                  query bool   false "Filter only SAP systems"
// @Param    filter[system_profile][sap_sids]                    query []string false "Filter systems by their SAP SIDs"
// @Param    filter[system_profile][ansible]                     query string 	false "Filter systems by ansible"
// @Param    filter[system_profile][ansible][controller_version] query string 	false "Filter systems by ansible version"
// @Param    filter[system_profile][mssql]                       query string 	false "Filter systems by mssql version"
// @Param    filter[system_profile][mssql][version]              query string 	false "Filter systems by mssql version"
// @Param    filter[system_profile][crowdstrike]                 query string 	false "Filter systems by crowdstrike"
// @Param    filter[system_profile][ibm_db2]                     query string 	false "Filter systems by ibm_db2"
// @Param    filter[system_profile][intersystems]                query string 	false "Filter systems by intersystems"
// @Param    filter[system_profile][oracle_db]                   query string 	false "Filter systems by oracle_db"
// @Param    filter[system_profile][rhel_ai]                     query string 	false "Filter systems by rhel_ai"
// @Success 200 {array} TemplateSystemsDBLookup
// @Failure 400 {object} utils.ErrorResponse
// @Failure 404 {object} utils.ErrorResponse
// @Failure 415 {object} utils.ErrorResponse
// @Failure 500 {object} utils.ErrorResponse
// @Router /export/templates/{template_id}/systems [get]
func TemplateSystemsExportHandler(c *gin.Context) {
	account := c.GetInt(utils.KeyAccount)
	workspaceIDs := c.GetStringSlice(utils.KeyInventoryWorkspaces)

	query, _, err := templateSystemsQuery(c, account, workspaceIDs)
	if err != nil {
		return
	} // Error handled in method itself

	query, err = ExportListCommon(query, c, TemplateSystemOpts)
	if err != nil {
		return
	} // Error handled in method itself

	var templateSystems []TemplateSystemsDBLookup
	err = query.Find(&templateSystems).Error
	if err != nil {
		utils.LogAndRespError(c, err, err.Error())
		return
	}

	OutputExportData(c, templateSystems)
}
