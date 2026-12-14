package controllers

import (
	"app/base/utils"
	"app/manager/middlewares"

	"github.com/gin-gonic/gin"
)

// nolint: lll
// @Summary Export systems for my account
// @Description  Export systems for my account. Export endpoints are not paginated.
// @ID exportSystems
// @Security RhIdentity
// @Accept   json
// @Produce  json,text/csv
// @Param    sort           query   string  false   "Sort field" Enums(id,display_name,last_upload,rhsa_count,rhba_count,rhea_count,other_count,stale,packages_installed,baseline_name,groups,satellite_managed,built_pkgcache,template_name,osname,osmajor,osminor)
// @Param    search         query   string  false   "Find matching text"
// @Param    filter[id]              query   string  false "Filter"
// @Param    filter[display_name]    query   string  false "Filter"
// @Param    filter[last_evaluation] query   string  false   "Filter"
// @Param    filter[last_upload]     query   string  false "Filter"
// @Param    filter[rhsa_count]      query   int     false "Filter"
// @Param    filter[rhba_count]      query   int     false "Filter"
// @Param    filter[rhea_count]      query   int     false "Filter"
// @Param    filter[other_count]     query   int     false "Filter"
// @Param    filter[installable_rhsa_count]  query   int     false   "Filter"
// @Param    filter[installable_rhba_count]  query   int     false   "Filter"
// @Param    filter[installable_rhea_count]  query   int     false   "Filter"
// @Param    filter[installable_other_count] query   int     false   "Filter"
// @Param    filter[applicable_rhsa_count]   query   int     false   "Filter"
// @Param    filter[applicable_rhba_count]   query   int     false   "Filter"
// @Param    filter[applicable_rhea_count]   query   int     false   "Filter"
// @Param    filter[applicable_other_count]  query   int     false   "Filter"
// @Param    filter[stale]                query   bool  false   "Filter"
// @Param    filter[packages_installed]   query   int   false   "Filter"
// @Param    filter[packages_installable] query   int   false   "Filter"
// @Param    filter[packages_applicable]  query   int   false   "Filter"
// @Param    filter[packages_updatable]     query   int    false   "Filter"
// @Param    filter[group_name] 									query []string 	false "Filter systems by inventory groups"
// @Param    filter[system_profile][sap_system]						query bool  	false "Filter only SAP systems"
// @Param    filter[system_profile][sap_sids]						query []string  false "Filter systems by their SAP SIDs"
// @Param    filter[system_profile][ansible]						query string 	false "Filter systems by ansible"
// @Param    filter[system_profile][ansible][controller_version]	query string 	false "Filter systems by ansible version"
// @Param    filter[system_profile][mssql]							query string 	false "Filter systems by mssql version"
// @Param    filter[system_profile][mssql][version]					query string 	false "Filter systems by mssql version"
// @Param    filter[system_profile][crowdstrike]						query string 	false "Filter systems by crowdstrike"
// @Param    filter[system_profile][ibm_db2]						query string 	false "Filter systems by ibm_db2"
// @Param    filter[system_profile][intersystems]					query string 	false "Filter systems by intersystems"
// @Param    filter[system_profile][oracle_db]						query string 	false "Filter systems by oracle_db"
// @Param    filter[system_profile][rhel_ai]						query string 	false "Filter systems by rhel_ai"
// @Param    filter[system_profile][satellite]						query string 	false "Filter systems by satellite"
// @Param    filter[baseline_name]   query   string false "Filter"
// @Param    filter[template_name]   query   string false "Filter"
// @Param    filter[template_uuid]   query   string false "Filter"
// @Param    filter[arch]            query   string false "Filter"
// @Param    filter[os]              query   string    false "Filter OS version"
// @Param    filter[osname]          query   string  false   "Filter OS name"
// @Param    filter[osmajor]         query   string  false   "Filter OS major version"
// @Param    filter[osminor]         query   string  false   "Filter OS minor version"
// @Param    tags                    query   []string  false "Tag filter"
// @Success 200 {array} SystemDBLookup
// @Failure 415 {object} utils.ErrorResponse
// @Failure 500 {object} utils.ErrorResponse
// @Router /export/systems [get]
func SystemsExportHandler(c *gin.Context) {
	account := c.GetInt(utils.KeyAccount)
	workspaceIDs := c.GetStringSlice(utils.KeyInventoryWorkspaces)
	db := middlewares.DB(c)
	query := querySystems(db, account, workspaceIDs)
	filters, err := ParseAllFilters(c, SystemOpts)
	if err != nil {
		return
	} // Error handled in method itself
	query, _ = ApplyInventoryFilter(filters, query, "si.inventory_id")

	var systems []SystemDBLookupExtended

	query = query.Order(systemInventoryID)
	query, err = ExportListCommon(query, c, SystemOpts)
	if err != nil {
		return
	} // Error handled in method itself

	err = query.Find(&systems).Error
	if err != nil {
		utils.LogAndRespError(c, err, "db error")
		return
	}

	data := systemDBLookupsExtended2SystemDBLookups(systems)
	OutputExportData(c, data)
}

func systemDBLookupsExtended2SystemDBLookups(data []SystemDBLookupExtended) []SystemDBLookup {
	res := make([]SystemDBLookup, 0, len(data))
	for _, x := range data {
		res = append(res, SystemDBLookup{
			SystemDBLookupCommon: x.SystemDBLookupCommon,
			SystemItemAttributes: x.SystemItemAttributesExtended.SystemItemAttributes,
		})
	}
	return res
}
