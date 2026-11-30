package listener

import (
	"app/base"
	"app/base/api"
	"app/base/candlepin"
	"app/base/database"
	"app/base/inventory"
	"app/base/models"
	"app/base/mqueue"
	"app/base/telemetry"
	"app/base/types"
	"app/base/utils"
	"app/base/vmaas"
	"app/manager/middlewares"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	stdErrors "errors"

	"github.com/bytedance/sonic"
	"github.com/bytedance/sonic/encoder"
	"github.com/pkg/errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	WarnPayloadTracker        = "unable to send message to payload tracker"
	ErrorNoAccountProvided    = "no account provided in host message"
	ErrorKafkaSend            = "unable to send evaluation message"
	ErrorProcessUpload        = "unable to process upload"
	UploadSuccessNoEval       = "upload event handled successfully, no eval required"
	UploadSuccess             = "upload event handled successfully"
	DeleteSuccess             = "delete event handled successfully"
	FlushedFullBuffer         = "flushing full eval event buffer"
	FlushedTimeoutBuffer      = "flushing eval event buffer after timeout"
	ErrorUnmarshalMetadata    = "unable to unmarshall platform metadata value"
	ErrorStatus               = "error"
	ProcessingStatus          = "processing"
	ReceivedStatus            = "received"
	SuccessStatus             = "success"
	RhuiPathPart              = "/rhui/"
	RepoPathPattern           = "(/content/.*)"
	RepoBasearchPlaceholder   = "$basearch"
	RepoReleaseverPlaceholder = "$releasever"
	TemplateRepoPattern       = `^https://(cert\.console|packages)\.[[:alnum:].-]+` +
		`/api/pulp-content/(cs-)?[[:xdigit:]]+/templates/`
)

var (
	ErrNoPackages        = errors.New("skipping profile with no packages")
	ErrReporter          = errors.New("skipping excluded reporter")
	ErrHostType          = errors.New("skipping excluded host type")
	ErrBadPackages       = errors.New("skipping profile with malformed packages")
	ErrNoAccountProvided = errors.New("no account provided in host message")
	ErrKafkaSend         = errors.New("unable to send evaluation message")
	ErrProcessUpload     = errors.New("unable to process upload")
)

var (
	repoPathRegex    = regexp.MustCompile(RepoPathPattern)
	templateRepoPath = regexp.MustCompile(TemplateRepoPattern)
	httpClient       *api.Client
	candlepinClient  = candlepin.CreateCandlepinClient()
	metricByErr      = map[error]string{
		ErrNoPackages:        ReceivedWarnNoPackages,
		ErrReporter:          ReceivedWarnExcludedReporter,
		ErrHostType:          ReceivedWarnExcludedHostType,
		ErrBadPackages:       ReceivedWarnBadPackages,
		ErrNoAccountProvided: ReceivedErrorIdentity,
		ErrProcessUpload:     ReceivedErrorProcessing,
	}
)

type Host struct {
	ID                    uuid.UUID                              `json:"id,omitempty"`
	SubscriptionManagerID *uuid.UUID                             `json:"subscription_manager_id,omitempty"`
	DisplayName           *string                                `json:"display_name,omitempty"`
	OrgID                 *string                                `json:"org_id,omitempty"`
	StaleTimestamp        *types.Rfc3339Timestamp                `json:"stale_timestamp,omitempty"`
	StaleWarningTimestamp *types.Rfc3339Timestamp                `json:"stale_warning_timestamp,omitempty"`
	CulledTimestamp       *types.Rfc3339Timestamp                `json:"culled_timestamp,omitempty"`
	Reporter              string                                 `json:"reporter,omitempty"`
	SystemProfile         inventory.SystemProfile                `json:"system_profile,omitempty"`
	PerReporterStaleness  map[string]inventory.ReporterStaleness `json:"per_reporter_staleness,omitempty"`
	Groups                []inventory.Group                      `json:"groups,omitempty"`
	Tags                  json.RawMessage                        `json:"tags,omitempty"`
	ParsedYumUpdates      *YumUpdates                            `json:"-"`
	Created               time.Time                              `json:"created"`
}

type HostMetadata struct {
	RequestID string `json:"request_id"`
}

type HostEvent struct {
	Type             string               `json:"type"`
	PlatformMetadata HostPlatformMetadata `json:"platform_metadata"`
	Host             Host                 `json:"host"`
	Metadata         HostMetadata         `json:"metadata"`
}

type HostPlatformMetadata struct {
	CustomMetadata HostCustomMetadata `json:"custom_metadata,omitempty"`
}
type HostCustomMetadata struct {
	YumUpdates      json.RawMessage `json:"yum_updates,omitempty"`
	YumUpdatesS3URL *string         `json:"yum_updates_s3url,omitempty"`
}

type YumUpdates struct {
	RawParsed     json.RawMessage
	BuiltPkgcache bool
}

// GetRawParsed returns prepared parsed raw yumupdates
func (y *YumUpdates) GetRawParsed() json.RawMessage {
	if y == nil {
		return nil
	}
	return y.RawParsed
}

// GetBuiltPkgcache returns boolean for build_pkgcache from yum_updates
func (y *YumUpdates) GetBuiltPkgcache() bool {
	if y == nil {
		return false
	}
	return y.BuiltPkgcache
}

func HandleUpload(ctx context.Context, event HostEvent) error {
	tStart := time.Now()
	defer utils.ObserveSecondsSince(tStart, messageHandlingDuration.WithLabelValues(EventUpload))

	httpClient = &api.Client{
		HTTPClient: &http.Client{},
		Debug:      useTraceLevel,
	}
	updateReporterCounter(event.Host.Reporter)

	ptEvent := mqueue.PayloadTrackerEvent{
		OrgID:       event.Host.OrgID,
		RequestID:   &event.Metadata.RequestID,
		InventoryID: event.Host.ID,
		Status:      ReceivedStatus,
	}

	if err := validateHost(&event.Host); err != nil {
		return handleListenerErrors(err, &event, &ptEvent, tStart, ReceivedStatus)
	}

	sendPayloadStatus(ptWriter, ptEvent, "", "Received by listener")
	yumUpdates, err := getYumUpdates(ctx, event, httpClient)
	if err != nil {
		// don't fail, use vmaas evaluation
		utils.LogError("err", err, "Could not get yum updates")
	}

	sys, err := processUpload(ctx, &event.Host, yumUpdates)
	if err != nil {
		return handleListenerErrors(stdErrors.Join(ErrProcessUpload, err), &event, &ptEvent, tStart, ErrorStatus)
	}
	// Deleted system, return nil
	if sys == nil {
		logAndObserve(DeleteSuccess, ReceivedDeleted, &event, &ptEvent, tStart, SuccessStatus, true)
		return nil
	}

	if sys.Inventory.UnchangedSince != nil && sys.Patch.LastEvaluation != nil {
		if sys.Inventory.UnchangedSince.Before(*sys.Patch.LastEvaluation) {
			telemetry.RecordIngestionCompletion(ctx, event.Host.GetOrgID(), event.Metadata.RequestID,
				event.Host.ID.String(), "unchanged")
			logAndObserve(UploadSuccessNoEval, ReceivedSuccessNoEval, &event, &ptEvent, tStart, SuccessStatus, true)
			return nil
		}
	}

	ptEvent.StatusMsg = ProcessingStatus
	if event.Type == "created" {
		createdEventsBuffer.bufferEvalEvents(sys.GetInventoryID(), sys.Inventory.RhAccountID, &ptEvent, ctx)
	} else {
		updatedEventsBuffer.bufferEvalEvents(sys.GetInventoryID(), sys.Inventory.RhAccountID, &ptEvent, ctx)
	}
	logAndObserve(UploadSuccess, ReceivedSuccess, &event, &ptEvent, tStart, SuccessStatus, false)
	return nil
}

func handleListenerErrors(err error, event *HostEvent, ptEvent *mqueue.PayloadTrackerEvent,
	tStart time.Time, status string) error {
	if err != nil {
		if errors.Is(err, base.ErrFatal) {
			// fatal error which should restart the pod
			utils.LogError("inventoryID", event.Host.ID, "err", err)
		} else {
			utils.LogWarn("inventoryID", event.Host.ID, "reporter", event.Host.Reporter,
				"hostType", event.Host.SystemProfile.HostType, "err", err)
		}
	}
	metric, ok := metricByErr[err]
	if !ok {
		metric = "internal-error"
	}
	logAndObserve(err.Error(), metric, event, ptEvent, tStart, status, true)

	return err
}

func logAndObserve(msg, metric string, event *HostEvent, ptEvent *mqueue.PayloadTrackerEvent,
	tStart time.Time, status string, withPayloadTracker bool) {
	eventMsgsReceivedCnt.WithLabelValues(EventUpload, metric).Inc()
	utils.LogInfo("inventoryID", event.Host.ID, msg)
	utils.ObserveSecondsSince(tStart, messagePartDuration.WithLabelValues(metric))
	if withPayloadTracker {
		sendPayloadStatus(ptWriter, *ptEvent, status, metric)
	}
}

func validateHost(host *Host) error {
	if _, ok := allowedReporters[host.Reporter]; !ok {
		return ErrReporter
	}
	if host.OrgID == nil || *host.OrgID == "" {
		return ErrNoAccountProvided
	}

	if _, ok := excludedHostTypes[host.SystemProfile.HostType]; ok {
		return ErrHostType
	}

	installedPackages := host.SystemProfile.GetInstalledPackages()
	if len(installedPackages) == 0 {
		return ErrNoPackages
	}
	if err := checkPackagesEpoch(installedPackages); err != nil {
		err = stdErrors.Join(ErrBadPackages, err)
		return err
	}
	return nil
}

func checkPackagesEpoch(packages []string) error {
	if len(packages) > 0 {
		// parse first package from list and skip upload if pkg is malformed, e.g. without epoch
		if _, err := utils.ParseNevra(packages[0]); err != nil {
			return err
		}
	}
	return nil
}

func sendPayloadStatus(w mqueue.Writer, event mqueue.PayloadTrackerEvent, status string, statusMsg string) {
	defer utils.ObserveSecondsSince(time.Now(), messagePartDuration.WithLabelValues("payload-tracker-status"))
	if status != "" {
		event.Status = status
	}
	if statusMsg != "" {
		event.StatusMsg = statusMsg
	}
	if err := mqueue.SendMessages(base.Context, w, &event); err != nil {
		utils.LogWarn("err", err, WarnPayloadTracker)
	}
}

func updateReporterCounter(reporter string) {
	if _, ok := validReporters[reporter]; ok {
		receivedFromReporter.WithLabelValues(reporter).Inc()
	} else {
		receivedFromReporter.WithLabelValues("unknown").Inc()
		utils.LogWarn("reporter", reporter, "unknown reporter")
	}
}

func hostTemplate(tx *gorm.DB, accountID int, host *Host) *int64 {
	var templateID *int64

	if hasTemplateRepo(&host.SystemProfile) {
		if host.SubscriptionManagerID == nil {
			utils.LogWarn("inventoryID", host.ID, "Unable to assign templates: missing subscription_manager_id")
			return templateID
		}

		// check system's env in candlepin
		resp, err := callCandlepinEnvironment(base.Context, host.SubscriptionManagerID.String())
		if err != nil {
			utils.LogWarn("inventoryID", host.ID, "err", errors.Wrap(err, "Unable to assign templates"))
		}

		// get template from candlepin
		if resp != nil {
			envs := make([]string, len(resp.Environments))
			for i, env := range resp.Environments {
				envs[i] = env.ID
			}
			templateID, err = getTemplate(tx, accountID, envs)
			if err != nil {
				utils.LogWarn("inventoryID", host.ID, "err", errors.Wrap(err, "Unable to assign templates"))
			}
		}
	}
	return templateID
}

// nolint: funlen
// Stores or updates base system profile, returning inventory + patch aggregate.
// templateID must be resolved before SELECT ... FOR UPDATE on system_inventory.
func updateSystemPlatform(tx *gorm.DB, accountID int, host *Host,
	yumUpdates *YumUpdates, updatesReq *vmaas.UpdatesV3Request, templateID *int64) (*models.SystemPlatformV2,
	mqueue.AdvisoryUpdateEvents, error) {
	defer utils.ObserveSecondsSince(time.Now(), messagePartDuration.WithLabelValues("update-system-platform"))
	// NOTE: if we add a map to vmaas.UpdatesV3Request in the future, we need to use
	//  	 `encoder.Encode(updatesReq, encoder.SortMapKeys)` to compute the hash correctly
	updatesReqJSON, err := sonic.Marshal(updatesReq)
	if err != nil {
		return nil, nil, errors.Wrap(err, "Serializing vmaas request")
	}
	inventoryID := host.ID
	hash := sha256.Sum256(updatesReqJSON)
	jsonChecksum := hex.EncodeToString(hash[:])
	hash = sha256.Sum256(yumUpdates.GetRawParsed())
	yumChecksum := hex.EncodeToString(hash[:])

	var colsToUpdate = []string{
		"display_name",
		"last_upload",
		"stale_timestamp",
		"stale_warning_timestamp",
		"culled_timestamp",
		"satellite_managed",
		"built_pkgcache",
		"arch",
		"bootc",
		"tags",
		"workspace_id",
		"workspace_name",
		"os_name",
		"os_major",
		"os_minor",
		"rhsm_version",
		"subscription_manager_id",
		"owner_id",
		"sap_workload",
		"sap_workload_sids",
		"ansible_workload",
		"ansible_workload_controller_version",
		"mssql_workload",
		"mssql_workload_version",
		"crowdstrike_workload",
		"ibm_db2_workload",
		"intersystems_workload",
		"oracle_db_workload",
		"rhel_ai_workload",
		"satellite_workload",
	}

	displayName := inventoryID.String()
	if host.DisplayName != nil && strings.TrimSpace(*host.DisplayName) != "" {
		displayName = *host.DisplayName
	}

	isBootc := len(host.SystemProfile.BootcStatus.Booted.Image) > 0

	updatesReqJSONString := string(updatesReqJSON)
	workspaceID, workspaceName, err := hostWorkspace(host)
	if err != nil {
		return nil, nil, err
	}
	systemPlatform := &models.SystemPlatformV2{
		Inventory: models.SystemInventory{
			InventoryID:                      inventoryID,
			RhAccountID:                      accountID,
			DisplayName:                      displayName,
			Created:                          host.Created,
			Tags:                             utils.MarshalNilToJSONB(host.Tags),
			WorkspaceID:                      workspaceID,
			WorkspaceName:                    workspaceName,
			VmaasJSON:                        utils.EmptyToNil(&updatesReqJSONString),
			JSONChecksum:                     utils.EmptyToNil(&jsonChecksum),
			LastUpload:                       host.GetLastUpload(),
			StaleTimestamp:                   host.StaleTimestamp.Time(),
			StaleWarningTimestamp:            host.StaleWarningTimestamp.Time(),
			CulledTimestamp:                  host.CulledTimestamp.Time(),
			ReporterID:                       getReporterID(host.Reporter),
			YumUpdates:                       yumUpdates.GetRawParsed(),
			YumChecksum:                      utils.EmptyToNil(&yumChecksum),
			SatelliteManaged:                 host.SystemProfile.SatelliteManaged,
			BuiltPkgcache:                    yumUpdates.GetBuiltPkgcache(),
			Arch:                             host.SystemProfile.Arch,
			Bootc:                            isBootc,
			OSName:                           utils.EmptyToNil(&host.SystemProfile.OperatingSystem.Name),
			OSMajor:                          &host.SystemProfile.OperatingSystem.Major,
			OSMinor:                          &host.SystemProfile.OperatingSystem.Minor,
			RhsmVersion:                      utils.EmptyToNil(&host.SystemProfile.Rhsm.Version),
			SubscriptionManagerID:            host.SubscriptionManagerID,
			OwnerID:                          host.SystemProfile.OwnerID,
			SapWorkload:                      host.SystemProfile.Workloads.Sap.SapSystem,
			SapWorkloadSIDs:                  pq.StringArray(host.SystemProfile.Workloads.Sap.Sids),
			AnsibleWorkload:                  host.SystemProfile.Workloads.Ansible.ControllerVersion != "",
			AnsibleWorkloadControllerVersion: utils.EmptyToNil(&host.SystemProfile.Workloads.Ansible.ControllerVersion), // nolint:lll
			MssqlWorkload:                    host.SystemProfile.Workloads.Mssql.Version != "",
			MssqlWorkloadVersion:             utils.EmptyToNil(&host.SystemProfile.Workloads.Mssql.Version),
			CrowdstrikeWorkload:              host.SystemProfile.Workloads.Crowdstrike.FalconAID != "",
			IbmDb2Workload:                   host.SystemProfile.Workloads.IbmDb2.IsRunning,
			IntersystemsWorkload:             host.SystemProfile.Workloads.Intersystems.IsIntersystems,
			OracleDbWorkload:                 host.SystemProfile.Workloads.OracleDb.IsRunning,
			RhelAiWorkload:                   host.SystemProfile.Workloads.RhelAi.Variant != "",
			SatelliteWorkload:                host.SystemProfile.Workloads.Satellite.Type != "",
		},
		Patch: models.SystemPatch{
			RhAccountID: accountID,
			TemplateID:  templateID,
		},
	}

	type priorInventory struct {
		ID           int64
		JSONChecksum string
		YumChecksum  string
		WorkspaceID  uuid.UUID
	}
	var prior priorInventory
	// Lock the system_inventory row and read prior checksums and workspace.
	err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Model(&models.SystemInventory{}).
		Where("rh_account_id = ? AND inventory_id = ?", accountID, inventoryID).
		Select("id, json_checksum, yum_checksum, workspace_id").
		First(&prior).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, base.WrapFatalDBError(err, "locking system_inventory")
	}
	rowExists := err == nil

	shouldUpdateRepos := false
	var addedRepos, addedSysRepos, deletedSysRepos int64

	// Skip updating vmaas_json if the checksum haven't changed. Should reduce TOAST trashing
	if prior.JSONChecksum != jsonChecksum {
		colsToUpdate = append(colsToUpdate, "vmaas_json", "json_checksum", "reporter_id")
		shouldUpdateRepos = true
	}

	// Skip updating yum_updates if the checksum haven't changed.
	if prior.YumChecksum != yumChecksum {
		colsToUpdate = append(colsToUpdate, "yum_updates", "yum_checksum")
	}

	if err := storeOrUpdateSysPlatform(tx, systemPlatform, colsToUpdate); err != nil {
		return nil, nil, errors.Wrap(err, "Unable to save or update system in database")
	}

	if shouldUpdateRepos {
		// We also don't need to update repos if vmaas_json haven't changed
		addedRepos, addedSysRepos, deletedSysRepos, err = updateRepos(tx, host.SystemProfile, accountID,
			systemPlatform.Inventory.ID, updatesReq.RepositoryList)
		if err != nil {
			utils.LogError("repository_list", updatesReq.RepositoryList, "inventoryID", inventoryID,
				"repos failed to insert")
			return nil, nil, errors.Wrap(err, "unable to update system repos")
		}
	}

	utils.LogInfo("inventoryID", inventoryID, "packages", len(updatesReq.PackageList), "repos",
		len(updatesReq.RepositoryList), "modules", len(updatesReq.GetModulesList()),
		"addedRepos", addedRepos, "addedSysRepos", addedSysRepos, "deletedSysRepos", deletedSysRepos,
		"System created or updated successfully")
	events, err := workspaceMoveEvents(tx, accountID, prior.ID, prior.WorkspaceID, workspaceID, rowExists)
	if err != nil {
		return nil, nil, err
	}
	return systemPlatform, events, nil
}

func workspaceMoveEvents(tx *gorm.DB, accountID int, systemID int64, oldWorkspace, newWorkspace uuid.UUID,
	rowExists bool) (mqueue.AdvisoryUpdateEvents, error) {
	if !rowExists || oldWorkspace == newWorkspace {
		return nil, nil
	}
	var advisoryIDs []int64
	err := tx.Model(&models.SystemAdvisories{}).
		Where("rh_account_id = ? AND system_id = ?", accountID, systemID).
		Order("advisory_id").
		Pluck("advisory_id", &advisoryIDs).Error
	if err != nil {
		return nil, base.WrapFatalDBError(err, "loading system advisories for workspace move")
	}
	if len(advisoryIDs) == 0 {
		return nil, nil
	}
	// Use the database server time to ensure consistency across pods
	dbNow, err := database.Now(tx)
	if err != nil {
		return nil, base.WrapFatalDBError(err, "reading database time")
	}
	now := types.Rfc3339TimestampWithZ(dbNow)
	return mqueue.AdvisoryUpdateEvents{
		{
			RhAccountID: accountID,
			WorkspaceID: oldWorkspace,
			AdvisoryIDs: advisoryIDs,
			ProducedAt:  now,
		},
		{
			RhAccountID: accountID,
			WorkspaceID: newWorkspace,
			AdvisoryIDs: advisoryIDs,
			ProducedAt:  now,
		},
	}, nil
}

// nolint: funlen
func storeOrUpdateSysPlatform(
	tx *gorm.DB,
	system *models.SystemPlatformV2,
	colsToUpdate []string,
) error {
	// Resolve system_inventory.id by account + inventory UUID
	var existingID int64
	if err := tx.Model(&models.SystemInventory{}).
		Where("rh_account_id = ? AND inventory_id = ?", system.Inventory.RhAccountID, system.Inventory.InventoryID).
		Select("id").
		Scan(&existingID).Error; err != nil {
		utils.LogWarn("err", err, "couldn't find system for update")
	}
	system.Inventory.ID = existingID

	// RETURNING from system_inventory upsert (id, unchanged_since, …)
	txi := tx.Clauses(clause.Returning{
		Columns: []clause.Column{
			{Name: "id"}, {Name: "inventory_id"}, {Name: "rh_account_id"},
			{Name: "unchanged_since"},
		},
	})

	err := database.OnConflictUpdateMulti(txi, []string{"rh_account_id", "inventory_id"}, colsToUpdate...).
		Create(&system.Inventory).Error
	if err != nil {
		return base.WrapFatalDBError(err, "unable to insert to system_inventory")
	}

	// RETURNING refreshed id / keys / unchanged_since on system.Inventory.
	system.Patch.RhAccountID = system.Inventory.RhAccountID

	return upsertSystemPatch(tx, system)
}

func upsertSystemPatch(tx *gorm.DB, system *models.SystemPlatformV2) error {
	tx = tx.Clauses(clause.Returning{Columns: []clause.Column{{Name: "last_evaluation"}}})

	patchRecord := models.SystemPatch{
		SystemID:    system.Inventory.ID,
		RhAccountID: system.Inventory.RhAccountID,
		TemplateID:  system.Patch.TemplateID,
	}

	var patchColsToUpdate = []string{}
	if system.Patch.TemplateID != nil {
		patchColsToUpdate = append(patchColsToUpdate, "template_id")
	}

	// !existuje, *           => create
	//  existuje, templateID  => update templateID
	//  existuje, !templateID => nothing, we need to load last_evaluation

	patchResult := database.OnConflictUpdateMulti(tx, []string{"rh_account_id", "system_id"}, patchColsToUpdate...).
		Create(&patchRecord)
	if patchResult.Error != nil {
		return base.WrapFatalDBError(patchResult.Error, "unable to insert to system_patch")
	}
	if patchResult.RowsAffected == 0 {
		err := tx.Model(&models.SystemPatch{}).
			Select("last_evaluation").
			Where("system_id = ? AND rh_account_id = ?", patchRecord.SystemID, patchRecord.RhAccountID).
			First(&patchRecord).Error
		if err != nil {
			return base.WrapFatalDBError(err, "unable to load system_patch last_evaluation")
		}
	}

	system.Patch.SystemID = patchRecord.SystemID
	system.Patch.LastEvaluation = patchRecord.LastEvaluation
	return nil
}

func getReporterID(reporter string) *int {
	if id, ok := validReporters[reporter]; ok {
		return &id
	}
	utils.LogWarn("reporter", reporter, "no reporter id found, returning nil")
	return nil
}

// EPEL uses the `epel` repo identifier on both rhel 7 and rhel 8. We create our own mapping to
// `epel-7` and `epel-8`
func fixEpelRepos(sys *inventory.SystemProfile, repos []string) []string {
	if sys == nil || sys.OperatingSystem.Major == 0 {
		return repos
	}

	for i, r := range repos {
		if r == "epel" {
			repos[i] = fmt.Sprintf("%s-%d", r, sys.OperatingSystem.Major)
		} else if strings.HasPrefix(r, fmt.Sprintf("EPEL_%d", sys.OperatingSystem.Major)) {
			repos[i] = fmt.Sprintf("epel-%d", sys.OperatingSystem.Major)
		}
	}
	return repos
}

func updateRepos(tx *gorm.DB, profile inventory.SystemProfile, rhAccountID int,
	systemID int64, repos []string) (addedRepos int64, addedSysRepos int64, deletedSysRepos int64, err error) {
	tStart := time.Now()
	defer utils.ObserveSecondsSince(tStart, messagePartDuration.WithLabelValues("update-repos"))
	repos = fixEpelRepos(&profile, repos)
	repoIDs, addedRepos, err := ensureReposInDB(tx, repos)
	if err != nil {
		return 0, 0, 0, err
	}

	addedSysRepos, deletedSysRepos, err = updateSystemRepos(tx, rhAccountID, systemID, repoIDs)
	if err != nil {
		return 0, 0, 0, err
	}
	return addedRepos, addedSysRepos, deletedSysRepos, nil
}

func ensureReposInDB(tx *gorm.DB, repos []string) (repoIDs []int64, added int64, err error) {
	if len(repos) == 0 {
		return repoIDs, 0, nil
	}
	repoIDs = make([]int64, 0, len(repos))

	var existingRepos models.RepoSlice
	err = tx.Model(&models.Repo{}).Where("name IN (?)", repos).Find(&existingRepos).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, 0, errors.Wrapf(err, "couldn't find repos: %s", repos)
		}
		return nil, 0, base.WrapFatalDBError(err, "unable to load repos")
	}

	inDBIDs := make(map[string]int64)
	for _, er := range existingRepos {
		inDBIDs[er.Name] = er.ID
	}

	toStore := make(models.RepoSlice, 0, len(repos))
	for _, repo := range repos {
		if id, has := inDBIDs[repo]; has {
			repoIDs = append(repoIDs, id)
		} else {
			toStore = append(toStore, models.Repo{Name: repo})
		}
	}

	if len(toStore) > 0 {
		txOnConflict := tx.Clauses(clause.OnConflict{
			DoNothing: true,
		})
		err = txOnConflict.Create(&toStore).Error
		if err != nil {
			return nil, 0, base.WrapFatalDBError(err, "unable to update repos")
		}
		added = txOnConflict.RowsAffected
		for _, repo := range toStore {
			repoIDs = append(repoIDs, repo.ID)
		}
	}
	reposAddedCnt.Add(float64(added))

	return repoIDs, added, nil
}

func updateSystemRepos(tx *gorm.DB, rhAccountID int, systemID int64, repoIDs []int64) (
	nAdded int64, nDeleted int64, err error) {
	repoSystemObjs := make(models.SystemRepoSlice, len(repoIDs))
	for i, repoID := range repoIDs {
		repoSystemObjs[i] = models.SystemRepo{RhAccountID: int64(rhAccountID), SystemID: systemID, RepoID: repoID}
	}

	txOnConflict := tx.Clauses(clause.OnConflict{
		DoNothing: true,
	})
	err = database.BulkInsert(txOnConflict, repoSystemObjs, database.WithReturning("RETURNING repo_id"))
	if err != nil {
		return 0, 0, base.WrapFatalDBError(err, "unable to update system repos")
	}
	nAdded = txOnConflict.RowsAffected

	nDeleted, err = deleteOtherSystemRepos(tx, rhAccountID, systemID, repoIDs)
	if err != nil {
		return nAdded, 0, base.WrapFatalDBError(err, "unable to delete out-of-date system repos")
	}

	return nAdded, nDeleted, nil
}

func deleteOtherSystemRepos(tx *gorm.DB, rhAccountID int, systemID int64, repoIDs []int64) (nDeleted int64, err error) {
	type result struct{ DeletedCount int64 }
	var res result
	if len(repoIDs) > 0 {
		err = tx.Raw("WITH deleted AS "+ // to count deleted items
			"(DELETE FROM system_repo WHERE rh_account_id = ? AND system_id = ? AND repo_id NOT IN (?) RETURNING repo_id) "+
			"SELECT count(*) AS deleted_count FROM deleted", rhAccountID, systemID, repoIDs).Scan(&res).Error
	} else {
		err = tx.Raw("WITH deleted AS "+
			"(DELETE FROM system_repo WHERE rh_account_id = ? AND system_id = ? RETURNING repo_id) "+
			"SELECT count(*) AS deleted_count FROM deleted", rhAccountID, systemID).Scan(&res).Error
	}
	if err != nil {
		return 0, err
	}
	return res.DeletedCount, nil
}

// get rhui repository path form `system_profile.yum_repos.mirrorlist` or `system_profile.yum_repos.base_url`
func getRepoPath(systemProfile *inventory.SystemProfile, repo *inventory.YumRepo) (string, error) {
	var repoPath string
	if systemProfile == nil || repo == nil {
		return repoPath, nil
	}
	if len(repo.Mirrorlist) == 0 && len(repo.BaseURL) == 0 {
		return repoPath, nil
	}

	repoURL := repo.Mirrorlist
	if len(repoURL) == 0 {
		repoURL = repo.BaseURL
	}

	url, err := url.Parse(repoURL)
	if err != nil {
		return repoPath, errors.Wrap(err, "couldn't parse repo mirrorlist or base_url")
	}

	foundRepoPath := repoPathRegex.FindString(url.Path)
	if strings.Contains(foundRepoPath, RhuiPathPart) {
		repoPath = foundRepoPath
		if systemProfile.Arch != nil {
			repoPath = strings.ReplaceAll(repoPath, RepoBasearchPlaceholder, *systemProfile.Arch)
		}
		if systemProfile.Releasever != nil {
			repoPath = strings.ReplaceAll(repoPath, RepoReleaseverPlaceholder, *systemProfile.Releasever)
		}
		return repoPath, nil
	}
	return repoPath, nil
}

func hasTemplateRepo(systemProfile *inventory.SystemProfile) bool {
	yumRepos := systemProfile.GetYumRepos()
	for _, r := range yumRepos {
		if r.Enabled && templateRepoPath.MatchString(r.BaseURL) {
			return true
		}
	}
	return false
}

func processRepos(systemProfile *inventory.SystemProfile) ([]string, []string) {
	yumRepos := systemProfile.GetYumRepos()
	seen := make(map[string]bool, len(yumRepos))
	repos := make([]string, 0, len(yumRepos))
	repoPaths := make([]string, 0, len(yumRepos))
	for _, r := range yumRepos {
		rID := r.ID
		if seen[rID] {
			// remove duplicate repos
			continue
		}
		seen[rID] = true
		if len(strings.TrimSpace(rID)) == 0 {
			utils.LogWarn("repo", rID, "removed repo with invalid name")
			continue
		}

		if r.Enabled {
			repos = append(repos, rID)
			repoPath, err := getRepoPath(systemProfile, &r)
			if err != nil {
				utils.LogWarn("repo", rID, "mirrorlist", r.Mirrorlist, "base_url", r.BaseURL, "invalid repository_path")
			}
			if len(repoPath) > 0 {
				repoPaths = append(repoPaths, repoPath)
			}
		}
	}
	fixEpelRepos(systemProfile, repos)
	return repos, repoPaths
}

func processModules(systemProfile *inventory.SystemProfile) *[]vmaas.UpdatesV3RequestModulesList {
	var modules []vmaas.UpdatesV3RequestModulesList
	if count := len(systemProfile.GetDnfModules()); count > 0 {
		modules = make([]vmaas.UpdatesV3RequestModulesList, count)
		for i, m := range systemProfile.GetDnfModules() {
			modules[i] = vmaas.UpdatesV3RequestModulesList{
				ModuleName:   m.Name,
				ModuleStream: m.Stream,
			}
		}
	}
	return &modules
}

// We have received new upload, update stored host data, and re-evaluate the host against VMaaS
func processUpload(ctx context.Context, host *Host, yumUpdates *YumUpdates) (*models.SystemPlatformV2, error) {
	tStart := time.Now()
	defer utils.ObserveSecondsSince(tStart, messagePartDuration.WithLabelValues("upload-processing"))
	// Ensure we have account stored
	accountID, err := middlewares.GetOrCreateAccount(ctx, host.GetOrgID())
	if err != nil {
		return nil, errors.Wrap(err, "saving account into the database")
	}

	systemProfile := host.SystemProfile
	repos, repoPaths := processRepos(&systemProfile)
	// Prepare VMaaS request
	updatesReq := vmaas.UpdatesV3Request{
		PackageList:     systemProfile.GetInstalledPackages(),
		RepositoryList:  repos,
		RepositoryPaths: repoPaths,
		ModulesList:     processModules(&systemProfile),
		Basearch:        systemProfile.Arch,
		SecurityOnly:    utils.PtrBool(false),
		LatestOnly:      utils.PtrBool(true),
	}

	// use rhsm version if set
	releasever := systemProfile.Rhsm.Version
	if releasever == "" && systemProfile.Releasever != nil {
		releasever = *systemProfile.Releasever
	}
	if len(releasever) > 0 {
		updatesReq.SetReleasever(releasever)
	}

	tx := database.DB(ctx).Begin()
	defer tx.Rollback()

	// Skip Candlepin for recently deleted systems; re-check after the HTTP
	// wait so a delete that lands during template resolution is still dropped.
	if skip, err := skipRecentlyDeleted(tx, host.ID); err != nil || skip {
		return nil, err
	}

	if _, _, err := hostWorkspace(host); err != nil {
		return nil, err
	}

	// Resolve template via Candlepin before SELECT ... FOR UPDATE in
	// updateSystemPlatform so HTTP retries do not hold a row lock.
	templateID := hostTemplate(tx, accountID, host)

	if skip, err := skipRecentlyDeleted(tx, host.ID); err != nil || skip {
		return nil, err
	}
	sys, events, err := updateSystemPlatform(tx, accountID, host, yumUpdates, &updatesReq, templateID)
	if err != nil {
		return nil, errors.Wrap(err, "saving system into the database")
	}
	err = tx.Commit().Error
	if err != nil {
		return nil, base.WrapFatalDBError(err, "committing changes")
	}
	if err := publishWorkspaceAdvisoryUpdates(events); err != nil {
		utils.LogError("inventoryID", host.ID, "err", err, "failed to publish workspace advisory updates")
	}
	return sys, nil
}

func publishWorkspaceAdvisoryUpdates(events mqueue.AdvisoryUpdateEvents) error {
	if len(events) == 0 || advisoryUpdateWriter == nil {
		return nil
	}
	if err := mqueue.SendMessages(base.Context, advisoryUpdateWriter, &events); err != nil {
		return errors.Wrap(err, "writing workspace advisory updates")
	}
	return nil
}

func hostWorkspace(host *Host) (uuid.UUID, *string, error) {
	l := len(host.Groups)
	if l == 0 {
		utils.LogError("inventoryID", host.ID, "workspace UUID missing for system")
		return uuid.Nil, nil, errors.New("workspace UUID missing for system")
	}
	workspace := host.Groups[0]
	workspaceID, err := uuid.Parse(workspace.ID)
	if err != nil {
		utils.LogError("workspaceID", workspace.ID, "invalid workspace UUID")
		return uuid.Nil, nil, errors.New("received invalid workspace UUID")
	}
	var workspaceName *string
	if workspace.Name != "" {
		workspaceName = &workspace.Name
	}
	if l != 1 {
		utils.LogWarn(
			"host_id", host.ID, "org_id", host.OrgID, "workspaces", host.Groups,
			"received a host with multiple workspaces",
		)
	}
	return workspaceID, workspaceName, nil
}

func skipRecentlyDeleted(tx *gorm.DB, inventoryID uuid.UUID) (bool, error) {
	var deleted models.DeletedSystem
	if err := tx.Find(&deleted, "inventory_id = ?", inventoryID).Error; err != nil &&
		!errors.Is(err, gorm.ErrRecordNotFound) {
		return false, base.WrapFatalDBError(err, "checking deleted systems")
	}
	if deleted.InventoryID != uuid.Nil && deleted.WhenDeleted.After(time.Now().Add(-deletionThreshold)) {
		utils.LogInfo("inventoryID", inventoryID, "Received recently deleted system")
		return true, nil
	}
	return false, nil
}

func getYumUpdates(ctx context.Context, event HostEvent, client *api.Client) (*YumUpdates, error) {
	var parsed vmaas.UpdatesV3Response
	res := &YumUpdates{}
	yumUpdates := event.PlatformMetadata.CustomMetadata.YumUpdates
	yumUpdatesURL := event.PlatformMetadata.CustomMetadata.YumUpdatesS3URL

	if yumUpdatesURL != nil && *yumUpdatesURL != "" {
		resp, err := client.Request(&ctx, http.MethodGet, *yumUpdatesURL, nil, &parsed)
		if resp != nil && resp.Body != nil {
			defer func() {
				if closeErr := resp.Body.Close(); closeErr != nil {
					utils.LogWarn("err", closeErr, "closing yum updates response body")
				}
			}()
		}
		if err != nil {
			return nil, errors.Wrap(err, "unable to get yum updates from S3")
		}
	}

	if (parsed == vmaas.UpdatesV3Response{}) {
		utils.LogDebug("yum_updates_s3url", yumUpdatesURL, "No yum updates on S3, getting legacy yum_updates field")
		if len(yumUpdates) > 0 { // yumUpdates are not empty
			err := sonic.Unmarshal(yumUpdates, &parsed)
			if err != nil {
				return nil, errors.Wrap(err, "unable to unmarshall yum updates")
			}
		}
	}

	updatesMap := parsed.GetUpdateList()
	if len(updatesMap) == 0 {
		// system does not have any yum updates
		res.RawParsed = yumUpdates
		res.BuiltPkgcache = parsed.GetBuildPkgcache()
		return res, nil
	}
	// we need to get all packages to show up-to-date packages
	installedPkgs := event.Host.SystemProfile.GetInstalledPackages()
	for _, pkg := range installedPkgs {
		if _, has := updatesMap[pkg]; !has {
			updatesMap[pkg] = &vmaas.UpdatesV3ResponseUpdateList{}
		}
	}
	parsed.UpdateList = &updatesMap
	utils.RemoveNonLatestPackages(&parsed)
	yumUpdates, err := encoder.Encode(parsed, encoder.SortMapKeys)
	if err != nil {
		return nil, errors.Wrap(err, "unable to marshall yum updates")
	}
	res.RawParsed = yumUpdates
	res.BuiltPkgcache = parsed.GetBuildPkgcache()

	utils.LogTrace("inventoryID", event.Host.ID, "yum_updates", string(res.GetRawParsed()))
	return res, nil
}

func (host *Host) GetOrgID() string {
	if host.OrgID == nil {
		return ""
	}
	return *host.OrgID
}

func (host *Host) GetLastUpload() *time.Time {
	var lastUpload *time.Time
	if host == nil {
		return lastUpload
	}

	for reporter, rs := range host.PerReporterStaleness {
		if allowedReporters[reporter] && (lastUpload == nil || lastUpload.Before(*rs.LastCheckIn.Time())) {
			lastUpload = rs.LastCheckIn.Time()
		}
	}
	return lastUpload
}
