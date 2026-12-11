package controllers

import (
	"app/base/database"
	"app/base/utils"
	"app/manager/middlewares"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

var PackageVersionFields = database.MustGetQueryAttrs(&PackageVersionDBLookup{})
var PackageVersionSelect = database.MustGetSelect(&PackageVersionDBLookup{})
var PackageVersionsOpts = ListOpts{
	Fields: PackageVersionFields,
	// By default, we show only fresh systems. If all systems are required, you must pass in:true,false filter into the api
	DefaultFilters: map[string]FilterData{},
	DefaultSort:    "evra",
	StableSort:     "advisory_id", // can't use p.id or p.name_id since api shows all evras for single pkg
	SearchFields:   []string{"p.evra"},
}

type PackageVersionDBLookup struct {
	AdvisoryID int `json:"-" csv:"-" gorm:"column:advisory_id"` // needed for stable sort
	// a helper to get total number of systems
	MetaTotalHelper

	PackageVersionItem
}

type PackageVersionItem struct {
	Evra string `json:"evra" csv:"evra" query:"evra" gorm:"column:evra"`
}

type PackageVersionsResponse struct {
	Data  []PackageVersionItem `json:"data"`
	Links Links                `json:"links"`
	Meta  ListMeta             `json:"meta"`
}

func packagesNameID(db *gorm.DB, pkgName string) *gorm.DB {
	return db.Table("package_name pn").
		Where("pn.name = ?", pkgName)
}

func packageVersionsQuery(db *gorm.DB, acc int, workspaceIDs []string, packageNameIDs []int) *gorm.DB {
	query := database.SystemPackages(db, acc, workspaceIDs).
		Distinct(PackageVersionSelect).
		Where("si.stale = false").
		Where("spkg.name_id in (?)", packageNameIDs)
	return query
}

// @Summary Show me all package versions installed on some system
// @Description Show me all package versions installed on some system
// @ID packageVersions
// @Security RhIdentity
// @Accept   json
// @Produce  json
// @Param    limit          query   int     false   "Limit for paging" minimum(1) maximum(100)
// @Param    offset         query   int     false   "Offset for paging"
// @Param    package_name    path    string    true  "Package name"
// @Param    sort            query   string    false "Sort field" Enums(evra)
// @Param    search          query   string    false "Find matching text"
// @Success 200 {object} PackageVersionsResponse
// @Failure 400 {object} utils.ErrorResponse
// @Failure 404 {object} utils.ErrorResponse
// @Failure 500 {object} utils.ErrorResponse
// @Router /packages/{package_name}/versions [get]
func PackageVersionsListHandler(c *gin.Context) {
	account := c.GetInt(utils.KeyAccount)
	workspaceIDs := c.GetStringSlice(utils.KeyInventoryWorkspaces)

	packageName := c.Param("package_name")
	if packageName == "" {
		c.JSON(http.StatusBadRequest, utils.ErrorResponse{Error: "package_name param not found"})
		return
	}

	db := middlewares.DB(c)
	var packageNameIDs []int
	if err := packagesNameID(db, packageName).Pluck("pn.id", &packageNameIDs).Error; err != nil {
		utils.LogAndRespError(c, err, "database error")
		return
	}

	if len(packageNameIDs) == 0 {
		utils.LogAndRespNotFound(c, errors.New("not found"), "package not found")
		return
	}

	query := packageVersionsQuery(db, account, workspaceIDs, packageNameIDs)
	// we don't support tags and filters for this endpoint
	query, meta, params, err := ListCommon(query, c, nil, PackageVersionsOpts)
	if err != nil {
		return
	} // Error handled in method itself

	var versions []PackageVersionDBLookup
	err = query.Find(&versions).Error
	if err != nil {
		utils.LogAndRespError(c, err, "database error")
		return
	}

	var total int
	if len(versions) > 0 {
		total = versions[0].Total
	}
	data := make([]PackageVersionItem, len(versions))
	for i, v := range versions {
		data[i] = PackageVersionItem{
			Evra: v.Evra,
		}
	}
	meta, links, err := UpdateMetaLinks(c, meta, total, nil, params...)
	if err != nil {
		return // Error handled in method itself
	}

	c.JSON(http.StatusOK, PackageVersionsResponse{
		Data:  data,
		Links: *links,
		Meta:  *meta,
	})
}
