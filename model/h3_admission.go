package model

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"gorm.io/gorm"
)

var ErrH3Capacity = errors.New("H3 account capacity exhausted")
var ErrH3AdmissionUnavailable = errors.New("H3 admission is unavailable")

const H3AccountLimit = 4
const H3Reserved = "reserved"
const H3Sending = "sending"

// H3ReceiptPending retains the original controller's bounded settlement lease
// after a provider identity is durable, separately from an ordinary poll error.
const H3ReceiptPending = "receipt_pending"
const H3Active = "active"
const H3Unknown = "unknown"
const H3Released = "released"

const H3MaterialRejectedCode = "h3_upstream_material_rejected"
const H3MaterialRejectedMessage = "Reference media aspect ratio must be between 0.4 and 2.5"
const H3MaterialDurationRejectedCode = "h3_upstream_material_duration_rejected"

// H3MaterialRejection contains only finite reviewed classifications, never
// arbitrary upstream prose. It is not itself proof of a particular submission.
type H3MaterialRejection struct {
	ProviderRequestID string
	Code              string
	Message           string
}

// H3CreateRejection is host-owned evidence of a complete response to the exact
// authenticated create POST. The only retained body is the finite, non-secret
// parameter refusal below; arbitrary supplier prose and receipts never qualify.
type H3CreateRejection struct {
	SchemaVersion     int    `json:"schema_version"`
	TaskID            string `json:"task_id"`
	RequestID         string `json:"request_id"`
	RouteDigest       string `json:"route_digest"`
	PluginVersion     string `json:"plugin_version"`
	PluginSourceHash  string `json:"plugin_source_hash"`
	PluginGeneration  uint64 `json:"plugin_generation"`
	URL               string `json:"url"`
	Method            string `json:"method"`
	HTTPStatus        int    `json:"http_status"`
	ProviderRequestID string `json:"provider_request_id"`
	Body              string `json:"body"`
	BodySHA256        string `json:"body_sha256"`
}

var h3ProviderRequestID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)

// H3MaterialRejectionBody deliberately accepts only the observed parameter
// refusal. Counting actual JSON members prevents duplicate keys from hiding a
// receipt or a contradictory error. Other HTTP 400 responses remain unknown.
func H3MaterialRejectionBody(body []byte) (string, bool) {
	rejection, accepted := ParseH3MaterialRejectionBody(body)
	return rejection.ProviderRequestID, accepted
}

func ParseH3MaterialRejectionBody(body []byte) (H3MaterialRejection, bool) {
	if len(body) == 0 || len(body) > 4096 || !utf8.Valid(body) {
		return H3MaterialRejection{}, false
	}
	var value map[string]any
	if common.Unmarshal(body, &value) != nil || len(value) != 3 || refusalMembers(string(body)) != 6 || value["type"] != "error" {
		return H3MaterialRejection{}, false
	}
	requestID, ok := value["request_id"].(string)
	if !ok || !h3ProviderRequestID.MatchString(requestID) {
		return H3MaterialRejection{}, false
	}
	errValue, ok := value["error"].(map[string]any)
	if !ok || len(errValue) != 3 || errValue["type"] != "bad_request_error" {
		return H3MaterialRejection{}, false
	}
	if errValue["http_code"] != "400" && errValue["http_code"] != float64(400) {
		return H3MaterialRejection{}, false
	}
	rejection := H3MaterialRejection{ProviderRequestID: requestID}
	switch errValue["message"] {
	case "media aspect ratio must be between 0.4 and 2.5 (2013)":
		rejection.Code, rejection.Message = H3MaterialRejectedCode, H3MaterialRejectedMessage
	case "media duration must be between 2 and 15 seconds (2013)":
		rejection.Code, rejection.Message = H3MaterialDurationRejectedCode, "Reference media duration must be between 2 and 15 seconds"
	case "media duration must be between 2 and 15.5 seconds (2013)":
		rejection.Code, rejection.Message = H3MaterialDurationRejectedCode, "Reference media duration must be between 2 and 15.5 seconds"
	default:
		return H3MaterialRejection{}, false
	}
	return rejection, true
}

// H3MaterialFailureCode projects only a task's original authenticated refusal.
// A nearby log line or a current channel can never supply this classification.
func H3MaterialFailureCode(task *Task) string {
	if validH3AccountCreateObservation(task) {
		return task.PrivateData.H3CreateObservation.RejectionCode
	}
	if task == nil || !validH3CreateRejection(task, task.PrivateData.H3CreateRejection) {
		return ""
	}
	rejection, _ := ParseH3MaterialRejectionBody([]byte(task.PrivateData.H3CreateRejection.Body))
	return rejection.Code
}

func validH3CreateRejection(task *Task, proof *H3CreateRejection) bool {
	if !IsH3Task(task) || proof == nil || proof.SchemaVersion != 1 || proof.HTTPStatus != 400 || proof.Method != "POST" ||
		!validH3ObservationURL(proof.URL) || task.PrivateData.UpstreamTaskID != "" ||
		task.PrivateData.ResultURL != "" || task.PrivateData.ResultDiscarded || !noCreatePayload(task.Data) || !noCreatePayload(task.PrivateData.PluginState) ||
		task.PrivateData.H3AdmissionID != task.TaskID || task.PrivateData.Execution == nil || task.PrivateData.Execution.TaskPlugin == nil {
		return false
	}
	providerID, accepted := H3MaterialRejectionBody([]byte(proof.Body))
	hash := sha256.Sum256([]byte(proof.Body))
	execution, plugin := task.PrivateData.Execution, task.PrivateData.Execution.TaskPlugin
	return accepted && providerID == proof.ProviderRequestID && proof.BodySHA256 == hex.EncodeToString(hash[:]) &&
		proof.TaskID == task.TaskID && proof.RequestID != "" && proof.RequestID == execution.RequestID &&
		proof.RouteDigest != "" && proof.RouteDigest == task.PrivateData.RouteDigest &&
		plugin.Key == "hailuo" && plugin.APIVersion == 1 && plugin.Generation > 0 && plugin.Generation == proof.PluginGeneration &&
		plugin.Version == proof.PluginVersion && len(plugin.SourceHash) == 64 && plugin.SourceHash == proof.PluginSourceHash &&
		task.PrivateData.Key != "" && !strings.Contains(proof.Body, task.PrivateData.Key) && task.PrivateData.H3IdentityDigest == h3CredentialDigest(task.PrivateData.Key)
}

// H3Account is an explicit administrator assertion of one upstream account.
// Different credentials alone do not establish independent provider accounts.
// Digests are private equality checks, never public identities or API output.
type H3Account struct {
	ConfigurationDigest string `gorm:"type:varchar(64)" json:"-"`
	ID                  string `gorm:"primaryKey;type:varchar(64)" json:"account_id"`
	ChannelID           int    `gorm:"uniqueIndex" json:"channel_id"`
	CredentialDigest    string `gorm:"type:varchar(64);uniqueIndex" json:"-"`
	Limit               int    `json:"limit"`
	Occupied            int    `json:"occupied"`
	Enabled             bool   `json:"enabled"`
	Reconciled          bool   `json:"reconciled"`
	UpdatedAt           int64  `json:"updated_at"`
}

// The send fence survives capacity expiry so original provider work remains
// queryable and cannot be resubmitted merely because its local slot expired.
type H3Admission struct {
	CapacityReleasedAt int64  `gorm:"not null;default:0" json:"-"`
	SendingAt          int64  `json:"-"`
	ID                 string `gorm:"primaryKey;type:varchar(191)" json:"-"`
	TaskDBID           int64  `gorm:"uniqueIndex" json:"-"`
	AccountID          string `gorm:"type:varchar(64);index" json:"-"`
	ChannelID          int    `gorm:"index" json:"-"`
	State              string `gorm:"type:varchar(20);index" json:"-"`
	BillingState       string `gorm:"type:varchar(24)" json:"-"`
	CreatedAt          int64  `json:"-"`
	UpdatedAt          int64  `json:"-"`
}

func MigrateH3Admission(db *gorm.DB) error {
	if err := db.AutoMigrate(&H3Account{}, &H3Admission{}); err != nil {
		return err
	}
	return MigrateMediaAdmission(db)
}

func h3CredentialDigest(key string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(key)))
	return hex.EncodeToString(sum[:])
}

// ProvisionH3Account is callable by a private deployment operator while the
// old H3 admission route is blocked. It never enables traffic. It is idempotent
// only for the same channel, credential and explicit account identity.
func ProvisionH3Account(ctx context.Context, accountID string, channelID int) error {
	if !regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`).MatchString(accountID) || channelID <= 0 {
		return ErrH3AdmissionUnavailable
	}
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var channel Channel
		if err := tx.First(&channel, channelID).Error; err != nil {
			return err
		}
		if channel.ChannelInfo.IsMultiKey || len(channel.GetKeys()) != 1 || strings.TrimSpace(channel.Key) == "" {
			return ErrH3AdmissionUnavailable
		}
		parsed, err := url.Parse(channel.GetBaseURL())
		if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return ErrH3AdmissionUnavailable
		}
		host := strings.ToLower(parsed.Hostname())
		if host != "metaso.cn" && host != "www.metaso.cn" && host != "api.metaso.cn" {
			return ErrH3AdmissionUnavailable
		}
		if channel.Type != constant.ChannelTypeMiniMax && !(channel.Type == constant.ChannelTypeTaskPlugin && channel.GetSetting().TaskPluginKey == "hailuo") {
			return ErrH3AdmissionUnavailable
		}
		desired := H3Account{ID: accountID, ChannelID: channelID, CredentialDigest: h3CredentialDigest(channel.Key), ConfigurationDigest: h3ConfigurationDigest(&channel), Limit: H3AccountLimit, UpdatedAt: time.Now().Unix()}
		var existing H3Account
		err = tx.Where("id = ? OR channel_id = ? OR credential_digest = ?", accountID, channelID, desired.CredentialDigest).First(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return tx.Create(&desired).Error
		}
		if err != nil {
			return err
		}
		if existing.ID != accountID || existing.ChannelID != channelID || existing.CredentialDigest != desired.CredentialDigest || existing.ConfigurationDigest != desired.ConfigurationDigest || existing.Limit != H3AccountLimit {
			return ErrH3AdmissionUnavailable
		}
		return nil
	})
}

// ReconcileH3Account imports all unresolved persisted rows, including UNKNOWN
// and inconsistent progress=100 rows. It never clips historical occupancy to
// four and never sends, charges, refunds, or clears an uncertain reservation.
// The caller must quiesce old hosts before this operation.
func ReconcileH3Account(ctx context.Context, accountID string) error {
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var account H3Account
		if err := lockForUpdate(tx).Where("id = ?", accountID).First(&account).Error; err != nil {
			return err
		}
		if account.Enabled {
			return ErrH3AdmissionUnavailable
		}
		// SQLite obtains a write lock before observing the task/admission set.
		if err := tx.Model(&H3Account{}).Where("id = ? AND enabled = ?", account.ID, false).Update("updated_at", time.Now().Unix()).Error; err != nil {
			return err
		}
		var channel Channel
		if err := tx.First(&channel, account.ChannelID).Error; err != nil {
			return err
		}
		if channel.ChannelInfo.IsMultiKey || h3CredentialDigest(channel.Key) != account.CredentialDigest || h3ConfigurationDigest(&channel) != account.ConfigurationDigest {
			return ErrH3AdmissionUnavailable
		}
		var cursor int64
		for {
			var tasks []Task
			if err := lockForUpdate(tx).Where("id > ? AND (status IS NULL OR status <> ? OR id IN (?))", cursor, TaskStatusSuccess, tx.Model(&H3Admission{}).Select("task_db_id").Where("account_id = ? AND state <> ?", account.ID, H3Released)).Order("id").Limit(500).Find(&tasks).Error; err != nil {
				return err
			}
			for _, task := range tasks {
				cursor = task.ID
				var existing H3Admission
				err := tx.Where("task_db_id = ?", task.ID).First(&existing).Error
				if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
				hasAdmission := err == nil
				if IsH3Task(&task) && !hasAdmission && strings.TrimSpace(task.PrivateData.Key) == "" {
					return ErrH3AdmissionUnavailable
				}
				sameCredential := strings.TrimSpace(task.PrivateData.Key) != "" && h3CredentialDigest(task.PrivateData.Key) == account.CredentialDigest
				if task.ChannelId != account.ChannelID && !sameCredential && (!hasAdmission || existing.AccountID != account.ID) {
					continue
				}
				if !IsH3Task(&task) {
					if hasAdmission && existing.AccountID == account.ID {
						return ErrH3AdmissionUnavailable
					}
					continue
				}
				// Validate identity before normalizing status or creating any ledger.
				// A current channel key is never evidence of a historical selection.
				if !sameCredential || task.PrivateData.MediaAdmissionID != "" {
					return ErrH3AdmissionUnavailable
				}
				if hasAdmission {
					expectedID := task.TaskID
					if expectedID == "" {
						expectedID = fmt.Sprintf("legacy-h3-%d", task.ID)
					}
					if existing.AccountID != account.ID || existing.ChannelID != task.ChannelId || task.PrivateData.H3AdmissionID != existing.ID || existing.ID != expectedID ||
						(task.PrivateData.H3IdentityDigest != "" && task.PrivateData.H3IdentityDigest != account.CredentialDigest) ||
						(task.PrivateData.H3IdentityDigest == "" && (existing.BillingState == "legacy" || existing.BillingState == "legacy_uncertain")) {
						return ErrH3AdmissionUnavailable
					}
				} else if task.PrivateData.H3AdmissionID != "" {
					return ErrH3AdmissionUnavailable
				}
				if task.Status == TaskStatusSuccess {
					if hasAdmission && existing.State != H3Released {
						return ErrH3AdmissionUnavailable
					}
					continue
				}
				if task.Status == TaskStatusFailure && !H3LocalFailureUncertain(&task) && !hasAdmission {
					continue
				}
				if task.Status == "" {
					task.Status = TaskStatusUnknown
				}
				if task.Status != TaskStatusFailure && task.Progress == "100%" {
					task.Progress, task.FinishTime = "0%", 0
				}
				if hasAdmission {
					if existing.State == H3Sending && task.PrivateData.UpstreamTaskID != "" {
						if err := tx.Model(&H3Admission{}).Where("id = ? AND state = ?", existing.ID, H3Sending).Updates(map[string]any{"state": H3Unknown, "updated_at": time.Now().Unix()}).Error; err != nil {
							return err
						}
					}
					if err := tx.Model(&Task{}).Where("id = ?", task.ID).Updates(map[string]any{"status": task.Status, "progress": task.Progress, "finish_time": task.FinishTime}).Error; err != nil {
						return err
					}
					continue
				}
				id := task.TaskID
				if id == "" {
					id = fmt.Sprintf("legacy-h3-%d", task.ID)
				}
				admission := H3Admission{ID: id, TaskDBID: task.ID, AccountID: account.ID, ChannelID: task.ChannelId, State: H3Unknown, BillingState: "legacy", CreatedAt: time.Now().Unix(), UpdatedAt: time.Now().Unix()}
				if task.Status == TaskStatusFailure {
					admission.BillingState = "legacy_uncertain"
					task.Status = TaskStatusUnknown
				}
				if task.Status == TaskStatusUnknown || task.Progress == "100%" {
					task.Progress, task.FinishTime = "0%", 0
				}
				if err := tx.Create(&admission).Error; err != nil {
					return err
				}
				task.PrivateData.H3AdmissionID = id
				task.PrivateData.H3IdentityDigest = account.CredentialDigest
				// No route snapshot is manufactured for historical work.
				if err := tx.Model(&Task{}).Where("id = ?", task.ID).Updates(map[string]any{"private_data": task.PrivateData, "status": task.Status, "progress": task.Progress, "finish_time": task.FinishTime}).Error; err != nil {
					return err
				}
			}
			if len(tasks) < 500 {
				break
			}
		}
		var occupied int64
		if err := tx.Model(&H3Admission{}).Where("account_id = ? AND state <> ? AND capacity_released_at = 0", account.ID, H3Released).Count(&occupied).Error; err != nil {
			return err
		}
		return tx.Model(&H3Account{}).Where("id = ?", account.ID).Updates(map[string]any{"occupied": occupied, "reconciled": true, "updated_at": time.Now().Unix()}).Error
	})
}

func SetH3AccountEnabled(ctx context.Context, accountID string, enabled bool) error {
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock the same stable row to serialize operational enable operations.
		var first H3Account
		if err := lockForUpdate(tx).Order("id").First(&first).Error; err != nil {
			return err
		}
		if err := tx.Model(&H3Account{}).Where("id = ?", first.ID).Update("updated_at", time.Now().Unix()).Error; err != nil {
			return err
		}
		var account H3Account
		if err := tx.Where("id = ?", accountID).First(&account).Error; err != nil {
			return err
		}
		if enabled {
			if !account.Reconciled || account.Limit != H3AccountLimit {
				return ErrH3AdmissionUnavailable
			}
			var count int64
			if err := tx.Model(&H3Account{}).Where("enabled = ? AND id <> ?", true, accountID).Count(&count).Error; err != nil {
				return err
			}
			if count >= 4 {
				return ErrH3AdmissionUnavailable
			}
			var channel Channel
			if err := tx.First(&channel, account.ChannelID).Error; err != nil {
				return err
			}
			if h3CredentialDigest(channel.Key) != account.CredentialDigest || h3ConfigurationDigest(&channel) != account.ConfigurationDigest {
				return ErrH3AdmissionUnavailable
			}
		}
		return tx.Model(&H3Account{}).Where("id = ?", accountID).Update("enabled", enabled).Error
	})
}

// ExportH3AccountChecks deliberately excludes credentials, digests, URLs and
// task payloads. It is suitable for a deployment receipt, not proof of health.
func ExportH3AccountChecks(ctx context.Context) ([]H3Account, error) {
	var rows []H3Account
	err := DB.WithContext(ctx).Select("id", "channel_id", "limit", "occupied", "enabled", "reconciled", "updated_at").Order("id").Limit(100).Find(&rows).Error
	return rows, err
}

// AcquireH3Admission uses the primary DB as the one authority across processes.
// The conditional increment and unique admission+task INSERT commit together.
func AcquireH3Admission(ctx context.Context, task *Task, selectedKey string) error {
	return acquireH3Admission(DB.WithContext(ctx), task, selectedKey)
}
func acquireH3Admission(db *gorm.DB, task *Task, selectedKey string) error {
	if task == nil || task.TaskID == "" || task.ChannelId <= 0 {
		return ErrH3AdmissionUnavailable
	}
	var account H3Account
	if err := db.Where("channel_id = ?", task.ChannelId).First(&account).Error; err != nil {
		return ErrH3AdmissionUnavailable
	}
	if !account.Enabled || !account.Reconciled || account.Limit != H3AccountLimit || account.CredentialDigest != h3CredentialDigest(selectedKey) {
		return ErrH3AdmissionUnavailable
	}
	return db.Transaction(func(tx *gorm.DB) error {
		// First transactional statement is the write. SQLite must not upgrade an
		// earlier shared read snapshot while another process already holds a write.
		policy, err := mediaPolicyForUpdate(tx)
		if err != nil {
			return err
		}
		limit := mediaEffectiveLimit(policy, "h3:"+account.ID, MediaVideo, H3AccountLimit)
		// Reconcile all channels sharing this selected credential before testing
		// capacity. Legacy generic work must count even when H3 is the first
		// endpoint used after an upgrade or a new channel was added.
		linkedPool, err := ensureMediaPool(tx, selectedKey, MediaVideo)
		if err != nil {
			return err
		}
		limit = min(limit, mediaEffectiveLimit(policy, linkedPool.ID, MediaVideo, linkedPool.KnownLimit))
		linkedOccupied := linkedPool.Occupied
		result := tx.Model(&H3Account{}).Where("id = ? AND enabled = ? AND reconciled = ? AND occupied < ?", account.ID, true, true, limit-linkedOccupied).Updates(map[string]any{"occupied": gorm.Expr("occupied + 1"), "updated_at": time.Now().Unix()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrH3Capacity
		}
		var current H3Account
		if err := tx.Where("id = ?", account.ID).First(&current).Error; err != nil {
			return err
		}
		if current.CredentialDigest != account.CredentialDigest || current.ConfigurationDigest != account.ConfigurationDigest {
			return ErrH3AdmissionUnavailable
		}
		var channel Channel
		if err := tx.First(&channel, account.ChannelID).Error; err != nil {
			return err
		}
		if channel.Status != common.ChannelStatusEnabled || channel.ChannelInfo.IsMultiKey || account.ConfigurationDigest != h3ConfigurationDigest(&channel) || account.CredentialDigest != h3CredentialDigest(channel.Key) {
			return ErrH3AdmissionUnavailable
		}
		routeDigest := MediaTaskRouteDigest(&channel, task.Platform)
		if routeDigest == "" || task.PrivateData.RouteDigest != "" && task.PrivateData.RouteDigest != routeDigest {
			return ErrH3AdmissionUnavailable
		}
		task.PrivateData.RouteDigest = routeDigest
		task.PrivateData.H3IdentityDigest = account.CredentialDigest
		task.Status = TaskStatusUnknown
		task.SubmitTime = 0
		task.Progress = "0%"
		task.PrivateData.Key = selectedKey
		task.PrivateData.H3AdmissionID = task.TaskID
		if err := tx.Create(task).Error; err != nil {
			return err
		}
		reservation := H3Admission{ID: task.TaskID, TaskDBID: task.ID, AccountID: account.ID, ChannelID: task.ChannelId, State: H3Reserved, BillingState: "not_started", CreatedAt: time.Now().Unix(), UpdatedAt: time.Now().Unix()}
		return tx.Create(&reservation).Error
	})
}

func SaveH3BillingReservation(ctx context.Context, task *Task) error {
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		closed, err := protectH3TaskWrite(tx, task)
		if err != nil {
			return err
		}
		if closed {
			return ErrMediaPlatformRefundClosed
		}
		update := tx.Model(&H3Admission{}).Where("id = ? AND state = ?", task.PrivateData.H3AdmissionID, H3Reserved).Updates(map[string]any{"billing_state": "reserved", "updated_at": time.Now().Unix()})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return ErrH3AdmissionUnavailable
		}
		return tx.Model(&Task{}).Where("id = ?", task.ID).Updates(map[string]any{"private_data": task.PrivateData, "quota": task.Quota}).Error
	})
}

func MarkH3Sending(ctx context.Context, id string) error {
	now := time.Now().Unix()
	result := DB.WithContext(ctx).Model(&H3Admission{}).Where("id = ? AND state = ? AND billing_state = ? AND capacity_released_at = 0 AND created_at > ?", id, H3Reserved, "reserved", now-int64(MediaCapacityHoldTimeout/time.Second)).Updates(map[string]any{"state": H3Sending, "sending_at": now, "updated_at": now})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrH3AdmissionUnavailable
	}
	return nil
}

func HoldH3Unknown(ctx context.Context, task *Task) error {
	if task == nil {
		return ErrH3AdmissionUnavailable
	}
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		closed, err := protectH3TaskWrite(tx, task)
		if err != nil {
			return err
		}
		if closed {
			return nil
		}
		var admission H3Admission
		if err := lockForUpdate(tx).Where("id = ?", task.PrivateData.H3AdmissionID).First(&admission).Error; err != nil {
			return err
		}
		var current Task
		if err := lockForUpdate(tx).Where("id = ?", task.ID).First(&current).Error; err != nil {
			return err
		}
		if mergeH3ReceiptEvidence(&current, task) != nil || admission.ID != task.TaskID || admission.TaskDBID != task.ID || admission.ChannelID != task.ChannelId {
			return ErrH3AdmissionUnavailable
		}
		if current.Status == TaskStatusSuccess || current.Status == TaskStatusFailure || admission.State == H3Released {
			*task = current
			return nil
		}
		if admission.State != H3Sending && admission.State != H3ReceiptPending && admission.State != H3Active && admission.State != H3Unknown {
			return ErrH3AdmissionUnavailable
		}
		// The response observer and receipt writer already committed the newest
		// private state. Unknown presentation must never replace it with an
		// earlier snapshot, nor erase accepted provider data.
		task.PrivateData = current.PrivateData
		task.Data = current.Data
		task.SubmitTime = current.SubmitTime
		state := H3Unknown
		if admission.State == H3ReceiptPending {
			state = H3ReceiptPending
		}
		if err := tx.Model(&H3Admission{}).Where("id = ?", admission.ID).Updates(map[string]any{"state": state, "updated_at": time.Now().Unix()}).Error; err != nil {
			return err
		}
		return tx.Model(&Task{}).Where("id = ? AND status = ?", current.ID, current.Status).Updates(map[string]any{"status": TaskStatusUnknown, "finish_time": 0, "progress": "0%"}).Error
	})
}

// CompleteH3Submission replaces the pre-created row. A confirmed immediate
// terminal releases in the same transaction; uncertain results never do.
func CompleteH3Submission(ctx context.Context, task *Task, terminal bool) error {
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		closed, err := protectH3TaskWrite(tx, task)
		if err != nil {
			return err
		}
		// A platform financial closure is not a provider acceptance. Ignore
		// an obsolete create snapshot without reactivating UNKNOWN capacity,
		// overwriting original receipt state or restoring billing reserved.
		if closed {
			return nil
		}
		var admission H3Admission
		if err := lockForUpdate(tx).Where("id = ?", task.PrivateData.H3AdmissionID).First(&admission).Error; err != nil {
			return err
		}
		if admission.State != H3Sending && admission.State != H3ReceiptPending && admission.State != H3Unknown {
			return ErrH3AdmissionUnavailable
		}
		var current Task
		if err := lockForUpdate(tx).Where("id = ?", task.ID).First(&current).Error; err != nil {
			return err
		}
		if mergeH3ReceiptEvidence(&current, task) != nil || admission.ID != task.TaskID || admission.TaskDBID != task.ID || admission.ChannelID != task.ChannelId {
			return ErrH3AdmissionUnavailable
		}
		update := tx.Model(&Task{}).Where("id = ? AND status NOT IN ?", task.ID, []TaskStatus{TaskStatusSuccess, TaskStatusFailure}).Select("*").Updates(task)
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return ErrH3AdmissionUnavailable
		}
		if terminal {
			if err := tx.Model(&H3Admission{}).Where("id = ?", admission.ID).Update("billing_state", "reserved").Error; err != nil {
				return err
			}
			return releaseH3Admission(tx, &admission)
		}
		return tx.Model(&H3Admission{}).Where("id = ?", admission.ID).Updates(map[string]any{"state": H3Active, "billing_state": "reserved", "updated_at": time.Now().Unix()}).Error
	})
}

func UpdateH3TaskWithStatus(ctx context.Context, task *Task, from TaskStatus, terminalConfirmed bool) (bool, error) {
	var won bool
	err := DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Financial closure clamps quota to zero; it does not erase a later
		// original provider's status or artifacts from the historical task.
		if _, err := protectH3TaskWrite(tx, task); err != nil {
			return err
		}
		var admission H3Admission
		if task.PrivateData.H3AdmissionID != "" {
			if err := lockForUpdate(tx).Where("id = ?", task.PrivateData.H3AdmissionID).First(&admission).Error; err != nil {
				return err
			}
		}
		var current Task
		if err := lockForUpdate(tx).Where("id = ?", task.ID).First(&current).Error; err != nil {
			return err
		}
		if mergeH3ReceiptEvidence(&current, task) != nil {
			return ErrH3AdmissionUnavailable
		}
		result := tx.Model(task).Where("status = ?", from).Select("*").Updates(task)
		if result.Error != nil {
			return result.Error
		}
		won = result.RowsAffected > 0
		if !won || !terminalConfirmed {
			return nil
		}
		if admission.ID == "" {
			return ErrH3AdmissionUnavailable
		}
		return releaseH3Admission(tx, &admission)
	})
	return won, err
}

func ReleaseH3BeforeSend(ctx context.Context, task *Task) error {
	return ReleaseH3BeforeSendWithRefund(ctx, task, false)
}

// ReleaseH3BeforeSendWithRefund also accounts for funding reservations that
// are not reflected in Task.Quota (for example a subscription minimum).
func ReleaseH3BeforeSendWithRefund(ctx context.Context, task *Task, refundRequired bool) error {
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var admission H3Admission
		if err := lockForUpdate(tx).Where("id = ?", task.PrivateData.H3AdmissionID).First(&admission).Error; err != nil {
			return err
		}
		if admission.State != H3Reserved || admission.SendingAt != 0 || admission.ID != task.TaskID || admission.TaskDBID != task.ID || admission.ChannelID != task.ChannelId {
			return ErrH3AdmissionUnavailable
		}
		var persisted Task
		if err := tx.Where("id = ? AND task_id = ? AND user_id = ?", task.ID, task.TaskID, task.UserId).First(&persisted).Error; err != nil {
			return err
		}
		if persisted.PrivateData.H3AdmissionID != admission.ID || persisted.PrivateData.UpstreamTaskID != "" || task.PrivateData.UpstreamTaskID != "" || persisted.Status != TaskStatusUnknown || persisted.Quota != task.Quota {
			return ErrH3AdmissionUnavailable
		}
		billingState := "not_charged"
		taskStatus := TaskStatusFailure
		finishTime := time.Now().Unix()
		progress := "100%"
		if task.Quota > 0 || refundRequired {
			billingState = "refund_pending"
			taskStatus = TaskStatusUnknown
			finishTime = 0
			progress = "0%"
		}
		if err := tx.Model(&H3Admission{}).Where("id = ?", admission.ID).Update("billing_state", billingState).Error; err != nil {
			return err
		}
		reason := task.FailReason
		if reason == "" {
			reason = "Submission was not sent"
		}
		persisted.PrivateData.SubmissionErrorCode = task.PrivateData.SubmissionErrorCode
		if err := tx.Model(&Task{}).Where("id = ?", task.ID).Updates(map[string]any{"status": taskStatus, "finish_time": finishTime, "progress": progress, "fail_reason": reason, "private_data": persisted.PrivateData}).Error; err != nil {
			return err
		}
		return releaseH3Admission(tx, &admission)
	})
}

// H3ReceiptEvidence keeps the original task identity independent of proof of
// a rejection, a refund, or a terminal provider state.
type H3ReceiptEvidence struct {
	AdmissionMatched bool
	BillingState     string
	ProviderTerminal bool
	Task             *Task `json:"-"`
}

// ReadH3ReceiptEvidence reads the task and its admission in one database
// snapshot. The billing string proves a financially confirmed pre-send
// failure. The boolean proves only a matching provider terminal failure; it
// never promises a refund or grants permission to submit another request.
// The caller must already have resolved a task owned by the requesting user.
func ReadH3ReceiptEvidence(ctx context.Context, task *Task) (H3ReceiptEvidence, error) {
	var evidence H3ReceiptEvidence
	if !IsH3Task(task) || task.ID <= 0 || task.TaskID == "" || task.PrivateData.H3AdmissionID != task.TaskID {
		return evidence, nil
	}
	var snapshot struct {
		Task             `gorm:"embedded"`
		AdmissionID      string
		AdmissionTask    int64
		AdmissionChannel int
		AdmissionState   string
		BillingState     string
		SendingAt        int64
	}
	taskTable := DB.NamingStrategy.TableName("Task")
	admissionTable := DB.NamingStrategy.TableName("H3Admission")
	err := DB.WithContext(ctx).Model(&Task{}).Table(taskTable+" AS h3_receipt_task").
		Select("h3_receipt_task.*, h3_receipt_admission.id AS admission_id, h3_receipt_admission.task_db_id AS admission_task, h3_receipt_admission.channel_id AS admission_channel, h3_receipt_admission.state AS admission_state, h3_receipt_admission.billing_state AS billing_state, h3_receipt_admission.sending_at AS sending_at").
		Joins("JOIN "+admissionTable+" AS h3_receipt_admission ON h3_receipt_admission.task_db_id = h3_receipt_task.id").
		Where("h3_receipt_task.id = ? AND h3_receipt_task.task_id = ? AND h3_receipt_task.user_id = ?", task.ID, task.TaskID, task.UserId).
		Take(&snapshot).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return evidence, nil
	}
	if err != nil {
		return evidence, err
	}
	if !IsH3Task(&snapshot.Task) || snapshot.AdmissionID != snapshot.TaskID || snapshot.PrivateData.H3AdmissionID != snapshot.AdmissionID || snapshot.AdmissionTask != snapshot.ID || snapshot.AdmissionChannel != snapshot.ChannelId ||
		snapshot.TaskID != task.TaskID || snapshot.ChannelId != task.ChannelId || snapshot.Properties.OriginModelName != task.Properties.OriginModelName {
		return evidence, nil
	}
	evidence.AdmissionMatched = true
	evidence.Task = &snapshot.Task
	if snapshot.AdmissionState != H3Released || snapshot.Status != TaskStatusFailure || snapshot.Quota != 0 {
		return evidence, nil
	}
	if snapshot.SendingAt > 0 && snapshot.PrivateData.UpstreamTaskID != "" && (snapshot.BillingState == "reserved" || snapshot.BillingState == "refunded") && !H3LocalFailureUncertain(&snapshot.Task) {
		evidence.ProviderTerminal = true
		return evidence, nil
	}
	if snapshot.SendingAt > 0 && snapshot.BillingState == "refunded" &&
		(validH3CreateRejection(&snapshot.Task, snapshot.PrivateData.H3CreateRejection) || validH3AccountCreateObservation(&snapshot.Task)) {
		evidence.BillingState = "rejected_refunded"
		return evidence, nil
	}
	if snapshot.SendingAt != 0 || snapshot.PrivateData.UpstreamTaskID != "" || (snapshot.BillingState != "not_charged" && snapshot.BillingState != "refunded") {
		return evidence, nil
	}
	// Older hosts could label a zero-price subscription reservation as
	// not_charged. Without a durable refund confirmation that history cannot
	// prove the subscription minimum was returned.
	if snapshot.BillingState == "not_charged" && (snapshot.PrivateData.BillingSource == "subscription" || snapshot.PrivateData.SubscriptionId > 0) {
		return evidence, nil
	}
	evidence.BillingState = snapshot.BillingState
	return evidence, nil
}

func releaseH3Admission(tx *gorm.DB, admission *H3Admission) error {
	result := tx.Model(&H3Admission{}).Where("id = ? AND state <> ?", admission.ID, H3Released).Updates(map[string]any{"state": H3Released, "updated_at": time.Now().Unix()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return nil
	}
	return releaseH3Capacity(tx, admission, time.Now().Unix())
}

func releaseH3Capacity(tx *gorm.DB, admission *H3Admission, now int64) error {
	result := tx.Model(&H3Admission{}).Where("id = ? AND capacity_released_at = 0", admission.ID).UpdateColumn("capacity_released_at", now)
	if result.Error != nil || result.RowsAffected == 0 {
		return result.Error
	}
	counter := tx.Model(&H3Account{}).Where("id = ? AND occupied > 0", admission.AccountID).Updates(map[string]any{"occupied": gorm.Expr("occupied - 1"), "updated_at": now})
	if counter.Error != nil {
		return counter.Error
	}
	if counter.RowsAffected != 1 {
		return ErrH3AdmissionUnavailable
	}
	return nil
}

// GuardH3ChannelChange fails closed for an enabled account or unresolved work.
// Operators disable, reconcile/drain, then reprovision a new identity instead
// of mutating the account behind tasks that must poll the original provider.
func GuardH3ChannelChange(ctx context.Context, channelID int) error {
	var channel Channel
	if err := DB.WithContext(ctx).Select("id", "type", "setting").Where("id = ?", channelID).First(&channel).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if channel.Type != constant.ChannelTypeMiniMax && !(channel.Type == constant.ChannelTypeTaskPlugin && channel.GetSetting().TaskPluginKey == "hailuo") {
		return nil
	}
	var count int64
	if err := DB.WithContext(ctx).Model(&H3Account{}).Where("channel_id = ? AND (enabled = ? OR occupied > 0)", channelID, true).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return errors.New("H3 account must be disabled and have no unresolved tasks before changing or deleting its channel")
	}
	if err := DB.WithContext(ctx).Model(&H3Admission{}).Where("channel_id = ? AND state <> ?", channelID, H3Released).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return errors.New("H3 account must be disabled and have no unresolved tasks before changing or deleting its channel")
	}
	return nil
}

func SetH3BillingState(ctx context.Context, id, state string) error {
	result := DB.WithContext(ctx).Model(&H3Admission{}).Where("id = ? AND state = ?", id, H3Reserved).Updates(map[string]any{"billing_state": state, "updated_at": time.Now().Unix()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrH3AdmissionUnavailable
	}
	return nil
}

// SaveH3Receipt preserves a known provider identity before any adjusted-price,
// client-cancellation, or presentation failure can interrupt the controller.
func SaveH3Receipt(ctx context.Context, task *Task) error {
	if task == nil || task.PrivateData.UpstreamTaskID == "" {
		return ErrH3AdmissionUnavailable
	}
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		closed, err := protectH3TaskWrite(tx, task)
		if err != nil {
			return err
		}
		if closed {
			return ErrMediaPlatformRefundClosed
		}
		var admission H3Admission
		if err := lockForUpdate(tx).Where("id = ?", task.PrivateData.H3AdmissionID).First(&admission).Error; err != nil {
			return err
		}
		if admission.ID != task.TaskID || admission.TaskDBID != task.ID || admission.ChannelID != task.ChannelId || admission.SendingAt <= 0 ||
			(admission.State != H3Sending && admission.State != H3ReceiptPending && admission.State != H3Unknown && admission.State != H3Active) || admission.BillingState != "reserved" {
			return ErrH3AdmissionUnavailable
		}
		var current Task
		if err := lockForUpdate(tx).Where("id = ?", task.ID).First(&current).Error; err != nil {
			return err
		}
		if current.Status == TaskStatusSuccess || current.Status == TaskStatusFailure || mergeH3ReceiptEvidence(&current, task) != nil ||
			task.PrivateData.H3CreateRejection != nil || validH3AccountCreateObservation(task) {
			return ErrH3AdmissionUnavailable
		}
		private := current.PrivateData
		private.UpstreamTaskID = task.PrivateData.UpstreamTaskID
		private.H3CreateObservation = task.PrivateData.H3CreateObservation
		private.PluginState = task.PrivateData.PluginState
		if len(private.PluginState) == 0 {
			private.PluginState = current.PrivateData.PluginState
		}
		if current.SubmitTime > 0 {
			task.SubmitTime = current.SubmitTime
		}
		if task.SubmitTime <= 0 {
			task.SubmitTime = time.Now().Unix()
		}
		if len(task.Data) == 0 {
			task.Data = current.Data
		}
		if !reflect.DeepEqual(private, current.PrivateData) || !reflect.DeepEqual(task.Data, current.Data) || task.SubmitTime != current.SubmitTime {
			result := tx.Model(&Task{}).Where("id = ? AND status = ?", current.ID, current.Status).
				Updates(map[string]any{"private_data": private, "data": task.Data, "submit_time": task.SubmitTime})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return ErrH3AdmissionUnavailable
			}
		}
		if admission.State == H3Sending || admission.State == H3Unknown {
			if err := tx.Model(&H3Admission{}).Where("id = ? AND state = ?", admission.ID, admission.State).
				Updates(map[string]any{"state": H3ReceiptPending, "updated_at": time.Now().Unix()}).Error; err != nil {
				return err
			}
		}
		task.PrivateData = private
		return nil
	})
}

func H3TaskPollable(ctx context.Context, id string) (bool, error) {
	var row H3Admission
	if err := DB.WithContext(ctx).Select("state", "sending_at").Where("id = ?", id).First(&row).Error; err != nil {
		return false, err
	}
	// A durable early receipt is recoverable after a crash, but the original
	// bounded controller still owns settlement during its 90-second HTTP work
	// and safety margin. Polling cannot race that live original operation.
	if row.State == H3ReceiptPending {
		return row.SendingAt > 0 && row.SendingAt <= time.Now().Unix()-120, nil
	}
	return row.State == H3Active || row.State == H3Unknown, nil
}

// H3LocalFailureUncertain treats every legacy FAILURE as uncertain unless
// its persisted vendor envelope proves the matching original task terminated.
// Error messages, HTTP mappings and a local finish timestamp are not proof.
func H3LocalFailureUncertain(task *Task) bool {
	if task == nil || len(task.Data) == 0 {
		return true
	}
	var envelope struct {
		Error any `json:"error"`
		Task  *struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"task"`
	}
	if err := common.Unmarshal(task.Data, &envelope); err != nil || envelope.Error != nil || envelope.Task == nil {
		return true
	}
	// Persisted JSON can have lost a numeric ID's original precision in
	// redaction or database normalization. Only exact string identities can
	// establish a terminal outcome from this historical snapshot.
	return envelope.Task.ID == "" || envelope.Task.ID != task.GetUpstreamTaskID() || (envelope.Task.Status != "failed" && envelope.Task.Status != "cancelled")
}

// GetH3ClientConcurrencyHint returns the configured operating ceiling only.
// It is never a reservation, health assertion, or currently available slots.
func GetH3ClientConcurrencyHint() *int {
	if DB == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	policy, err := GetMediaConcurrencyPolicy(ctx)
	if err != nil {
		return nil
	}
	var accounts []H3Account
	if err := DB.WithContext(ctx).Where("enabled = ? AND reconciled = ?", true, true).Limit(5).Find(&accounts).Error; err != nil || len(accounts) == 0 || len(accounts) > 4 {
		return nil
	}
	total := 0
	for _, account := range accounts {
		if account.Limit != H3AccountLimit {
			return nil
		}
		var channel Channel
		if err := DB.WithContext(ctx).Where("id = ? AND status = ?", account.ChannelID, common.ChannelStatusEnabled).First(&channel).Error; err != nil {
			return nil
		}
		if channel.ChannelInfo.IsMultiKey || h3CredentialDigest(channel.Key) != account.CredentialDigest || h3ConfigurationDigest(&channel) != account.ConfigurationDigest {
			return nil
		}
		exact := false
		for name := range strings.SplitSeq(channel.Models, ",") {
			if strings.TrimSpace(name) == "MiniMax-H3" {
				exact = true
			}
		}
		if !exact {
			return nil
		}
		var abilities int64
		if err := DB.WithContext(ctx).Model(&Ability{}).Where("channel_id = ? AND model = ? AND enabled = ?", account.ChannelID, "MiniMax-H3", true).Count(&abilities).Error; err != nil || abilities == 0 {
			return nil
		}
		limit := mediaEffectiveLimit(policy, "h3:"+account.ID, MediaVideo, H3AccountLimit)
		var linkedPool MediaPool
		if err := DB.WithContext(ctx).Where("identity_digest = ?", mediaIdentityDigest(channel.Key, MediaVideo)).First(&linkedPool).Error; err == nil {
			if !linkedPool.Reconciled {
				return nil
			}
			limit = min(limit, mediaEffectiveLimit(policy, linkedPool.ID, MediaVideo, linkedPool.KnownLimit))
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		total += limit
	}
	return &total
}

// H3AdmissionStore permits distinct processes/connections to share the same
// primary-store transaction contract. It never holds an in-memory slot count.
type H3AdmissionStore struct{ DB *gorm.DB }

func (store H3AdmissionStore) Acquire(ctx context.Context, task *Task, key string) error {
	if store.DB == nil {
		return ErrH3AdmissionUnavailable
	}
	return acquireH3Admission(store.DB.WithContext(ctx), task, key)
}

func H3BillingNeedsReview(ctx context.Context, id string) (bool, error) {
	var row H3Admission
	if err := DB.WithContext(ctx).Select("billing_state").Where("id = ?", id).First(&row).Error; err != nil {
		return true, err
	}
	return row.BillingState == "preparing" || row.BillingState == "legacy_uncertain" || row.BillingState == "settlement_uncertain", nil
}
func MarkH3BillingUncertain(ctx context.Context, id string) error {
	result := DB.WithContext(ctx).Model(&H3Admission{}).
		Where("id = ? AND state IN ? AND billing_state IN ?", id, []string{H3Sending, H3ReceiptPending, H3Unknown, H3Active}, []string{"reserved", "settlement_uncertain"}).
		Where("task_db_id IN (?)", DB.Model(&Task{}).Select("id").Where("status NOT IN ?", []TaskStatus{TaskStatusSuccess, TaskStatusFailure})).
		Updates(map[string]any{"billing_state": "settlement_uncertain", "updated_at": time.Now().Unix()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrH3AdmissionUnavailable
	}
	return nil
}

type H3AdmissionAudit struct {
	PublicTaskID string `json:"task_id"`
	AccountID    string `json:"account_id"`
	ChannelID    int    `json:"channel_id"`
	State        string `json:"state"`
	BillingState string `json:"billing_state"`
	SendingAt    int64  `json:"sending_at"`
}

func ExportH3AdmissionAudit(ctx context.Context) ([]H3AdmissionAudit, error) {
	var rows []H3AdmissionAudit
	err := DB.WithContext(ctx).Model(&H3Admission{}).Select("id as public_task_id", "account_id", "channel_id", "state", "billing_state", "sending_at").Order("created_at desc").Limit(1000).Scan(&rows).Error
	return rows, err
}

func h3ConfigurationDigest(channel *Channel) string {
	value := struct {
		Type    int
		BaseURL string
		Mapping string
		Models  string
		Setting any
	}{channel.Type, channel.GetBaseURL(), channel.GetModelMapping(), channel.Models, channel.GetSetting()}
	data, err := common.Marshal(value)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func IsH3Task(task *Task) bool {
	if task == nil {
		return false
	}
	name := task.Properties.UpstreamModelName
	if name == "" {
		name = task.Properties.OriginModelName
	}
	return strings.EqualFold(name, "MiniMax-H3") && (task.Platform == "hailuo" || task.Platform == "35")
}

// RejectH3Submission is used only for an evidence-checked rejection of the
// original create POST. Query errors and uncertain submissions never call it.
func RejectH3Submission(ctx context.Context, task *Task) error {
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		closed, err := protectH3TaskWrite(tx, task)
		if err != nil {
			return err
		}
		if closed {
			return ErrMediaPlatformRefundClosed
		}
		var admission H3Admission
		if err := lockForUpdate(tx).Where("id = ?", task.PrivateData.H3AdmissionID).First(&admission).Error; err != nil {
			return err
		}
		var persisted Task
		if err := lockForUpdate(tx).First(&persisted, task.ID).Error; err != nil {
			return err
		}
		if mergeH3ReceiptEvidence(&persisted, task) != nil || task.PrivateData.UpstreamTaskID != "" || persisted.PrivateData.UpstreamTaskID != "" ||
			admission.ID != task.TaskID || admission.TaskDBID != task.ID || admission.ChannelID != task.ChannelId || admission.SendingAt <= 0 {
			return ErrH3AdmissionUnavailable
		}
		if admission.State == H3Released && admission.BillingState == "refunded" && persisted.Status == TaskStatusFailure && persisted.Quota == 0 &&
			(validH3CreateRejection(&persisted, persisted.PrivateData.H3CreateRejection) || validH3AccountCreateObservation(&persisted)) {
			*task = persisted
			return nil
		}
		if admission.State != H3Sending || persisted.Status != TaskStatusUnknown {
			return ErrH3AdmissionUnavailable
		}
		if proof := task.PrivateData.H3CreateRejection; proof != nil {
			if !validH3CreateRejection(task, proof) || !validH3CreateRejection(&persisted, proof) ||
				task.Quota != persisted.Quota {
				return ErrH3AdmissionUnavailable
			}
			persisted.PrivateData.H3CreateRejection = proof
			rejection, _ := ParseH3MaterialRejectionBody([]byte(proof.Body))
			if err := tx.Model(&Task{}).Where("id = ? AND status = ?", persisted.ID, TaskStatusUnknown).
				Updates(map[string]any{"private_data": persisted.PrivateData, "fail_reason": rejection.Message}).Error; err != nil {
				return err
			}
		} else if !validH3AccountCreateObservation(task) || !validH3AccountCreateObservation(&persisted) {
			return ErrH3AdmissionUnavailable
		}
		// Keep the task UNKNOWN until the original refund is confirmed. A crash
		// after capacity release must not make GET claim a financial outcome.
		if err := tx.Model(&H3Admission{}).Where("id = ?", admission.ID).Update("billing_state", "refund_pending").Error; err != nil {
			return err
		}
		return releaseH3Admission(tx, &admission)
	})
}

// ConfirmH3Refund only records an already completed refund. It never credits
// money and is not a retry mechanism for the non-idempotent funding operation.
func ConfirmH3Refund(ctx context.Context, task *Task) error {
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var admission H3Admission
		if err := lockForUpdate(tx).Where("id = ?", task.PrivateData.H3AdmissionID).First(&admission).Error; err != nil {
			return err
		}
		if admission.State != H3Released {
			return ErrH3AdmissionUnavailable
		}
		if admission.BillingState == "refunded" {
			return nil
		}
		if admission.BillingState != "refund_pending" {
			return ErrH3AdmissionUnavailable
		}
		var persisted Task
		if err := tx.First(&persisted, admission.TaskDBID).Error; err != nil {
			return err
		}
		if persisted.Status != TaskStatusUnknown && persisted.Status != TaskStatusFailure {
			return ErrH3AdmissionUnavailable
		}
		updates := map[string]any{"quota": 0}
		if persisted.Status == TaskStatusUnknown {
			updates["status"] = TaskStatusFailure
			updates["finish_time"] = time.Now().Unix()
			updates["progress"] = "100%"
			reason := persisted.FailReason
			if reason == "" {
				reason = "Upstream authentication rejected the video submission"
				if H3MaterialFailureCode(&persisted) == H3BalanceRejectedCode {
					reason = H3BalanceRejectedMessage
				}
			}
			updates["fail_reason"] = reason
		}
		update := tx.Model(&Task{}).Where("id = ? AND status = ?", admission.TaskDBID, persisted.Status).Updates(updates)
		if update.Error != nil {
			return update.Error
		}
		if err := tx.Model(&H3Admission{}).Where("id = ?", admission.ID).Update("billing_state", "refunded").Error; err != nil {
			return err
		}
		task.Quota = 0
		return nil
	})
}
