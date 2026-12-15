package controllers

import (
	"app/base/database"
	"app/base/utils"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestGroupNameFilter(t *testing.T) {
	utils.SkipWithoutDB(t)
	database.Configure()

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request, _ = http.NewRequest("GET", "/?filter[group_name]=group2", nil)

	filters, err := ParseAllFilters(c, ListOpts{})
	assert.Nil(t, err)

	var systems []SystemsID
	workspaceIDs := []string{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"}
	tx := database.Systems(database.TestDB(), 1, workspaceIDs)
	tx, _ = ApplyInventoryFilter(filters, tx, "si.inventory_id")
	tx.Scan(&systems)

	assert.Equal(t, 2, len(systems))
	assert.Equal(t, uuid.MustParse("00000000-0000-0000-0000-000000000007"), systems[0].ID)
	assert.Equal(t, uuid.MustParse("00000000-0000-0000-0000-000000000008"), systems[1].ID)
}

func TestGroupNameFilter2(t *testing.T) {
	utils.SkipWithoutDB(t)
	database.Configure()

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request, _ = http.NewRequest("GET", "/?filter[group_name]=group1,group2", nil)

	filters, err := ParseAllFilters(c, ListOpts{})
	assert.Nil(t, err)

	var systems []SystemsID
	workspaceIDs := []string{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"}
	tx := database.Systems(database.TestDB(), 1, workspaceIDs)
	tx, _ = ApplyInventoryFilter(filters, tx, "si.inventory_id")
	tx.Scan(&systems)

	assert.Equal(t, 9, len(systems))
}

func TestRepeatedTagFilters(t *testing.T) {
	db, err := gorm.Open(postgres.Open(""), &gorm.Config{DryRun: true, DisableAutomaticPing: true})
	require.NoError(t, err)

	for _, tc := range []struct {
		name     string
		query    string
		expected []string
	}{
		{"same key", "tags=ns/env=prod&tags=ns/env=dev", []string{"ns/env=prod", "ns/env=dev"}},
		{"literal comma", "tags=ns/env=prod,dev&tags=ns/env=qa", []string{"ns/env=prod,dev", "ns/env=qa"}},
		{"key first", "tags=ns/env&tags=ns/env=dev", []string{"ns/env"}},
		{"key last", "tags=ns/env=dev&tags=ns/env", []string{"ns/env"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodGet, "/?"+tc.query+"&tags=other/env=qa&tags=ns/team=blue", nil)
			filters := Filters{}
			require.NoError(t, parseTags(c, filters))
			params, err := url.ParseQuery(filters.ToQueryParams())
			require.NoError(t, err)
			assert.ElementsMatch(t, append(tc.expected, "other/env=qa", "ns/team=blue"), params["tags"])

			tx, applied := ApplyInventoryWhere(filters, db.Table("system_inventory si"))
			require.True(t, applied)
			stmt := tx.Find(&[]SystemsID{}).Statement
			sql := stmt.SQL.String()
			assert.Equal(t, 2, strings.Count(sql, " AND "), sql)
			assert.Equal(t, len(tc.expected)-1, strings.Count(sql, " OR "), sql)
			if len(tc.expected) > 1 {
				assert.Regexp(t, `\(si.tags @> \$\d::jsonb OR si.tags @> \$\d::jsonb\)`, sql)
			}
		})
	}
}
