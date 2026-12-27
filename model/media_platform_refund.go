package model

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"sort"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrMediaPlatformRefundClosed = errors.New("original media funding was permanently closed by a platform refund")
var ErrMediaPlatformRefundConflict = errors.New("media platform refund does not match its frozen authorization or original funding")

const MediaPlatformUndeliveredRefunded = "platform_undelivered_refunded"

const mediaPlatformCodeBloomImageSource = "3136c5f31ed7683ba71b5f76b13391d2d7f9236f7a51faa01bbcc97c2b006e6c"

// These are operator-reviewed source anchors, not a reconstructed submission
// response or a public proof of provider rejection. The frozen authorization
// and input bind the retained authenticated history artifact and original row.
type MediaPlatformRefundSupplierHistoryRecord struct {
	ID         int64  `json:"id"`
	UserID     int    `json:"user_id"`
	RequestID  string `json:"request_id"`
	CreatedAt  int64  `json:"created_at"`
	ModelName  string `json:"model_name"`
	Type       int    `json:"type"`
	Quota      int64  `json:"quota"`
	StatusCode int    `json:"status_code"`
	ErrorCode  string `json:"error_code"`
}

type MediaPlatformRefundSupplierHistoryProof struct {
	SchemaVersion            int                                      `json:"schema_version"`
	TaskDBID                 int64                                    `json:"task_db_id"`
	TaskID                   string                                   `json:"task_id"`
	Method                   string                                   `json:"method"`
	URL                      string                                   `json:"url"`
	HTTPStatus               int                                      `json:"http_status"`
	Success                  bool                                     `json:"success"`
	CredentialSHA256         string                                   `json:"credential_sha256"`
	FrozenPluginSourceSHA256 string                                   `json:"frozen_plugin_source_sha256"`
	SourceArtifactSHA256     string                                   `json:"source_artifact_sha256"`
	SourceRecordSHA256       string                                   `json:"source_record_sha256"`
	SourceResponseSHA256     string                                   `json:"source_response_sha256"`
	Record                   MediaPlatformRefundSupplierHistoryRecord `json:"record"`
}

// A nondelivery advance is a separately authorized platform financial choice.
// An empty supplier history never becomes a provider failure or refusal.
type MediaPlatformRefundOperatorNondeliveryReview struct {
	SchemaVersion            int    `json:"schema_version"`
	TaskDBID                 int64  `json:"task_db_id"`
	TaskID                   string `json:"task_id"`
	OriginalEvidenceSHA256   string `json:"original_evidence_sha256"`
	SupplierLookupSHA256     string `json:"supplier_lookup_sha256"`
	CompensationReviewSHA256 string `json:"compensation_review_sha256"`
	ReviewedAt               int64  `json:"reviewed_at"`
	ExpiresAt                int64  `json:"expires_at"`
	Reason                   string `json:"reason"`
}

var mediaPlatformRefundDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// MediaPlatformRefund is an independent platform financial resolution, not a
// provider rejection or supplier-task outcome. An eligible failed original
// image is closed locally in the same transaction; supplier facts stay intact.
// No task snapshot can erase the financial fence.
type MediaPlatformRefund struct {
	ID                         int64  `gorm:"primaryKey"`
	TaskDBID                   int64  `gorm:"uniqueIndex;not null"`
	TaskID                     string `gorm:"type:varchar(191);uniqueIndex;not null"`
	UserID                     int    `gorm:"index;not null"`
	TokenID                    int    `gorm:"not null"`
	ChannelID                  int    `gorm:"not null"`
	FundingRequestRowID        int64  `gorm:"uniqueIndex;not null"`
	FundingRequestID           string `gorm:"type:varchar(191);not null"`
	Purpose                    string `gorm:"type:varchar(32);not null"`
	Resolution                 string `gorm:"type:varchar(48);not null"`
	OperationID                string `gorm:"type:varchar(36);index;not null"`
	AuthorizationSHA256        string `gorm:"type:varchar(64);not null"`
	ManifestSHA256             string `gorm:"type:varchar(64);not null"`
	InputSHA256                string `gorm:"type:varchar(64);not null"`
	OriginalTaskIdentitySHA256 string `gorm:"type:varchar(64);not null"`
	OriginalTokenKeySHA256     string `gorm:"type:varchar(64);not null"`
	OriginalAllocationsSHA256  string `gorm:"type:varchar(64);not null"`
	OriginalLogEvidenceSHA256  string `gorm:"type:varchar(64);not null"`
	OriginalAllocationsJSON    LongText
	OriginalQuota              int64  `gorm:"not null"`
	OriginalPaidQuota          int64  `gorm:"not null"`
	OriginalGiftQuota          int64  `gorm:"not null"`
	OriginalUnknownQuota       int64  `gorm:"not null"`
	OriginalCashCNY            string `gorm:"type:varchar(96);not null"`
	OriginalFundingEventID     int64  `gorm:"not null"`
	RefundEventID              int64  `gorm:"not null"`
	TokenRemainQuotaRefund     int64  `gorm:"not null"`
	TokenUsedQuotaReversal     int64  `gorm:"not null"`
	UserUsedQuotaReversal      int64  `gorm:"not null"`
	ChannelUsedQuotaReversal   int64  `gorm:"not null"`
	ProviderStatusAtRefund     string `gorm:"type:varchar(20);not null"`
	CreatedAt                  int64  `gorm:"not null"`
}

type MediaPlatformRefundAllocation struct {
	ID        int64  `json:"id"`
	LotID     int64  `json:"lot_id"`
	Quota     int64  `json:"quota"`
	CashCNY   string `json:"cash_cny"`
	Source    string `json:"source"`
	CashKnown bool   `json:"cash_known"`
}

// Pointers require the operator to explicitly freeze zero usage reversals.
// An unlogged failed submission must not mechanically subtract usage counters.
type MediaPlatformRefundAccounting struct {
	TokenRemainQuotaRefund   *int64 `json:"token_remain_quota_refund"`
	TokenUsedQuotaReversal   *int64 `json:"token_used_quota_reversal"`
	UserUsedQuotaReversal    *int64 `json:"user_used_quota_reversal"`
	ChannelUsedQuotaReversal *int64 `json:"channel_used_quota_reversal"`
}

type MediaPlatformRefundInput struct {
	TaskDBID                       int64                                         `json:"task_db_id"`
	TaskID                         string                                        `json:"task_id"`
	UserID                         int                                           `json:"user_id"`
	TokenID                        int                                           `json:"token_id"`
	ChannelID                      int                                           `json:"channel_id"`
	FundingRequestID               string                                        `json:"funding_request_id"`
	Purpose                        string                                        `json:"purpose"`
	OperationID                    string                                        `json:"operation_id"`
	AuthorizationSHA256            string                                        `json:"authorization_sha256"`
	ManifestSHA256                 string                                        `json:"manifest_sha256"`
	ExpectedTaskIdentitySHA256     string                                        `json:"expected_task_identity_sha256"`
	ExpectedTokenKeySHA256         string                                        `json:"expected_token_key_sha256"`
	ExpectedAllocationsSHA256      string                                        `json:"expected_allocations_sha256"`
	ExpectedLogEvidenceSHA256      string                                        `json:"expected_log_evidence_sha256"`
	ExpectedQuota                  int                                           `json:"expected_quota"`
	ExpectedPaidQuota              int64                                         `json:"expected_paid_quota"`
	ExpectedGiftQuota              int64                                         `json:"expected_gift_quota"`
	ExpectedUnknownQuota           int64                                         `json:"expected_unknown_quota"`
	ExpectedCashCNY                string                                        `json:"expected_cash_cny"`
	ExpectedOriginalFundingEventID int64                                         `json:"expected_original_funding_event_id"`
	Accounting                     MediaPlatformRefundAccounting                 `json:"accounting"`
	SupplierHistoryProof           *MediaPlatformRefundSupplierHistoryProof      `json:"supplier_history_proof,omitempty"`
	OperatorNondeliveryReview      *MediaPlatformRefundOperatorNondeliveryReview `json:"operator_nondelivery_review,omitempty"`
}

type MediaPlatformRefundResult struct {
	Applied bool
	Receipt MediaPlatformRefund
}

type MediaPlatformRefundAccountingEvidence struct {
	TaskDBID                        int64  `json:"task_db_id"`
	TaskID                          string `json:"task_id"`
	ExecutionRequestID              string `json:"execution_request_id"`
	FundingRequestID                string `json:"funding_request_id"`
	OriginalErrorLogID              int    `json:"original_error_log_id"`
	OriginalErrorCode               string `json:"original_error_code"`
	OriginalHTTPStatus              int    `json:"original_http_status"`
	OriginalCreateObservationSHA256 string `json:"original_create_observation_sha256,omitempty"`
	SupplierHistoryProofSHA256      string `json:"supplier_history_proof_sha256,omitempty"`
	OperatorNondeliveryReviewSHA256 string `json:"operator_nondelivery_review_sha256,omitempty"`
	ConsumeLogCount                 int    `json:"consume_log_count"`
	RefundLogCount                  int    `json:"refund_log_count"`
}

type MediaPlatformRefundInspection struct {
	Inputs   []MediaPlatformRefundInput              `json:"inputs"`
	Evidence []MediaPlatformRefundAccountingEvidence `json:"evidence"`
}

func validMediaPlatformRefundOperation(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed != uuid.Nil && parsed.String() == value
}

func mediaPlatformRefundEligibleTask(task *Task, supplier *MediaPlatformRefundSupplierHistoryProof, review *MediaPlatformRefundOperatorNondeliveryReview) bool {
	if task == nil || supplier != nil && review != nil || task.Status != TaskStatusUnknown || task.Quota <= 0 ||
		task.PrivateData.BillingSource != "wallet" || task.PrivateData.SubscriptionId != 0 || task.PrivateData.UpstreamTaskID != "" ||
		task.PrivateData.ResultURL != "" || task.PrivateData.H3CreateRejection != nil || task.PrivateData.ResultDiscarded {
		return false
	}
	if supplier == nil {
		return IsH3Task(task) && task.PrivateData.MediaAdmissionID == "" && task.PrivateData.H3AdmissionID == task.TaskID
	}
	p := task.PrivateData.Execution
	return task.Platform == "codebloom-image" && task.PrivateData.MediaKind == MediaImage && task.PrivateData.MediaAdmissionID == task.TaskID &&
		task.PrivateData.H3AdmissionID == "" && task.PrivateData.H3CreateObservation == nil && task.PrivateData.Key != "" && mediaPlatformRefundDigest.MatchString(task.PrivateData.RouteDigest) &&
		task.Properties.OriginModelName == "ys-gemini-3-pro-image-preview" && task.Properties.UpstreamModelName == task.Properties.OriginModelName &&
		p != nil && p.RequestID != "" && p.RequestID == task.PrivateData.FundingRequestId && p.RequestPath == "/v1/images/generations" &&
		p.TaskPlugin != nil && p.TaskPlugin.Key == "codebloom-image" && p.TaskPlugin.Version == "1.0.1" && p.TaskPlugin.SourceHash == mediaPlatformCodeBloomImageSource && p.TaskPlugin.APIVersion == 1 && p.TaskPlugin.Generation > 0 &&
		noCreatePayload(task.Data) && noCreatePayload(task.PrivateData.PluginState)
}

func mediaPlatformRefundSupplierHistorySHA(task *Task, log *Log, proof *MediaPlatformRefundSupplierHistoryProof) (string, error) {
	if proof == nil || log == nil || !mediaPlatformRefundEligibleTask(task, proof, nil) || proof.SchemaVersion != 1 ||
		proof.TaskDBID != task.ID || proof.TaskID != task.TaskID || proof.Method != "GET" || proof.URL != "https://codebloom.club/api/log/token" || proof.HTTPStatus != 200 || !proof.Success ||
		proof.FrozenPluginSourceSHA256 != mediaPlatformCodeBloomImageSource || !mediaPlatformRefundDigest.MatchString(proof.CredentialSHA256) ||
		!mediaPlatformRefundDigest.MatchString(proof.SourceArtifactSHA256) || !mediaPlatformRefundDigest.MatchString(proof.SourceRecordSHA256) || !mediaPlatformRefundDigest.MatchString(proof.SourceResponseSHA256) {
		return "", ErrMediaPlatformRefundConflict
	}
	credential := sha256.Sum256([]byte(task.PrivateData.Key))
	r := proof.Record
	if proof.CredentialSHA256 != hex.EncodeToString(credential[:]) || r.ID <= 0 || r.UserID <= 0 || !h3ProviderRequestID.MatchString(r.RequestID) ||
		r.RequestID != log.UpstreamRequestId || r.ModelName != "gemini-3-pro-image-preview" || r.Type != LogTypeError || r.Quota != 0 || r.StatusCode != 500 || r.ErrorCode != "get_channel_failed" ||
		task.CreatedAt <= 0 || common.GetTimestamp()-task.CreatedAt < 24*60*60 || r.CreatedAt < task.CreatedAt || r.CreatedAt-task.CreatedAt > 120 || log.CreatedAt < task.CreatedAt || log.CreatedAt-task.CreatedAt > 120 ||
		log.CreatedAt != r.CreatedAt || log.Quota != 0 || log.Type != LogTypeError || log.UserId != task.UserId || log.ChannelId != task.ChannelId || log.TokenId != task.PrivateData.TokenId || log.RequestId != task.PrivateData.Execution.RequestID || log.ModelName != task.Properties.OriginModelName {
		return "", ErrMediaPlatformRefundConflict
	}
	return mediaPlatformRefundHash(proof)
}

func mediaPlatformRefundNondeliveryReviewSHA(task *Task, review *MediaPlatformRefundOperatorNondeliveryReview) (string, error) {
	now := common.GetTimestamp()
	if review == nil || !mediaPlatformRefundEligibleTask(task, nil, review) || review.SchemaVersion != 1 || review.TaskDBID != task.ID || review.TaskID != task.TaskID ||
		review.Reason != "platform_nondelivery_advance" || !mediaPlatformRefundDigest.MatchString(review.OriginalEvidenceSHA256) || !mediaPlatformRefundDigest.MatchString(review.SupplierLookupSHA256) || !mediaPlatformRefundDigest.MatchString(review.CompensationReviewSHA256) ||
		task.CreatedAt <= 0 || review.ReviewedAt < task.CreatedAt || review.ReviewedAt-task.CreatedAt < 24*60*60 || review.ReviewedAt > now || review.ExpiresAt <= review.ReviewedAt || review.ExpiresAt-review.ReviewedAt > 60*60 || now > review.ExpiresAt ||
		task.FinishTime != 0 || !noCreatePayload(task.Data) || !noCreatePayload(task.PrivateData.PluginState) || task.PrivateData.H3CreateObservation != nil ||
		task.PrivateData.Execution == nil || task.PrivateData.Execution.RequestID == "" || task.PrivateData.Execution.RequestID != task.PrivateData.FundingRequestId {
		return "", ErrMediaPlatformRefundConflict
	}
	return mediaPlatformRefundHash(review)
}

// Inspect uses plain reads; Apply calls this under its existing financial
// transaction locks. Expired capacity is never proof of provider failure.
func mediaPlatformRefundProofAdmission(tx *gorm.DB, task *Task, supplier *MediaPlatformRefundSupplierHistoryProof, review *MediaPlatformRefundOperatorNondeliveryReview, update bool) (*MediaAdmission, error) {
	query := tx
	if update {
		query = lockForUpdate(tx)
	}
	if supplier != nil {
		var admission MediaAdmission
		if err := query.Where("id = ? AND task_db_id = ? AND channel_id = ?", task.PrivateData.MediaAdmissionID, task.ID, task.ChannelId).First(&admission).Error; err != nil {
			return nil, err
		}
		if admission.State != MediaUnknown || admission.BillingState != "reserved" || admission.SendingAt <= 0 || common.GetTimestamp()-admission.SendingAt < 24*60*60 || admission.CapacityReleasedAt <= 0 || admission.ProviderTerminal || admission.CreateRejection != "" {
			return nil, ErrMediaPlatformRefundConflict
		}
		var pool MediaPool
		// A locking GORM chain is a mutable statement. Start this second
		// table read from the transaction, not the executed admission query.
		poolQuery := tx
		if update {
			poolQuery = lockForUpdate(tx)
		}
		if err := poolQuery.Where("id = ? AND media_kind = ? AND identity_digest = ?", admission.PoolID, MediaImage, mediaIdentityDigest(task.PrivateData.Key, MediaImage)).First(&pool).Error; err != nil {
			return nil, ErrMediaPlatformRefundConflict
		}
		return &admission, nil
	}
	if review != nil {
		if _, err := mediaPlatformRefundNondeliveryReviewSHA(task, review); err != nil {
			return nil, err
		}
		var admission H3Admission
		if err := query.Where("id = ? AND task_db_id = ? AND channel_id = ?", task.PrivateData.H3AdmissionID, task.ID, task.ChannelId).First(&admission).Error; err != nil {
			return nil, err
		}
		if admission.State != H3Unknown || admission.BillingState != "reserved" || admission.SendingAt <= 0 || admission.SendingAt > review.ReviewedAt || review.ReviewedAt-admission.SendingAt < 24*60*60 || admission.CapacityReleasedAt <= 0 {
			return nil, ErrMediaPlatformRefundConflict
		}
	}
	return nil, nil
}

func mediaPlatformRefundVerifyImageClosure(tx *gorm.DB, task *Task, input MediaPlatformRefundInput, update bool) error {
	if input.SupplierHistoryProof == nil {
		return nil
	}
	var admission MediaAdmission
	query := tx
	if update {
		query = lockForUpdate(tx)
	}
	if err := query.Where("id = ? AND task_db_id = ? AND channel_id = ?", task.PrivateData.MediaAdmissionID, task.ID, task.ChannelId).First(&admission).Error; err != nil {
		return err
	}
	if task.Status != TaskStatusFailure || admission.State != MediaReleased || admission.BillingState != "refunded" || admission.SendingAt <= 0 || admission.CapacityReleasedAt <= 0 || admission.ProviderTerminal || admission.CreateRejection != "" {
		return ErrMediaPlatformRefundConflict
	}
	return nil
}

func mediaPlatformRefundOriginalFundingEvent(tx *gorm.DB, request *WalletFundingRequest) error {
	var events []WalletFundingEvent
	if err := tx.Where("funding_request_id = ?", request.ID).Limit(2).Find(&events).Error; err != nil {
		return err
	}
	if len(events) != 1 {
		return ErrMediaPlatformRefundConflict
	}
	e := events[0]
	if e.ID != request.LastEventID || e.UserID != request.UserID || e.RequestID != request.RequestID || e.Purpose != request.Purpose || e.Operation != "target" || e.DeltaQuota != request.Quota || e.TargetQuota != request.Quota || e.DeltaQuota <= 0 || e.UnknownQuota != 0 || e.CashUnknownQuota != 0 {
		return ErrMediaPlatformRefundConflict
	}
	return nil
}

// The log is accounting evidence for the original early return only. It is
// never evidence of a supplier's rejection, delivery or terminal status.
func mediaPlatformRefundLogEvidence(ctx context.Context, task *Task) (MediaPlatformRefundAccountingEvidence, error) {
	return mediaPlatformRefundLogEvidenceDB(ctx, LOG_DB, task)
}

// A historical untyped 402 is not proof of supplier rejection. It can only
// support a separately authorized platform return when the complete original
// response is pinned to the original request, route, credential and plugin,
// with its provider request UUID also present on the original zero-charge log.
// Never reconstruct its missing error type or route it through automatic
// rejection settlement; a typed refusal belongs to the normal H3 recovery path.
func mediaPlatformRefund402ObservationSHA(task *Task, log *Log) (string, error) {
	if task == nil || log == nil {
		return "", ErrMediaPlatformRefundConflict
	}
	observation := task.PrivateData.H3CreateObservation
	if !validH3CreateObservation(task, observation) || observation.HTTPStatus != 402 ||
		!observation.BodyComplete || observation.BodyBytes <= 0 || observation.BodyBytes > 4096 ||
		!validMediaPlatformRefundOperation(observation.ProviderRequestID) || log.UpstreamRequestId != observation.ProviderRequestID || log.Quota != 0 ||
		observation.UpstreamTaskID != "" || observation.RejectionCode != "" || observation.ErrorType != "" || observation.ErrorHTTPCode != 0 ||
		task.PrivateData.Execution.RequestID != task.PrivateData.FundingRequestId || task.PrivateData.BillingSource != "wallet" ||
		task.PrivateData.UpstreamTaskID != "" || task.PrivateData.ResultURL != "" || task.PrivateData.H3CreateRejection != nil || task.PrivateData.ResultDiscarded ||
		!noCreatePayload(task.Data) || !noCreatePayload(task.PrivateData.PluginState) {
		return "", ErrMediaPlatformRefundConflict
	}
	return mediaPlatformRefundHash(observation)
}

func mediaPlatformRefundLogEvidenceDB(ctx context.Context, logDB *gorm.DB, task *Task) (MediaPlatformRefundAccountingEvidence, error) {
	return mediaPlatformRefundLogEvidenceWithProofsDB(ctx, logDB, task, nil, nil)
}

func mediaPlatformRefundLogEvidenceWithProofsDB(ctx context.Context, logDB *gorm.DB, task *Task, supplier *MediaPlatformRefundSupplierHistoryProof, review *MediaPlatformRefundOperatorNondeliveryReview) (MediaPlatformRefundAccountingEvidence, error) {
	e := MediaPlatformRefundAccountingEvidence{TaskDBID: task.ID, TaskID: task.TaskID, FundingRequestID: task.PrivateData.FundingRequestId}
	if logDB == nil || supplier != nil && review != nil || task.PrivateData.Execution == nil || task.PrivateData.Execution.RequestID == "" {
		return e, ErrMediaPlatformRefundConflict
	}
	e.ExecutionRequestID = task.PrivateData.Execution.RequestID
	// Search also by task ID so a different local request ID cannot hide a
	// consumption/refund. This bounded LIKE is only an operator diagnostic;
	// exact JSON task identity is checked below, never a substring authority.
	var logs []Log
	if err := logDB.WithContext(ctx).Where("user_id = ? AND type IN ? AND (request_id IN ? OR other LIKE ?)", task.UserId, []int{LogTypeError, LogTypeConsume, LogTypeRefund}, []string{e.ExecutionRequestID, e.FundingRequestID}, "%"+task.TaskID+"%").Order("id ASC").Limit(257).Find(&logs).Error; err != nil {
		return e, err
	}
	if len(logs) > 256 {
		return e, ErrMediaPlatformRefundConflict
	}
	originalErrorCount := 0
	for _, l := range logs {
		var other struct {
			TaskID     string            `json:"task_id"`
			ErrorCode  string            `json:"error_code"`
			StatusCode common.RawMessage `json:"status_code"`
		}
		if l.Other != "" {
			if err := common.Unmarshal([]byte(l.Other), &other); err != nil {
				return e, ErrMediaPlatformRefundConflict
			}
		}
		byRequest := l.RequestId == e.ExecutionRequestID || l.RequestId == e.FundingRequestID
		if !byRequest && other.TaskID != task.TaskID {
			continue
		}
		if l.Type == LogTypeConsume {
			e.ConsumeLogCount++
			continue
		}
		if l.Type == LogTypeRefund {
			e.RefundLogCount++
			continue
		}
		originalError := l.RequestId == e.ExecutionRequestID && other.TaskID == task.TaskID && l.ChannelId == task.ChannelId && l.TokenId == task.PrivateData.TokenId && l.ModelName == task.Properties.OriginModelName
		if originalError {
			originalErrorCount++
		}
		status := strings.TrimSpace(string(other.StatusCode))
		status400 := status == "400" || status == `"400"`
		status402 := status == "402" || status == `"402"`
		status502 := status == "502" || status == `"502"`
		if supplier != nil && originalError && other.ErrorCode == "image_submission_unconfirmed" && status502 {
			if e.OriginalErrorLogID != 0 {
				return e, ErrMediaPlatformRefundConflict
			}
			digest, err := mediaPlatformRefundSupplierHistorySHA(task, &l, supplier)
			if err != nil {
				return e, err
			}
			e.OriginalErrorLogID, e.OriginalErrorCode, e.OriginalHTTPStatus, e.SupplierHistoryProofSHA256 = l.Id, other.ErrorCode, 502, digest
		} else if supplier == nil && review == nil && originalError && other.ErrorCode == "fail_to_fetch_task" && (status400 || status402) {
			if e.OriginalErrorLogID != 0 {
				return e, ErrMediaPlatformRefundConflict
			}
			e.OriginalErrorLogID, e.OriginalErrorCode, e.OriginalHTTPStatus = l.Id, other.ErrorCode, 400
			if status402 {
				observationSHA, err := mediaPlatformRefund402ObservationSHA(task, &l)
				if err != nil {
					return e, err
				}
				e.OriginalHTTPStatus, e.OriginalCreateObservationSHA256 = 402, observationSHA
			}
		}
	}
	if e.ConsumeLogCount != 0 || e.RefundLogCount != 0 {
		return e, ErrMediaPlatformRefundConflict
	}
	if review != nil {
		digest, err := mediaPlatformRefundNondeliveryReviewSHA(task, review)
		if err != nil {
			return e, err
		}
		e.OriginalErrorCode, e.OperatorNondeliveryReviewSHA256 = "platform_nondelivery_advance", digest
		return e, nil
	}
	if e.OriginalErrorLogID == 0 || (e.OriginalHTTPStatus == 402 || supplier != nil) && originalErrorCount != 1 {
		return e, ErrMediaPlatformRefundConflict
	}
	return e, nil
}

// Inspect performs no writes, locks, migration or token/cache access. It is
// suitable for a read-only DB login. Apply rechecks every frozen fact under
// the original user's transaction lock; this preview grants no authority.
func InspectMediaPlatformRefund(ctx context.Context, userID int, taskDBIDs []int64, authorizationSHA256, operationID string) (*MediaPlatformRefundInspection, error) {
	return InspectMediaPlatformRefundWithProofs(ctx, userID, taskDBIDs, authorizationSHA256, operationID, nil, nil)
}

func InspectMediaPlatformRefundWithProofs(ctx context.Context, userID int, taskDBIDs []int64, authorizationSHA256, operationID string, supplier *MediaPlatformRefundSupplierHistoryProof, review *MediaPlatformRefundOperatorNondeliveryReview) (*MediaPlatformRefundInspection, error) {
	if userID <= 0 || !mediaPlatformRefundDigest.MatchString(authorizationSHA256) || !validMediaPlatformRefundOperation(operationID) || len(taskDBIDs) == 0 || len(taskDBIDs) > 32 || supplier != nil && review != nil || (supplier != nil || review != nil) && len(taskDBIDs) != 1 {
		return nil, ErrMediaPlatformRefundConflict
	}
	ids := append([]int64(nil), taskDBIDs...)
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for i, id := range ids {
		if id <= 0 || i > 0 && ids[i-1] == id {
			return nil, ErrMediaPlatformRefundConflict
		}
	}
	result := &MediaPlatformRefundInspection{}
	inspect := func(tx *gorm.DB) error {
		for _, id := range ids {
			var task Task
			if err := tx.Where("id = ? AND user_id = ?", id, userID).First(&task).Error; err != nil {
				return err
			}
			if !mediaPlatformRefundEligibleTask(&task, supplier, review) {
				return ErrMediaPlatformRefundConflict
			}
			if _, err := mediaPlatformRefundProofAdmission(tx, &task, supplier, review, false); err != nil {
				return err
			}
			var request WalletFundingRequest
			if err := tx.Where("user_id = ? AND request_id = ? AND purpose = ?", userID, task.PrivateData.FundingRequestId, "relay").First(&request).Error; err != nil {
				return err
			}
			if request.Quota != int64(task.Quota) || request.LegacyBaselineImported || request.PlatformRefundReceiptID != 0 || request.ChannelID != task.ChannelId || (supplier != nil || review != nil) && request.ModelName != task.Properties.OriginModelName {
				return ErrMediaPlatformRefundConflict
			}
			if err := mediaPlatformRefundOriginalFundingEvent(tx, &request); err != nil {
				return err
			}
			// Do not reuse walletFundingAmounts here: its transaction-side
			// allocations/lot reads intentionally lock. Inspect is pure SELECT.
			amounts := WalletFundingAmounts{EventID: request.LastEventID, KnownCashRevenueCNY: decimal.Zero}
			var token Token
			if err := tx.Where("id = ? AND user_id = ?", task.PrivateData.TokenId, userID).First(&token).Error; err != nil {
				return err
			}
			if token.UsedQuota < task.Quota {
				return ErrMediaPlatformRefundConflict
			}
			var allocations []WalletFundingAllocation
			if err := tx.Where("funding_request_id = ? AND quota > 0", request.ID).Order("id ASC").Find(&allocations).Error; err != nil {
				return err
			}
			frozen := make([]MediaPlatformRefundAllocation, 0, len(allocations))
			for _, a := range allocations {
				var lot WalletFundingLot
				if err := tx.Where("id = ? AND user_id = ?", a.LotID, userID).First(&lot).Error; err != nil {
					return err
				}
				frozen = append(frozen, MediaPlatformRefundAllocation{a.ID, lot.ID, a.Quota, a.CashCNY, lot.Source, lot.CashKnown})
				if a.Quota <= 0 || a.Quota > request.Quota-amounts.Quota || !lot.CashKnown {
					return ErrMediaPlatformRefundConflict
				}
				cash, err := walletFundingCash(a.CashCNY)
				if err != nil {
					return err
				}
				amounts.Quota += a.Quota
				switch lot.Source {
				case WalletFundingPaid:
					amounts.PaidQuota += a.Quota
				case WalletFundingGift:
					amounts.GiftQuota += a.Quota
				default:
					return ErrMediaPlatformRefundConflict
				}
				amounts.KnownCashRevenueCNY = amounts.KnownCashRevenueCNY.Add(cash)
			}
			if amounts.Quota != request.Quota {
				return ErrMediaPlatformRefundConflict
			}
			allocationSHA, err := MediaPlatformRefundAllocationsSHA256(frozen)
			if err != nil {
				return err
			}
			identitySHA, err := MediaPlatformRefundTaskIdentitySHA256(&task)
			if err != nil {
				return err
			}
			logDB := LOG_DB
			if LOG_DB == DB {
				logDB = tx
			}
			evidence, err := mediaPlatformRefundLogEvidenceWithProofsDB(ctx, logDB, &task, supplier, review)
			if err != nil {
				return err
			}
			if evidence.OriginalHTTPStatus == 402 && (amounts.PaidQuota != int64(task.Quota) || amounts.GiftQuota != 0 || !amounts.KnownCashRevenueCNY.IsPositive()) {
				return ErrMediaPlatformRefundConflict
			}
			evidenceSHA, err := mediaPlatformRefundHash(evidence)
			if err != nil {
				return err
			}
			keySHA := sha256.Sum256([]byte(token.Key))
			zero, quota := int64(0), int64(task.Quota)
			result.Inputs = append(result.Inputs, MediaPlatformRefundInput{TaskDBID: task.ID, TaskID: task.TaskID, UserID: userID, TokenID: token.Id, ChannelID: task.ChannelId, FundingRequestID: request.RequestID, Purpose: "relay", OperationID: operationID, AuthorizationSHA256: authorizationSHA256, ExpectedTaskIdentitySHA256: identitySHA, ExpectedTokenKeySHA256: hex.EncodeToString(keySHA[:]), ExpectedAllocationsSHA256: allocationSHA, ExpectedLogEvidenceSHA256: evidenceSHA, ExpectedQuota: task.Quota, ExpectedPaidQuota: amounts.PaidQuota, ExpectedGiftQuota: amounts.GiftQuota, ExpectedUnknownQuota: amounts.UnknownQuota, ExpectedCashCNY: amounts.KnownCashRevenueCNY.String(), ExpectedOriginalFundingEventID: request.LastEventID, Accounting: MediaPlatformRefundAccounting{&quota, &quota, &zero, &zero}})
			if supplier != nil {
				frozen := *supplier
				result.Inputs[len(result.Inputs)-1].SupplierHistoryProof = &frozen
			}
			if review != nil {
				frozen := *review
				result.Inputs[len(result.Inputs)-1].OperatorNondeliveryReview = &frozen
			}
			result.Evidence = append(result.Evidence, evidence)
		}
		return nil
	}
	var err error
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		// BEGIN IMMEDIATE in the normal SQLite DSN would take an empty
		// writer lock; inspect is advisory and Apply rechecks its fingerprints.
		err = inspect(DB.WithContext(ctx))
	} else {
		err = DB.WithContext(ctx).Transaction(inspect, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	}
	return result, err
}

func ListMediaPlatformRefunds(ctx context.Context, userID int, taskDBIDs []int64, operationID string) ([]MediaPlatformRefund, error) {
	if userID <= 0 || len(taskDBIDs) == 0 || len(taskDBIDs) > 32 || !validMediaPlatformRefundOperation(operationID) {
		return nil, ErrMediaPlatformRefundConflict
	}
	var receipts []MediaPlatformRefund
	err := DB.WithContext(ctx).Where("user_id = ? AND task_db_id IN ? AND operation_id = ?", userID, taskDBIDs, operationID).Order("task_db_id ASC").Find(&receipts).Error
	return receipts, err
}

// VerifyMediaPlatformRefundReceipts is read-only and never reapplies a refund.
// It supports a separately journaled cache invalidation after a committed
// operator transaction (including recovery from an uncertain CLI response).
func VerifyMediaPlatformRefundReceipts(ctx context.Context, inputs []MediaPlatformRefundInput) ([]MediaPlatformRefund, error) {
	if len(inputs) == 0 || len(inputs) > 32 {
		return nil, ErrMediaPlatformRefundConflict
	}
	var receipts []MediaPlatformRefund
	verify := func(tx *gorm.DB) error {
		seen := map[int64]bool{}
		for _, input := range inputs {
			if input.TaskDBID <= 0 || seen[input.TaskDBID] || input.UserID != inputs[0].UserID || input.OperationID != inputs[0].OperationID || input.ManifestSHA256 != inputs[0].ManifestSHA256 || input.AuthorizationSHA256 != inputs[0].AuthorizationSHA256 {
				return ErrMediaPlatformRefundConflict
			}
			seen[input.TaskDBID] = true
			hash, err := mediaPlatformRefundHash(input)
			if err != nil {
				return err
			}
			var r MediaPlatformRefund
			if err := tx.Where("task_db_id = ? AND task_id = ? AND user_id = ?", input.TaskDBID, input.TaskID, input.UserID).First(&r).Error; err != nil {
				return err
			}
			if r.InputSHA256 != hash || r.OperationID != input.OperationID || r.ManifestSHA256 != input.ManifestSHA256 || r.AuthorizationSHA256 != input.AuthorizationSHA256 || r.Resolution != MediaPlatformUndeliveredRefunded || r.RefundEventID <= 0 {
				return ErrMediaPlatformRefundConflict
			}
			var request WalletFundingRequest
			if err := tx.Where("id = ? AND user_id = ? AND request_id = ? AND purpose = ?", r.FundingRequestRowID, input.UserID, input.FundingRequestID, input.Purpose).First(&request).Error; err != nil {
				return err
			}
			if request.Quota != 0 || request.PlatformRefundReceiptID != r.ID || request.LastEventID != r.RefundEventID {
				return ErrMediaPlatformRefundConflict
			}
			var task Task
			if err := tx.Where("id = ? AND task_id = ? AND user_id = ?", input.TaskDBID, input.TaskID, input.UserID).First(&task).Error; err != nil {
				return err
			}
			if task.Quota != 0 {
				return ErrMediaPlatformRefundConflict
			}
			if err := mediaPlatformRefundVerifyImageClosure(tx, &task, input, false); err != nil {
				return err
			}
			var event WalletFundingEvent
			if err := tx.Where("id = ? AND funding_request_id = ? AND user_id = ?", r.RefundEventID, request.ID, input.UserID).First(&event).Error; err != nil {
				return err
			}
			cash, err := decimal.NewFromString(event.KnownCashRevenueCNY)
			if err != nil {
				return err
			}
			originalCash, err := walletFundingCash(r.OriginalCashCNY)
			if err != nil {
				return err
			}
			if event.TargetQuota != 0 || event.Operation != "target" || event.RequestID != r.FundingRequestID || event.Purpose != r.Purpose || event.DeltaQuota != -r.OriginalQuota || event.PaidQuota != -r.OriginalPaidQuota || event.GiftQuota != -r.OriginalGiftQuota || event.UnknownQuota != 0 || event.CashUnknownQuota != 0 || !cash.Equal(originalCash.Neg()) {
				return ErrMediaPlatformRefundConflict
			}
			var count int64
			if err := tx.Model(&WalletFundingAllocation{}).Where("funding_request_id = ? AND quota <> 0", request.ID).Count(&count).Error; err != nil {
				return err
			}
			if count != 0 {
				return ErrMediaPlatformRefundConflict
			}
			receipts = append(receipts, r)
		}
		return nil
	}
	var err error
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		err = verify(DB.WithContext(ctx))
	} else {
		err = DB.WithContext(ctx).Transaction(verify, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	}
	return receipts, err
}

func mediaPlatformRefundHash(value any) (string, error) {
	raw, err := common.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// This digest contains no exported private bytes or credential values. It
// binds original task provenance, data and references without making a copy.
func MediaPlatformRefundTaskIdentitySHA256(task *Task) (string, error) {
	if task == nil {
		return "", ErrMediaPlatformRefundConflict
	}
	return mediaPlatformRefundHash(struct {
		ID         int64
		TaskID     string
		UserID     int
		ChannelID  int
		Platform   string
		Properties Properties
		Private    TaskPrivateData
		Data       common.RawMessage
	}{task.ID, task.TaskID, task.UserId, task.ChannelId, string(task.Platform), task.Properties, task.PrivateData, task.Data})
}

func MediaPlatformRefundAllocationsSHA256(allocations []MediaPlatformRefundAllocation) (string, error) {
	ordered := append([]MediaPlatformRefundAllocation(nil), allocations...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	for i := range ordered {
		cash, err := walletFundingCash(ordered[i].CashCNY)
		if err != nil || ordered[i].Quota <= 0 || ordered[i].ID <= 0 || ordered[i].LotID <= 0 || !ordered[i].CashKnown {
			return "", ErrMediaPlatformRefundConflict
		}
		ordered[i].CashCNY = cash.String()
		if i > 0 && ordered[i-1].ID == ordered[i].ID {
			return "", ErrMediaPlatformRefundConflict
		}
	}
	return mediaPlatformRefundHash(ordered)
}

// ApplyMediaPlatformRefund is an operator-only model API. The caller owns the
// frozen human authorization and manifest; no public administration route is
// introduced. Any error rolls back the receipt, wallet, token and task marker.
func ApplyMediaPlatformRefund(ctx context.Context, input MediaPlatformRefundInput) (*MediaPlatformRefundResult, error) {
	a := input.Accounting
	if input.SupplierHistoryProof != nil && input.OperatorNondeliveryReview != nil || input.TaskDBID <= 0 || input.TaskID == "" || input.UserID <= 0 || input.TokenID <= 0 || input.ChannelID <= 0 ||
		input.Purpose != "relay" || !validMediaPlatformRefundOperation(input.OperationID) || validateWalletFundingIdentity(input.FundingRequestID, input.Purpose) != nil ||
		input.ExpectedQuota <= 0 || input.ExpectedQuota > common.MaxWalletQuota || input.ExpectedOriginalFundingEventID <= 0 ||
		!mediaPlatformRefundDigest.MatchString(input.AuthorizationSHA256) || !mediaPlatformRefundDigest.MatchString(input.ManifestSHA256) ||
		!mediaPlatformRefundDigest.MatchString(input.ExpectedTaskIdentitySHA256) || !mediaPlatformRefundDigest.MatchString(input.ExpectedTokenKeySHA256) || !mediaPlatformRefundDigest.MatchString(input.ExpectedAllocationsSHA256) || !mediaPlatformRefundDigest.MatchString(input.ExpectedLogEvidenceSHA256) ||
		a.TokenRemainQuotaRefund == nil || a.TokenUsedQuotaReversal == nil || a.UserUsedQuotaReversal == nil || a.ChannelUsedQuotaReversal == nil {
		return nil, ErrMediaPlatformRefundConflict
	}
	if *a.TokenRemainQuotaRefund != int64(input.ExpectedQuota) || *a.TokenUsedQuotaReversal != int64(input.ExpectedQuota) ||
		*a.UserUsedQuotaReversal != 0 || *a.ChannelUsedQuotaReversal != 0 {
		return nil, ErrMediaPlatformRefundConflict
	}
	expectedCash, err := walletFundingCash(input.ExpectedCashCNY)
	if err != nil || input.ExpectedPaidQuota < 0 || input.ExpectedGiftQuota < 0 || input.ExpectedUnknownQuota != 0 ||
		input.ExpectedPaidQuota > int64(input.ExpectedQuota) || input.ExpectedGiftQuota > int64(input.ExpectedQuota) || input.ExpectedPaidQuota+input.ExpectedGiftQuota != int64(input.ExpectedQuota) {
		return nil, ErrMediaPlatformRefundConflict
	}
	inputHash, err := mediaPlatformRefundHash(input)
	if err != nil {
		return nil, err
	}
	result := &MediaPlatformRefundResult{}
	err = DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if input.SupplierHistoryProof != nil {
			// Normal media writers take this serialization row before admission
			// and task locks. The standalone operator does not run InitDB, so
			// quote the existing option's reserved key through GORM rather than
			// relying on InitDB's package-global column strings. Never create
			// or replace a policy as a side effect of an operator refund.
			policyKey := clause.Eq{Column: clause.Column{Name: "key"}, Value: MediaConcurrencyOption}
			locked := tx.Model(&Option{}).Where(policyKey).UpdateColumn("value", gorm.Expr("?", clause.Column{Name: "value"}))
			if locked.Error != nil {
				return locked.Error
			}
			if locked.RowsAffected > 1 {
				return ErrMediaPlatformRefundConflict
			}
			// MySQL may report zero changed rows for the no-op update. A
			// separate current read distinguishes that from a missing policy.
			var policy Option
			if err := lockForUpdate(tx).Where(policyKey).First(&policy).Error; err != nil {
				return err
			}
		}
		user, err := walletFundingUserForUpdate(tx, input.UserID)
		if err != nil {
			return err
		}
		var request WalletFundingRequest
		if err = lockForUpdate(tx).Where("user_id = ? AND request_id = ? AND purpose = ?", input.UserID, input.FundingRequestID, input.Purpose).First(&request).Error; err != nil {
			return err
		}
		var task Task
		if err = lockForUpdate(tx).Where("id = ? AND task_id = ? AND user_id = ?", input.TaskDBID, input.TaskID, input.UserID).First(&task).Error; err != nil {
			return err
		}
		receipt := MediaPlatformRefund{TaskDBID: task.ID, TaskID: task.TaskID, UserID: input.UserID, TokenID: input.TokenID, ChannelID: input.ChannelID,
			FundingRequestRowID: request.ID, FundingRequestID: request.RequestID, Purpose: request.Purpose, Resolution: MediaPlatformUndeliveredRefunded,
			OperationID: input.OperationID, AuthorizationSHA256: input.AuthorizationSHA256, ManifestSHA256: input.ManifestSHA256, InputSHA256: inputHash,
			OriginalTaskIdentitySHA256: input.ExpectedTaskIdentitySHA256, OriginalTokenKeySHA256: input.ExpectedTokenKeySHA256, OriginalAllocationsSHA256: input.ExpectedAllocationsSHA256,
			OriginalLogEvidenceSHA256: input.ExpectedLogEvidenceSHA256,
			OriginalQuota:             int64(input.ExpectedQuota), OriginalPaidQuota: input.ExpectedPaidQuota, OriginalGiftQuota: input.ExpectedGiftQuota, OriginalUnknownQuota: input.ExpectedUnknownQuota, OriginalCashCNY: expectedCash.String(),
			OriginalFundingEventID: input.ExpectedOriginalFundingEventID, TokenRemainQuotaRefund: *a.TokenRemainQuotaRefund, TokenUsedQuotaReversal: *a.TokenUsedQuotaReversal,
			UserUsedQuotaReversal: *a.UserUsedQuotaReversal, ChannelUsedQuotaReversal: *a.ChannelUsedQuotaReversal, ProviderStatusAtRefund: string(TaskStatusUnknown), CreatedAt: common.GetTimestamp()}
		// Insert before a current read avoids missing-range gap locks on MySQL.
		created := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&receipt)
		if created.Error != nil {
			return created.Error
		}
		if created.RowsAffected == 0 {
			var original MediaPlatformRefund
			if err = lockForUpdate(tx).Where("task_db_id = ?", task.ID).First(&original).Error; err != nil {
				return err
			}
			if original.InputSHA256 != inputHash || original.FundingRequestRowID != request.ID || original.UserID != input.UserID || original.TaskID != input.TaskID ||
				original.RefundEventID <= 0 || request.PlatformRefundReceiptID != original.ID || request.Quota != 0 || task.Quota != 0 {
				return ErrMediaPlatformRefundConflict
			}
			var event WalletFundingEvent
			if err = lockForUpdate(tx).Where("id = ? AND funding_request_id = ? AND user_id = ?", original.RefundEventID, request.ID, input.UserID).First(&event).Error; err != nil {
				return err
			}
			cash, cashErr := decimal.NewFromString(event.KnownCashRevenueCNY)
			if cashErr != nil || !cash.Equal(expectedCash.Neg()) || request.LastEventID != original.RefundEventID || event.DeltaQuota != -original.OriginalQuota || event.TargetQuota != 0 || event.PaidQuota != -original.OriginalPaidQuota || event.GiftQuota != -original.OriginalGiftQuota || event.UnknownQuota != 0 || event.CashUnknownQuota != 0 {
				return ErrMediaPlatformRefundConflict
			}
			if err := mediaPlatformRefundVerifyImageClosure(tx, &task, input, true); err != nil {
				return err
			}
			result.Receipt = original
			return nil
		}
		logDB := LOG_DB
		if LOG_DB == DB {
			logDB = tx
		}
		evidence, err := mediaPlatformRefundLogEvidenceWithProofsDB(ctx, logDB, &task, input.SupplierHistoryProof, input.OperatorNondeliveryReview)
		if err != nil {
			return err
		}
		if evidence.OriginalHTTPStatus == 402 && (input.ExpectedPaidQuota != int64(input.ExpectedQuota) || input.ExpectedGiftQuota != 0 || !expectedCash.IsPositive()) {
			return ErrMediaPlatformRefundConflict
		}
		evidenceHash, err := mediaPlatformRefundHash(evidence)
		if err != nil || evidenceHash != input.ExpectedLogEvidenceSHA256 {
			return ErrMediaPlatformRefundConflict
		}
		identity, err := MediaPlatformRefundTaskIdentitySHA256(&task)
		if err != nil || identity != input.ExpectedTaskIdentitySHA256 || !mediaPlatformRefundEligibleTask(&task, input.SupplierHistoryProof, input.OperatorNondeliveryReview) || task.Quota != input.ExpectedQuota || task.ChannelId != input.ChannelID ||
			task.PrivateData.TokenId != input.TokenID || task.PrivateData.BillingSource != "wallet" || task.PrivateData.SubscriptionId != 0 || task.PrivateData.FundingRequestId != input.FundingRequestID ||
			task.PrivateData.UpstreamTaskID != "" || task.PrivateData.ResultURL != "" || task.PrivateData.H3CreateRejection != nil || request.Quota != int64(input.ExpectedQuota) || request.LastEventID != input.ExpectedOriginalFundingEventID || request.LegacyBaselineImported || request.PlatformRefundReceiptID != 0 {
			return ErrMediaPlatformRefundConflict
		}
		if request.ChannelID != input.ChannelID || (input.SupplierHistoryProof != nil || input.OperatorNondeliveryReview != nil) && request.ModelName != task.Properties.OriginModelName {
			return ErrMediaPlatformRefundConflict
		}
		mediaAdmission, err := mediaPlatformRefundProofAdmission(tx, &task, input.SupplierHistoryProof, input.OperatorNondeliveryReview, true)
		if err != nil {
			return err
		}
		if err := mediaPlatformRefundOriginalFundingEvent(tx, &request); err != nil {
			return err
		}
		var token Token
		if err = lockForUpdate(tx).Where("id = ? AND user_id = ?", input.TokenID, input.UserID).First(&token).Error; err != nil {
			return err
		}
		tokenHash := sha256.Sum256([]byte(token.Key))
		if hex.EncodeToString(tokenHash[:]) != input.ExpectedTokenKeySHA256 || token.UsedQuota < input.ExpectedQuota || int64(token.RemainQuota) < -common.MaxWalletQuota || int64(token.RemainQuota) > common.MaxWalletQuota-int64(input.ExpectedQuota) || int64(user.UsedQuota) < *a.UserUsedQuotaReversal {
			return ErrMediaPlatformRefundConflict
		}
		amounts, err := walletFundingAmounts(tx, &request)
		if err != nil || amounts.PaidQuota != input.ExpectedPaidQuota || amounts.GiftQuota != input.ExpectedGiftQuota || amounts.UnknownQuota != 0 || amounts.CashUnknownQuota != 0 || amounts.CashRevenueCNY == nil || !amounts.CashRevenueCNY.Equal(expectedCash) {
			return ErrMediaPlatformRefundConflict
		}
		var allocations []WalletFundingAllocation
		if err = lockForUpdate(tx).Where("funding_request_id = ? AND quota > 0", request.ID).Order("id ASC").Find(&allocations).Error; err != nil {
			return err
		}
		frozen := make([]MediaPlatformRefundAllocation, 0, len(allocations))
		for _, allocation := range allocations {
			var lot WalletFundingLot
			if err = lockForUpdate(tx).Where("id = ? AND user_id = ?", allocation.LotID, input.UserID).First(&lot).Error; err != nil {
				return err
			}
			frozen = append(frozen, MediaPlatformRefundAllocation{allocation.ID, lot.ID, allocation.Quota, allocation.CashCNY, lot.Source, lot.CashKnown})
		}
		digest, err := MediaPlatformRefundAllocationsSHA256(frozen)
		if err != nil || digest != input.ExpectedAllocationsSHA256 {
			return ErrMediaPlatformRefundConflict
		}
		raw, err := common.Marshal(frozen)
		if err != nil {
			return err
		}
		funding, err := ApplyWalletFundingTargetWithTx(tx, input.UserID, input.FundingRequestID, input.Purpose, 0, false)
		if err != nil {
			return err
		}
		if !funding.Applied || funding.Delta.Quota != -int64(input.ExpectedQuota) || funding.Delta.CashRevenueCNY == nil || !funding.Delta.CashRevenueCNY.Equal(expectedCash.Neg()) {
			return ErrMediaPlatformRefundConflict
		}
		if err = tx.Model(&Token{}).Where("id = ? AND user_id = ?", token.Id, user.Id).Updates(map[string]any{"remain_quota": gorm.Expr("remain_quota + ?", *a.TokenRemainQuotaRefund), "used_quota": gorm.Expr("used_quota - ?", *a.TokenUsedQuotaReversal)}).Error; err != nil {
			return err
		}
		if *a.UserUsedQuotaReversal > 0 {
			if err = tx.Model(&User{}).Where("id = ?", user.Id).Update("used_quota", gorm.Expr("used_quota - ?", *a.UserUsedQuotaReversal)).Error; err != nil {
				return err
			}
		}
		if *a.ChannelUsedQuotaReversal > 0 {
			updated := tx.Model(&Channel{}).Where("id = ? AND used_quota >= ?", input.ChannelID, *a.ChannelUsedQuotaReversal).Update("used_quota", gorm.Expr("used_quota - ?", *a.ChannelUsedQuotaReversal))
			if updated.Error != nil {
				return updated.Error
			}
			if updated.RowsAffected != 1 {
				return ErrMediaPlatformRefundConflict
			}
		}
		receipt.OriginalAllocationsJSON, receipt.RefundEventID = LongText(raw), funding.EventID
		if err = tx.Model(&receipt).Select("original_allocations_json", "refund_event_id").Updates(&receipt).Error; err != nil {
			return err
		}
		if err = tx.Model(&request).Update("platform_refund_receipt_id", receipt.ID).Error; err != nil {
			return err
		}
		if mediaAdmission != nil {
			updated := tx.Model(&Task{}).Where("id = ? AND user_id = ? AND status = ? AND quota = ?", task.ID, user.Id, TaskStatusUnknown, input.ExpectedQuota).
				Updates(map[string]any{"quota": 0, "status": TaskStatusFailure, "progress": "100%", "finish_time": common.GetTimestamp()})
			if updated.Error != nil {
				return updated.Error
			}
			if updated.RowsAffected != 1 {
				return ErrMediaPlatformRefundConflict
			}
			if err = tx.Model(&MediaAdmission{}).Where("id = ?", mediaAdmission.ID).Update("billing_state", "refunded").Error; err != nil {
				return err
			}
			// Retain the original sending fence and ProviderTerminal=false:
			// this is historical failed-create evidence, not a vendor task.
			if err = releaseMediaAdmission(tx, mediaAdmission); err != nil {
				return err
			}
		} else {
			if err = tx.Model(&Task{}).Where("id = ? AND user_id = ? AND quota = ?", task.ID, user.Id, input.ExpectedQuota).Update("quota", 0).Error; err != nil {
				return err
			}
			if input.OperatorNondeliveryReview != nil {
				if err = tx.Model(&H3Admission{}).Where("id = ? AND task_db_id = ?", task.PrivateData.H3AdmissionID, task.ID).Update("billing_state", "refunded").Error; err != nil {
					return err
				}
			}
		}
		result.Applied, result.Receipt = true, receipt
		return nil
	})
	if err != nil {
		return nil, err
	}
	InvalidateWalletFundingCache(input.UserID)
	// Cache invalidation is post-commit only. A failure cannot invalidate the
	// persisted receipt or cause a caller to repeat the financial mutation.
	if err := InvalidateUserTokensCache(input.UserID); err != nil {
		common.SysError(common.LogText("platform refund committed; token cache invalidation failed for user %d: %s", input.UserID, err.Error()))
	}
	return result, nil
}

// MediaPlatformRefundForTask is financial metadata only, never a generation
// permission or proof of supplier failure.
func MediaPlatformRefundForTask(ctx context.Context, task *Task) (*MediaPlatformRefund, error) {
	if task == nil || task.ID <= 0 || task.UserId <= 0 || !IsH3Task(task) {
		return nil, nil
	}
	var receipt MediaPlatformRefund
	err := DB.WithContext(ctx).Where("task_db_id = ? AND task_id = ? AND user_id = ?", task.ID, task.TaskID, task.UserId).First(&receipt).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &receipt, err
}

// Called before taking task/admission locks. Every guarded writer and platform
// resolution serializes on the same original user, then reads closure using a
// current read so an older MySQL REPEATABLE READ snapshot cannot hide it.
func protectMediaPlatformRefundTaskWrite(tx *gorm.DB, task *Task) (bool, error) {
	if task.ID <= 0 {
		return false, nil
	}
	// The persisted origin, rather than a mutable polling snapshot, decides
	// whether this is H3. This first read takes no task lock before the user.
	var original Task
	if err := tx.Where("id = ?", task.ID).First(&original).Error; err != nil {
		return false, err
	}
	if !IsH3Task(&original) && !IsH3Task(task) {
		return false, nil
	}
	if _, err := walletFundingUserForUpdate(tx, original.UserId); err != nil {
		return false, err
	}
	if original.UserId != task.UserId {
		return false, ErrMediaPlatformRefundConflict
	}
	if original.PrivateData.FundingRequestId == "" {
		return false, nil
	}
	var request WalletFundingRequest
	if err := lockForUpdate(tx).Where("user_id = ? AND request_id = ? AND purpose = ?", original.UserId, original.PrivateData.FundingRequestId, "relay").First(&request).Error; err != nil {
		return false, err
	}
	if request.PlatformRefundReceiptID == 0 {
		return false, nil
	}
	var receipt MediaPlatformRefund
	err := lockForUpdate(tx).Where("id = ? AND task_db_id = ?", request.PlatformRefundReceiptID, task.ID).First(&receipt).Error
	if err != nil {
		return false, err
	}
	if receipt.UserID != task.UserId || receipt.TaskID != task.TaskID || receipt.TokenID != task.PrivateData.TokenId || receipt.ChannelID != task.ChannelId || receipt.FundingRequestID != task.PrivateData.FundingRequestId || receipt.RefundEventID <= 0 {
		return false, ErrMediaPlatformRefundConflict
	}
	task.Quota = 0
	return true, nil
}
