package listener

import (
	"app/base"
	"app/base/core"
	"app/base/database"
	"app/base/models"
	"app/base/mqueue"
	"app/base/utils"
	"testing"

	"github.com/bytedance/sonic"
	"github.com/google/uuid"
	log "github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
)

var notexistid = uuid.MustParse("99c0ffee-0000-0000-0000-999999999999")

func TestUpdateSystem(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()
	configure()

	deleteData(t)
	createTestSystemInDB(t, testInventoryID, 1, testInventoryID.String())

	ev := createTestUploadEvent("1", testInventoryID, "puptoo", false, false, "created")
	name := "TEST_NAME"
	ev.Host.DisplayName = &name
	ev.Host.SystemProfile.InstalledPackages = &[]string{"kernel-0:4.18.0-193.1.2.el8_2.x86_64"}
	assert.NoError(t, HandleUpload(base.Context, ev))

	var system models.SystemInventory
	assert.NoError(t, database.TestDB().Order("ID DESC").Find(&system, "inventory_id = ?", testInventoryID).Error)

	assert.Equal(t, name, system.DisplayName)
}

func TestDeleteSystem(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()
	deleteData(t)
	createTestSystemInDB(t, testInventoryID, 1, testInventoryID.String())

	deleteEvent := createTestDeleteEvent(testInventoryID)
	err := HandleDelete(base.Context, deleteEvent)
	assert.NoError(t, err)
	assertSystemCulled(t)
	var system models.SystemInventory
	assert.NoError(t, database.TestDB().Take(&system, "inventory_id = ?", testInventoryID).Error)
	assert.NotNil(t, system.CulledTimestamp)
	assert.Equal(t, system.CulledTimestamp, system.StaleTimestamp)
	assert.Equal(t, system.CulledTimestamp, system.StaleWarningTimestamp)
	assert.False(t, system.Stale, "culling must publish the stale transition")
	deleteData(t)
}

func TestDeleteSystemWarn1(t *testing.T) {
	logHook := utils.NewTestLogHook()
	log.AddHook(logHook)
	deleteEvent := createTestDeleteEvent(testInventoryID)
	deleteEvent.Type = nil

	data, err := sonic.Marshal(deleteEvent)
	assert.NoError(t, err)

	err = EventsMessageHandler(base.Context, mqueue.KafkaMessage{Value: data})
	assert.Equal(t, WarnEmptyEventType, logHook.LogEntries[len(logHook.LogEntries)-1].Message)

	assert.NoError(t, err)
}

func TestDeleteSystemWarn2(t *testing.T) {
	logHook := utils.NewTestLogHook()
	log.AddHook(logHook)
	deleteEvent := createTestDeleteEvent(testInventoryID)
	nonDeleteType := "no-delete"
	deleteEvent.Type = &nonDeleteType

	data, err := sonic.Marshal(deleteEvent)
	assert.NoError(t, err)

	err = EventsMessageHandler(base.Context, mqueue.KafkaMessage{Value: data})
	assert.Equal(t, WarnUnknownType, logHook.LogEntries[len(logHook.LogEntries)-1].Message)

	assert.NoError(t, err)
}

func TestDeleteSystemWarn3(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()
	configure()

	logHook := utils.NewTestLogHook()
	log.AddHook(logHook)

	deleteEvent := createTestDeleteEvent(notexistid)
	err := HandleDelete(base.Context, deleteEvent)
	assert.NoError(t, err)

	assert.Equal(t, WarnNoRowsModified, logHook.LogEntries[len(logHook.LogEntries)-1].Message)
}

func TestUploadAfterDelete(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()
	configure()
	deleteData(t)

	// system is not in database and the first event is delete
	deleteEvent := createTestDeleteEvent(testInventoryID)
	err := HandleDelete(base.Context, deleteEvent)
	assert.NoError(t, err)

	// upload will be skipped and system won't be created
	uploadEvent := createTestUploadEvent("1", testInventoryID, "puptoo", true, false, "created")
	err = HandleUpload(base.Context, uploadEvent)
	assert.NoError(t, err)
	assertSystemNotInDB(t)

	deleteData(t)
}

func TestCreateDeleteUpload(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()
	configure()
	deleteData(t)

	uploadEvent := createTestUploadEvent("1", testInventoryID, "puptoo", true, false, "created")
	originalName := "UPLOADED"
	uploadEvent.Host.DisplayName = &originalName
	err := HandleUpload(base.Context, uploadEvent)
	assert.NoError(t, err)

	// delete marks the system but not physically delete it
	deleteEvent := createTestDeleteEvent(testInventoryID)
	err = HandleDelete(base.Context, deleteEvent)
	assert.NoError(t, err)
	assertSystemCulled(t)

	// second upload of now deleted system should not change anything
	changedName := "UPDATED"
	uploadEvent.Host.DisplayName = &changedName
	err = HandleUpload(base.Context, uploadEvent)
	assert.NoError(t, err)

	var system models.SystemInventory
	assert.NoError(t, database.TestDB().Order("ID DESC").Find(&system, "inventory_id = ?", testInventoryID).Error)
	assert.Equal(t, originalName, system.DisplayName)

	deleteData(t)
}

func TestDeleteCleanup(t *testing.T) {
	utils.SkipWithoutDB(t)
	core.SetupTestEnvironment()
	configure()

	err := database.TestDB().Exec("DELETE FROM deleted_system").Error
	assert.NoError(t, err)
}
