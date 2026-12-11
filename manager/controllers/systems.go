package controllers

import (
	"app/base/database"
	"app/base/utils"
	"app/manager/middlewares"
	"database/sql/driver"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bytedance/sonic"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

var SystemsFields = database.MustGetQueryAttrs(&SystemDBLookupExtended{})
var SystemsSelect = database.MustGetSelect(&SystemDBLookup{})
var SystemOpts = ListOpts{
	Fields:       SystemsFields,
	DefaultSort:  "-last_upload",
	StableSort:   systemInventoryID,
	SearchFields: []string{systemInventoryDisplayName},
}

type SystemsID struct {
	ID uuid.UUID `query:"si.inventory_id" gorm:"column:inventory_id"`
	MetaTotalHelper
}

type SystemsSatelliteManagedID struct {
	ID uuid.UUID `query:"si.inventory_id" gorm:"column:inventory_id"`
	SystemSatelliteManaged
	MetaTotalHelper
}

// nolint: lll
type SystemDBLookupCommon struct {
	SystemIDAttribute
	MetaTotalHelper
	TotalPatched   int `json:"-" csv:"-" query:"count(*) filter (where si.stale = false and spatch.packages_installable = 0) over ()" gorm:"column:total_patched"`
	TotalUnpatched int `json:"-" csv:"-" query:"count(*) filter (where si.stale = false and spatch.packages_installable > 0) over ()" gorm:"column:total_unpatched"`
	TotalStale     int `json:"-" csv:"-" query:"count(*) filter (where si.stale = true) over ()" gorm:"column:total_stale"`
}

type SystemDBLookup struct {
	SystemDBLookupCommon
	SystemItemAttributes
}

type SystemDBLookupExtended struct {
	SystemDBLookupCommon
	SystemItemAttributesExtended
}

// nolint: lll
type SystemItemAttributes struct {
	SystemDisplayName
	OSAttributes
	SystemTags

	LastEvaluation *time.Time `json:"last_evaluation" csv:"last_evaluation" query:"spatch.last_evaluation" gorm:"column:last_evaluation"`
	RhsaCount      int        `json:"rhsa_count" csv:"rhsa_count" query:"spatch.installable_advisory_sec_count_cache" gorm:"column:rhsa_count"`
	RhbaCount      int        `json:"rhba_count" csv:"rhba_count" query:"spatch.installable_advisory_bug_count_cache" gorm:"column:rhba_count"`
	RheaCount      int        `json:"rhea_count" csv:"rhea_count" query:"spatch.installable_advisory_enh_count_cache" gorm:"column:rhea_count"`
	OtherCount     int        `json:"other_count" csv:"other_count" query:"(spatch.installable_advisory_count_cache - spatch.installable_advisory_sec_count_cache - spatch.installable_advisory_bug_count_cache - spatch.installable_advisory_enh_count_cache)" gorm:"column:other_count"`

	PackagesInstalled int `json:"packages_installed" csv:"packages_installed" query:"spatch.packages_installed" gorm:"column:packages_installed"`

	BaselineNameAttr

	SystemLastUpload
	SystemTimestamps
	SystemStale
	SystemSatelliteManaged
	SystemBootc
	SystemBuiltPkgcache
	PackagesInstallable   int `json:"packages_installable" csv:"packages_installable" query:"spatch.packages_installable" gorm:"column:packages_installable"`
	PackagesApplicable    int `json:"packages_applicable" csv:"packages_applicable" query:"spatch.packages_applicable" gorm:"column:packages_applicable"`
	InstallableRhsaCount  int `json:"installable_rhsa_count" csv:"installable_rhsa_count" query:"spatch.installable_advisory_sec_count_cache" gorm:"column:installable_rhsa_count"`
	InstallableRhbaCount  int `json:"installable_rhba_count" csv:"installable_rhba_count" query:"spatch.installable_advisory_bug_count_cache" gorm:"column:installable_rhba_count"`
	InstallableRheaCount  int `json:"installable_rhea_count" csv:"installable_rhea_count" query:"spatch.installable_advisory_enh_count_cache" gorm:"column:installable_rhea_count"`
	InstallableOtherCount int `json:"installable_other_count" csv:"installable_other_count" query:"(spatch.installable_advisory_count_cache - spatch.installable_advisory_sec_count_cache - spatch.installable_advisory_bug_count_cache - spatch.installable_advisory_enh_count_cache)" gorm:"column:installable_other_count"`
	ApplicableRhsaCount   int `json:"applicable_rhsa_count" csv:"applicable_rhsa_count" query:"spatch.applicable_advisory_sec_count_cache" gorm:"column:applicable_rhsa_count"`
	ApplicableRhbaCount   int `json:"applicable_rhba_count" csv:"applicable_rhba_count" query:"spatch.applicable_advisory_bug_count_cache" gorm:"column:applicable_rhba_count"`
	ApplicableRheaCount   int `json:"applicable_rhea_count" csv:"applicable_rhea_count" query:"spatch.applicable_advisory_enh_count_cache" gorm:"column:applicable_rhea_count"`
	ApplicableOtherCount  int `json:"applicable_other_count" csv:"applicable_other_count" query:"(spatch.applicable_advisory_count_cache - spatch.installable_advisory_sec_count_cache - spatch.installable_advisory_bug_count_cache - spatch.installable_advisory_enh_count_cache)" gorm:"column:applicable_other_count"`
	BaselineIDAttr
	TemplateAttibutes
	SystemGroups
	SystemWorkspace
	SystemArch
}

// nolint: lll
type SystemItemAttributesExtended struct {
	SystemItemAttributes
	ThirdParty        bool `json:"third_party" csv:"third_party" query:"spatch.third_party" gorm:"column:third_party"`
	PackagesUpdatable int  `json:"packages_updatable" csv:"packages_updatable" query:"spatch.packages_installable" gorm:"column:packages_updatable"`

	OSName  string `json:"os_name" csv:"os_name" query:"si.os_name" gorm:"column:osname"`
	OSMajor string `json:"os_major" csv:"os_major" query:"si.os_major" gorm:"column:osmajor"`
	OSMinor string `json:"os_minor" csv:"os_minor" query:"si.os_minor" gorm:"column:osminor"`
	BaselineUpToDateAttr
}

type SystemTagsList []SystemTag
type SystemGroupsList []SystemGroup

type SystemJSONBItemType interface {
	SystemTagsList | SystemGroupsList
}

func (v SystemTagsList) String() string {
	return SystemJSONBItemString(v)
}

func (v SystemTagsList) Value() (driver.Value, error) {
	return SystemJSONBItemValue(v)
}

func (v *SystemTagsList) Scan(value interface{}) error {
	return SystemJSONBItemScan(v, value)
}

func (v SystemGroupsList) String() string {
	return SystemJSONBItemString(v)
}

func (v SystemGroupsList) Value() (driver.Value, error) {
	return SystemJSONBItemValue(v)
}

func (v *SystemGroupsList) Scan(value interface{}) error {
	return SystemJSONBItemScan(v, value)
}

func SystemJSONBItemString[T SystemJSONBItemType](v T) string {
	b, err := sonic.Marshal(v)
	if err != nil {
		utils.LogError("err", err, "Unable to convert tags struct to json")
	}
	replacedQuotes := strings.ReplaceAll(string(b), `"`, `'`) // use the same way as "vulnerability app"
	return replacedQuotes
}

func SystemJSONBItemValue[T SystemJSONBItemType](v T) (driver.Value, error) {
	return sonic.Marshal(v)
}

func SystemJSONBItemScan[T SystemJSONBItemType](v *T, value interface{}) error {
	b, ok := value.([]byte)
	if !ok {
		return errors.New("type assertion to []byte failed")
	}
	err := sonic.Unmarshal(b, &v)
	return err
}

type SystemItemExtended struct {
	Attributes SystemItemAttributesExtended `json:"attributes"`
	ID         uuid.UUID                    `json:"id"`
	Type       string                       `json:"type"`
}

type SystemItem struct {
	Attributes SystemItemAttributes `json:"attributes"`
	ID         uuid.UUID            `json:"id"`
	Type       string               `json:"type"`
}

type SystemsResponse struct {
	Data  []SystemItem `json:"data"`
	Links Links        `json:"links"`
	Meta  ListMeta     `json:"meta"`
}

// SystemsListPostRequest body for POST /systems (inventory UUIDs).
type SystemsListPostRequest struct {
	IDs []string `json:"ids"`
}

func validateSystemsListIDs(ids []string) error {
	for _, id := range ids {
		if _, err := uuid.Parse(id); err != nil {
			return fmt.Errorf("'%s' is not a valid UUID", id)
		}
	}
	return nil
}

func systemsCommon(c *gin.Context, ids []string) (*gorm.DB, *ListMeta, []string, error) {
	account := c.GetInt(utils.KeyAccount)
	workspaceIDs := c.GetStringSlice(utils.KeyInventoryWorkspaces)
	db := middlewares.DB(c)
	query := querySystems(db, account, workspaceIDs)
	filters, err := ParseAllFilters(c, SystemOpts)
	if err != nil {
		return nil, nil, nil, err
	} // Error handled method itself
	if len(ids) > 0 {
		filters["id"] = FilterData{
			Type:     ColumnFilter,
			Operator: OpIn,
			Values:   ids,
		}
	}
	query, _ = ApplyInventoryFilter(filters, query, "si.inventory_id")
	query, meta, params, err := ListCommon(query, c, filters, SystemOpts)
	// Error handled method itself
	return query, meta, params, err
}

func systemsListResponse(c *gin.Context, query *gorm.DB, meta *ListMeta, params []string) {
	var systems []SystemDBLookup
	err := query.Find(&systems).Error
	if err != nil {
		utils.LogAndRespError(c, err, "db error")
		return
	}

	data, total, subtotals := systemDBLookups2SystemItems(systems)
	meta, links, err := UpdateMetaLinks(c, meta, total, subtotals, params...)
	if err != nil {
		return // Error handled in method itself
	}
	resp := SystemsResponse{
		Data:  data,
		Links: *links,
		Meta:  *meta,
	}
	c.JSON(http.StatusOK, &resp)
}

// nolint: lll
// @Summary Show me all my systems
// @Description Show me all my systems
// @ID listSystems
// @Security RhIdentity
// @Accept   json
// @Produce  json
// @Param    limit      query   int     false   "Limit for paging" minimum(1) maximum(100)
// @Param    offset     query   int     false   "Offset for paging"
// @Param    sort       query   string  false   "Sort field" Enums(id,display_name,last_upload,rhsa_count,rhba_count,rhea_count,other_count,stale,packages_installed,baseline_name,groups,satellite_managed,built_pkgcache,template_name,osname,osmajor,osminor)
// @Param    search     query   string  false   "Find matching text"
// @Param    filter[id]                     query   string  false   "Filter"
// @Param    filter[display_name]           query   string  false   "Filter"
// @Param    filter[last_evaluation]        query   string  false   "Filter"
// @Param    filter[last_upload]            query   string  false   "Filter"
// @Param    filter[rhsa_count]             query   int    false   "Filter"
// @Param    filter[rhba_count]             query   int    false   "Filter"
// @Param    filter[rhea_count]             query   int    false   "Filter"
// @Param    filter[other_count]            query   int    false   "Filter"
// @Param    filter[installable_rhsa_count] query   int    false   "Filter"
// @Param    filter[installable_rhba_count] query   int    false   "Filter"
// @Param    filter[installable_rhea_count] query   int    false   "Filter"
// @Param    filter[installable_other_count] query  int    false   "Filter"
// @Param    filter[applicable_rhsa_count]  query   int    false   "Filter"
// @Param    filter[applicable_rhba_count]  query   int    false   "Filter"
// @Param    filter[applicable_rhea_count]  query   int    false   "Filter"
// @Param    filter[applicable_other_count] query   int    false   "Filter"
// @Param    filter[stale]                  query   bool   false   "Filter"
// @Param    filter[packages_installed]     query   int    false   "Filter"
// @Param    filter[packages_installable]   query   int    false   "Filter"
// @Param    filter[packages_applicable]    query   int    false   "Filter"
// @Param    filter[packages_updatable]     query   int    false   "Filter"
// @Param    filter[stale_timestamp]        query   string  false   "Filter"
// @Param    filter[stale_warning_timestamp] query  string  false   "Filter"
// @Param    filter[culled_timestamp]       query   string  false   "Filter"
// @Param    filter[created]                query   string  false   "Filter"
// @Param    filter[baseline_name]          query   string  false   "Filter"
// @Param    filter[template_name]          query   string  false   "Filter"
// @Param    filter[template_uuid]          query   string  false   "Filter"
// @Param    filter[satellite_managed] 		query   bool    false   "Filter"
// @Param    filter[built_pkgcache]         query   bool    false   "Filter"
// @Param    filter[arch]                   query   string  false   "Filter"
// @Param    filter[os]                     query   string  false   "Filter OS version"
// @Param    filter[osname]                 query   string  false   "Filter OS name"
// @Param    filter[osmajor]                query   string  false   "Filter OS major version"
// @Param    filter[osminor]                query   string  false   "Filter OS minor version"
// @Param    tags                           query   []string false  "Tag filter"
// @Param    filter[group_name] 									query   []string false "Filter systems by inventory groups"
// @Param    filter[system_profile][sap_system]                     query   bool  false   "Filter only SAP systems"
// @Param    filter[system_profile][sap_sids]	                    query   []string false  "Filter systems by their SAP SIDs"
// @Param    filter[system_profile][ansible]                        query   string  false   "Filter systems by ansible"
// @Param    filter[system_profile][ansible][controller_version]    query   string  false   "Filter systems by ansible version"
// @Param    filter[system_profile][mssql]                          query   string  false   "Filter systems by mssql version"
// @Param    filter[system_profile][mssql][version]                 query   string  false   "Filter systems by mssql version"
// @Param    filter[system_profile][crowdstrike]                    query   string  false   "Filter systems by crowdstrike"
// @Param    filter[system_profile][ibm_db2]                        query   string  false   "Filter systems by ibm_db2"
// @Param    filter[system_profile][intersystems]                   query   string  false   "Filter systems by intersystems"
// @Param    filter[system_profile][oracle_db]                      query   string  false   "Filter systems by oracle_db"
// @Param    filter[system_profile][rhel_ai]                        query   string  false   "Filter systems by rhel_ai"
// @Param    filter[system_profile][satellite]                      query   string  false   "Filter systems by satellite"
// @Success 200 {object} SystemsResponse
// @Failure 400 {object} utils.ErrorResponse
// @Failure 500 {object} utils.ErrorResponse
// @Router /systems [get]
func SystemsListHandler(c *gin.Context) {
	query, meta, params, err := systemsCommon(c, nil)
	if err != nil {
		return
	} // Error handled in method itself

	systemsListResponse(c, query, meta, params)
}

// nolint: lll
// @Summary List systems by inventory IDs
// @Description Same response as GET /systems, restricted to the given inventory IDs. Use query parameters for paging, sort, search, and filters.
// @ID listSystemsPost
// @Security RhIdentity
// @Accept   json
// @Produce  json
// @Param    body       body    SystemsListPostRequest true "Inventory IDs"
// @Param    limit      query   int     false   "Limit for paging" minimum(1) maximum(100)
// @Param    offset     query   int     false   "Offset for paging"
// @Param    sort       query   string  false   "Sort field" Enums(id,display_name,last_upload,rhsa_count,rhba_count,rhea_count,other_count,stale,packages_installed,baseline_name,groups,satellite_managed,built_pkgcache,template_name,osname,osmajor,osminor)
// @Param    search     query   string  false   "Find matching text"
// @Param    filter[display_name]           query   string  false   "Filter"
// @Param    filter[last_evaluation]        query   string  false   "Filter"
// @Param    filter[last_upload]            query   string  false   "Filter"
// @Param    filter[rhsa_count]             query   int    false   "Filter"
// @Param    filter[rhba_count]             query   int    false   "Filter"
// @Param    filter[rhea_count]             query   int    false   "Filter"
// @Param    filter[other_count]            query   int    false   "Filter"
// @Param    filter[installable_rhsa_count] query   int    false   "Filter"
// @Param    filter[installable_rhba_count] query   int    false   "Filter"
// @Param    filter[installable_rhea_count] query   int    false   "Filter"
// @Param    filter[installable_other_count] query  int    false   "Filter"
// @Param    filter[applicable_rhsa_count]  query   int    false   "Filter"
// @Param    filter[applicable_rhba_count]  query   int    false   "Filter"
// @Param    filter[applicable_rhea_count]  query   int    false   "Filter"
// @Param    filter[applicable_other_count] query   int    false   "Filter"
// @Param    filter[stale]                  query   bool   false   "Filter"
// @Param    filter[packages_installed]     query   int    false   "Filter"
// @Param    filter[packages_installable]   query   int    false   "Filter"
// @Param    filter[packages_applicable]    query   int    false   "Filter"
// @Param    filter[packages_updatable]     query   int    false   "Filter"
// @Param    filter[stale_timestamp]        query   string  false   "Filter"
// @Param    filter[stale_warning_timestamp] query  string  false   "Filter"
// @Param    filter[culled_timestamp]       query   string  false   "Filter"
// @Param    filter[created]                query   string  false   "Filter"
// @Param    filter[baseline_name]          query   string  false   "Filter"
// @Param    filter[template_name]          query   string  false   "Filter"
// @Param    filter[template_uuid]          query   string  false   "Filter"
// @Param    filter[satellite_managed] 		query   bool    false   "Filter"
// @Param    filter[built_pkgcache]         query   bool    false   "Filter"
// @Param    filter[arch]                   query   string  false   "Filter"
// @Param    filter[os]                     query   string  false   "Filter OS version"
// @Param    filter[osname]                 query   string  false   "Filter OS name"
// @Param    filter[osmajor]                query   string  false   "Filter OS major version"
// @Param    filter[osminor]                query   string  false   "Filter OS minor version"
// @Param    tags                           query   []string false  "Tag filter"
// @Param    filter[group_name] 									query   []string false "Filter systems by inventory groups"
// @Param    filter[system_profile][sap_system]                     query   bool  false   "Filter only SAP systems"
// @Param    filter[system_profile][sap_sids]	                    query   []string false  "Filter systems by their SAP SIDs"
// @Param    filter[system_profile][ansible]                        query   string  false   "Filter systems by ansible"
// @Param    filter[system_profile][ansible][controller_version]    query   string  false   "Filter systems by ansible version"
// @Param    filter[system_profile][mssql]                          query   string  false   "Filter systems by mssql version"
// @Param    filter[system_profile][mssql][version]                 query   string  false   "Filter systems by mssql version"
// @Param    filter[system_profile][crowdstrike]                    query   string  false   "Filter systems by crowdstrike"
// @Param    filter[system_profile][ibm_db2]                        query   string  false   "Filter systems by ibm_db2"
// @Param    filter[system_profile][intersystems]                   query   string  false   "Filter systems by intersystems"
// @Param    filter[system_profile][oracle_db]                      query   string  false   "Filter systems by oracle_db"
// @Param    filter[system_profile][rhel_ai]                        query   string  false   "Filter systems by rhel_ai"
// @Param    filter[system_profile][satellite]                      query   string  false   "Filter systems by satellite"
// @Success 200 {object} SystemsResponse
// @Failure 400 {object} utils.ErrorResponse
// @Failure 500 {object} utils.ErrorResponse
// @Router /systems [post]
func SystemsListPostHandler(c *gin.Context) {
	var req SystemsListPostRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		utils.LogAndRespBadRequest(c, err, fmt.Sprintf("Invalid request body: %s", err.Error()))
		return
	}
	if err := validateSystemsListIDs(req.IDs); err != nil {
		utils.LogAndRespBadRequest(c, err, err.Error())
		return
	}

	query, meta, params, err := systemsCommon(c, req.IDs)
	if err != nil {
		return
	} // Error handled in method itself

	systemsListResponse(c, query, meta, params)
}

// nolint: lll
// @Summary Show me all my systems
// @Description Show me all my systems
// @ID listSystemsIds
// @Security RhIdentity
// @Accept   json
// @Produce  json
// @Param    limit      query   int     false   "Limit for paging" minimum(1) maximum(100)
// @Param    offset     query   int     false   "Offset for paging"
// @Param    sort       query   string  false   "Sort field" Enums(id,display_name,last_upload,rhsa_count,rhba_count,rhea_count,other_count,stale,packages_installed,baseline_name,groups,satellite_managed,built_pkgcache,template_name,osname,osmajor,osminor)
// @Param    search     query   string  false   "Find matching text"
// @Param    filter[id]                     query   string  false   "Filter"
// @Param    filter[display_name]           query   string  false   "Filter"
// @Param    filter[last_evaluation]        query   string  false   "Filter"
// @Param    filter[last_upload]            query   string  false   "Filter"
// @Param    filter[rhsa_count]             query   int     false   "Filter"
// @Param    filter[rhba_count]             query   int     false   "Filter"
// @Param    filter[rhea_count]             query   int     false   "Filter"
// @Param    filter[other_count]            query   int     false   "Filter"
// @Param    filter[installable_rhsa_count] query   int     false   "Filter"
// @Param    filter[installable_rhba_count] query   int     false   "Filter"
// @Param    filter[installable_rhea_count] query   int     false   "Filter"
// @Param    filter[installable_other_count] query  int     false   "Filter"
// @Param    filter[applicable_rhsa_count]  query   int     false   "Filter"
// @Param    filter[applicable_rhba_count]  query   int     false   "Filter"
// @Param    filter[applicable_rhea_count]  query   int     false   "Filter"
// @Param    filter[applicable_other_count] query   int     false   "Filter"
// @Param    filter[stale]                  query   bool    false   "Filter"
// @Param    filter[packages_installed]     query   int     false   "Filter"
// @Param    filter[packages_installable]   query   int     false   "Filter"
// @Param    filter[packages_applicable]    query   int     false   "Filter"
// @Param    filter[packages_updatable]     query   int    false   "Filter"
// @Param    filter[stale_timestamp]        query   string  false   "Filter"
// @Param    filter[stale_warning_timestamp] query  string  false   "Filter"
// @Param    filter[culled_timestamp]       query   string  false   "Filter"
// @Param    filter[created]                query   string  false   "Filter"
// @Param    filter[baseline_name]          query   string  false   "Filter"
// @Param    filter[template_name]          query   string  false   "Filter"
// @Param    filter[template_uuid]          query   string  false   "Filter"
// @Param    filter[os]                     query   string  false   "Filter OS version"
// @Param    filter[osname]                 query   string  false   "Filter OS name"
// @Param    filter[osmajor]                query   string  false   "Filter OS major version"
// @Param    filter[osminor]                query   string  false   "Filter OS minor version"
// @Param    filter[satellite_managed]      query   bool    false   "Filter"
// @Param    filter[built_pkgcache]         query   bool    false   "Filter"
// @Param    filter[arch]                   query   string  false   "Filter"
// @Param    tags                           query   []string false  "Tag filter"
// @Param    filter[group_name] 									query	[]string 	false "Filter systems by inventory groups"
// @Param    filter[system_profile][sap_system]                     query   bool  false   "Filter only SAP systems"
// @Param    filter[system_profile][sap_sids]	                    query   []string false  "Filter systems by their SAP SIDs"
// @Param    filter[system_profile][ansible]                        query   string  false   "Filter systems by ansible"
// @Param    filter[system_profile][ansible][controller_version]    query   string  false   "Filter systems by ansible version"
// @Param    filter[system_profile][mssql]                          query   string  false   "Filter systems by mssql version"
// @Param    filter[system_profile][mssql][version]                 query   string  false   "Filter systems by mssql version"
// @Param    filter[system_profile][crowdstrike]                    query   string  false   "Filter systems by crowdstrike"
// @Param    filter[system_profile][ibm_db2]                        query   string  false   "Filter systems by ibm_db2"
// @Param    filter[system_profile][intersystems]                   query   string  false   "Filter systems by intersystems"
// @Param    filter[system_profile][oracle_db]                      query   string  false   "Filter systems by oracle_db"
// @Param    filter[system_profile][rhel_ai]                        query   string  false   "Filter systems by rhel_ai"
// @Param    filter[system_profile][satellite]                      query   string  false   "Filter systems by satellite"
// @Success 200 {object} IDsSatelliteManagedResponse
// @Failure 400 {object} utils.ErrorResponse
// @Failure 500 {object} utils.ErrorResponse
// @Router /ids/systems [get]
func SystemsListIDsHandler(c *gin.Context) {
	query, meta, _, err := systemsCommon(c, nil)
	if err != nil {
		return
	} // Error handled in method itself

	var sids []SystemsSatelliteManagedID

	if err = query.Scan(&sids).Error; err != nil {
		utils.LogAndRespError(c, err, "db error")
		return
	}

	resp, err := systemsSatelliteIDs(c, sids, meta)
	if err != nil {
		return // Error handled in method itself
	}
	c.JSON(http.StatusOK, &resp)
}

func querySystems(db *gorm.DB, account int, workspaceIDs []string) *gorm.DB {
	return database.Systems(db, account, workspaceIDs, database.JoinTemplates).Select(SystemsSelect)
}
