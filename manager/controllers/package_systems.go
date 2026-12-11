package controllers

import (
	"app/base/database"
	"app/base/utils"
	"app/manager/middlewares"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

var PackageSystemFields = database.MustGetQueryAttrs(&PackageSystemDBLookup{})
var PackageSystemsSelect = database.MustGetSelect(&PackageSystemDBLookup{})
var PackageSystemsOpts = ListOpts{
	Fields: PackageSystemFields,
	// By default, we show only fresh systems. If all systems are required, you must pass in:true,false filter into the api
	DefaultFilters: map[string]FilterData{},
	DefaultSort:    "inventory_id",
	StableSort:     systemInventoryID,
	SearchFields:   []string{systemInventoryDisplayName},
}

//nolint:lll
type PackageSystemItem struct {
	SystemIDAttribute
	SystemDisplayName
	InstalledEVRA string `json:"installed_evra" csv:"installed_evra" query:"p.evra" gorm:"column:installed_evra"`
	AvailableEVRA string `json:"available_evra" csv:"available_evra" query:"null" gorm:"-"`
	Updatable     bool   `json:"updatable" csv:"updatable" query:"(spkg.installable_id IS NOT NULL)" gorm:"column:updatable"`
	SystemTags
	BaselineAttributes
	TemplateAttibutes
	// helper to get AvailableEVRA (latest_evra)
	InstallableEVRA string `json:"-" csv:"-" query:"pi.evra" gorm:"column:installable_evra"`
	ApplicableEVRA  string `json:"-" csv:"-" query:"pa.evra" gorm:"column:applicable_evra"`
	SystemSatelliteManaged
	BaselineIDAttr
	OSAttributes
	UpdateStatus string `json:"update_status" csv:"update_status" query:"CASE WHEN spkg.installable_id is not null THEN 'Installable' WHEN spkg.applicable_id is not null THEN 'Applicable' ELSE 'None' END" gorm:"column:update_status"`
	SystemGroups
	SystemWorkspace
}

type PackageSystemDBLookup struct {
	MetaTotalHelper

	PackageSystemItem
}

type PackageSystemsResponse struct {
	Data  []PackageSystemItem `json:"data"`
	Links Links               `json:"links"`
	Meta  ListMeta            `json:"meta"`
}

func packageSystemsQuery(db *gorm.DB, acc int, workspaceIDs []string, packageName string, packageIDs []int,
) *gorm.DB {
	query := database.SystemPackages(db, acc, workspaceIDs,
		database.JoinTemplates, database.JoinInstallableApplicablePackages).
		Select(PackageSystemsSelect).
		Where("si.stale = false").
		Where("pn.name = ?", packageName).
		Where("spkg.package_id in (?)", packageIDs)
	return query
}

func packageSystemsCommon(db *gorm.DB, c *gin.Context) (*gorm.DB, *ListMeta, []string, error) {
	account := c.GetInt(utils.KeyAccount)
	workspaceIDs := c.GetStringSlice(utils.KeyInventoryWorkspaces)
	var filters map[string]FilterData

	packageName := c.Param("package_name")
	if packageName == "" {
		c.JSON(http.StatusBadRequest, utils.ErrorResponse{Error: "package_name param not found"})
		return nil, nil, nil, errors.New("package_name param not found")
	}

	var packageIDs []int
	if err := database.PackageByName(db, packageName).Pluck("p.id", &packageIDs).Error; err != nil {
		utils.LogAndRespError(c, err, "database error")
		return nil, nil, nil, err
	}

	if len(packageIDs) == 0 {
		utils.LogAndRespNotFound(c, errors.New("not found"), "package not found")
		return nil, nil, nil, errors.New("package not found")
	}

	query := packageSystemsQuery(db, account, workspaceIDs, packageName, packageIDs)
	filters, err := ParseAllFilters(c, PackageSystemsOpts)
	if err != nil {
		return nil, nil, nil, err
	} // Error handled in method itself
	query, _ = ApplyInventoryFilter(filters, query, "si.inventory_id")
	query, meta, params, err := ListCommon(query, c, filters, PackageSystemsOpts)
	// Error handled in method itself
	return query, meta, params, err
}

// nolint: lll
// @Summary Show me all my systems which have a package installed
// @Description  Show me all my systems which have a package installed
// @ID packageSystems
// @Security RhIdentity
// @Accept   json
// @Produce  json
// @Param    limit          query   int     false   "Limit for paging" minimum(1) maximum(100)
// @Param    offset         query   int     false   "Offset for paging"
// @Param    package_name    path    string    true  "Package name"
// @Param    sort            query   string    false "Sort field" Enums(id,display_name,installed_evra,updatable,update_status,os,groups,satellite_managed,template_name)
// @Param    search          query   string    false "Find matching text"
// @Param    filter[installed_evra]  query   string  false "Filter"
// @Param    filter[update_status]   query   string  false "Filter"
// @Param    filter[os]              query   string  false "Filter OS version"
// @Param    tags            query   []string  false "Tag filter"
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
// @Param    filter[satellite_managed] 								query string  	false "Filter systems managed by satellite"
// @Param    filter[updatable]       								query   bool    false "Filter"
// @Success 200 {object} PackageSystemsResponse
// @Failure 400 {object} utils.ErrorResponse
// @Failure 404 {object} utils.ErrorResponse
// @Failure 500 {object} utils.ErrorResponse
// @Router /packages/{package_name}/systems [get]
func PackageSystemsListHandler(c *gin.Context) {
	db := middlewares.DB(c)

	query, meta, params, err := packageSystemsCommon(db, c)
	if err != nil {
		return
	} // Error handled in method itself

	var systems []PackageSystemDBLookup
	err = query.Find(&systems).Error
	if err != nil {
		utils.LogAndRespError(c, err, "database error")
		return
	}

	outputItems, total := packageSystemDBLookups2PackageSystemItems(systems)

	meta, links, err := UpdateMetaLinks(c, meta, total, nil, params...)
	if err != nil {
		return // Error handled in method itself
	}

	response := PackageSystemsResponse{
		Data:  outputItems,
		Links: *links,
		Meta:  *meta,
	}
	c.JSON(http.StatusOK, response)
}

// nolint: lll
// @Summary Show me all my systems which have a package installed
// @Description  Show me all my systems which have a package installed
// @ID packageSystemsIds
// @Security RhIdentity
// @Accept   json
// @Produce  json
// @Param    limit          query   int     false   "Limit for paging" minimum(1) maximum(100)
// @Param    offset         query   int     false   "Offset for paging"
// @Param    package_name    path    string    true  "Package name"
// @Param    sort            query   string    false "Sort field" Enums(id,display_name,installed_evra,updatable,update_status,os,groups,satellite_managed,template_name)
// @Param    search          query   string    false "Find matching text"
// @Param    filter[installed_evra]  query   string  false "Filter"
// @Param    filter[update_status]   query   string  false "Filter"
// @Param    filter[os]              query   string  false "Filter OS version"
// @Param    tags            query   []string  false "Tag filter"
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
// @Param    filter[satellite_managed] 								query string  	false "Filter systems managed by satellite"
// @Success 200 {object} IDsStatusResponse
// @Failure 400 {object} utils.ErrorResponse
// @Failure 404 {object} utils.ErrorResponse
// @Failure 500 {object} utils.ErrorResponse
// @Router /ids/packages/{package_name}/systems [get]
func PackageSystemsListIDsHandler(c *gin.Context) {
	db := middlewares.DB(c)
	query, meta, _, err := packageSystemsCommon(db, c)
	if err != nil {
		return
	} // Error handled in method itself

	var sids []SystemsStatusID
	err = query.Find(&sids).Error
	if err != nil {
		utils.LogAndRespError(c, err, "database error")
		return
	}

	resp, err := systemsIDsStatus(c, sids, meta)
	if err != nil {
		return // Error handled in method itself
	}
	c.JSON(http.StatusOK, &resp)
}

func packageSystemDBLookups2PackageSystemItems(systems []PackageSystemDBLookup) ([]PackageSystemItem, int) {
	var total int
	if len(systems) > 0 {
		total = systems[0].Total
	}
	data := make([]PackageSystemItem, len(systems))
	for i := range systems {
		data[i] = systems[i].PackageSystemItem
		data[i].AvailableEVRA = data[i].InstallableEVRA
		if len(data[i].ApplicableEVRA) > 0 {
			data[i].AvailableEVRA = data[i].ApplicableEVRA
		}
	}
	return data, total
}
