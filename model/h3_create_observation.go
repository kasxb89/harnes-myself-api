package model

import (
	"context"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

const H3AuthRejectedCode = "h3_upstream_auth_rejected"
const H3BalanceRejectedCode = "h3_upstream_balance_rejected"
const H3BalanceRejectedMessage = "Upstream account balance is insufficient"

// H3CreateObservation is private, host-owned evidence of one original create
// response. A hash and bounded typed identities preserve correlation without
// retaining arbitrary supplier text, prompts, material URLs or credentials.
type H3CreateObservation struct {
	SchemaVersion     int    `json:"schema_version"`
	TaskID            string `json:"task_id"`
	RequestID         string `json:"request_id"`
	ChannelID         int    `json:"channel_id"`
	RouteDigest       string `json:"route_digest"`
	CredentialDigest  string `json:"credential_digest"`
	PluginVersion     string `json:"plugin_version"`
	PluginSourceHash  string `json:"plugin_source_hash"`
	PluginGeneration  uint64 `json:"plugin_generation"`
	URL               string `json:"url"`
	Method            string `json:"method"`
	HTTPStatus        int    `json:"http_status"`
	ReceivedAt        int64  `json:"received_at"`
	BodyBytes         int64  `json:"body_bytes"`
	BodySHA256        string `json:"body_sha256"`
	BodyComplete      bool   `json:"body_complete"`
	ProviderRequestID string `json:"provider_request_id,omitempty"`
	UpstreamTaskID    string `json:"upstream_task_id,omitempty"`
	RejectionCode     string `json:"rejection_code,omitempty"`
	ErrorType         string `json:"error_type,omitempty"`
	ErrorHTTPCode     int    `json:"error_http_code,omitempty"`
}

var h3ObservationSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// H3 writers serialize original-wallet closure before reading a task. SQLite
// must acquire its write lock first: upgrading two shared read snapshots is
// not made safe by its busy timeout or by a later task-status CAS.
func protectH3TaskWrite(tx *gorm.DB, task *Task) (bool, error) {
	if task == nil {
		return false, ErrH3AdmissionUnavailable
	}
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		if _, err := walletFundingUserForUpdate(tx, task.UserId); err != nil {
			return false, err
		}
	}
	return protectMediaPlatformRefundTaskWrite(tx, task)
}

func validH3ObservationURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return u.Scheme == "https" && (host == "metaso.cn" || host == "www.metaso.cn" || host == "api.metaso.cn") &&
		(u.Port() == "" || u.Port() == "443") && u.User == nil && u.RawQuery == "" && !u.ForceQuery &&
		u.Fragment == "" && u.RawFragment == "" && u.Path == "/api/minimax/v2/video_generation" && u.RawPath == ""
}

// RecoverH3CreateRejection resolves only a new, complete, original-bound
// refusal left behind by a crashed controller. The existing original wallet
// target and token adjustment commit with the task/admission outcome, so a
// second poll or a late original controller cannot return the same money twice.
// It never reconstructs a missing historical funding identity or subscribes a
// task to a new billing source.
func RecoverH3CreateRejection(ctx context.Context, task *Task) (bool, error) {
	if task == nil || task.PrivateData.H3CreateObservation == nil || !validH3CreateObservation(task, task.PrivateData.H3CreateObservation) ||
		task.PrivateData.H3CreateObservation.RejectionCode == "" || task.PrivateData.BillingSource != "wallet" ||
		task.PrivateData.SubscriptionId != 0 || task.PrivateData.TokenId <= 0 || task.PrivateData.FundingRequestId == "" {
		return false, nil
	}
	var handled, changed bool
	var recovered *Task
	err := DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		closed, err := protectH3TaskWrite(tx, task)
		if err != nil || closed {
			return err
		}
		var admission H3Admission
		if err := lockForUpdate(tx).Where("id = ?", task.PrivateData.H3AdmissionID).First(&admission).Error; err != nil {
			return err
		}
		if admission.ID != task.TaskID || admission.TaskDBID != task.ID || admission.ChannelID != task.ChannelId ||
			admission.SendingAt <= 0 || admission.SendingAt > time.Now().Unix()-120 ||
			(admission.State != H3Sending && admission.State != H3Unknown && admission.State != H3Released) {
			return nil
		}
		var current Task
		if err := lockForUpdate(tx).Where("id = ?", task.ID).First(&current).Error; err != nil {
			return err
		}
		if mergeH3ReceiptEvidence(&current, task) != nil || current.PrivateData.H3CreateObservation == nil ||
			!validH3CreateObservation(&current, current.PrivateData.H3CreateObservation) ||
			current.PrivateData.UpstreamTaskID != "" || current.PrivateData.H3CreateObservation.ReceivedAt < admission.SendingAt ||
			current.PrivateData.BillingSource != "wallet" || current.PrivateData.SubscriptionId != 0 ||
			(current.Status != TaskStatusUnknown && current.Status != TaskStatusFailure) {
			return nil
		}
		reason := "Upstream authentication rejected the video submission"
		switch current.PrivateData.H3CreateObservation.RejectionCode {
		case H3AuthRejectedCode:
			if !validH3AccountCreateObservation(&current) {
				return nil
			}
		case H3BalanceRejectedCode:
			if !validH3AccountCreateObservation(&current) {
				return nil
			}
			reason = H3BalanceRejectedMessage
		default:
			proof := current.PrivateData.H3CreateRejection
			if !validH3CreateRejection(&current, proof) {
				return nil
			}
			rejection, accepted := ParseH3MaterialRejectionBody([]byte(proof.Body))
			if !accepted || rejection.Code != current.PrivateData.H3CreateObservation.RejectionCode {
				return nil
			}
			reason = rejection.Message
		}
		var request WalletFundingRequest
		if err := lockForUpdate(tx).Where("user_id = ? AND request_id = ? AND purpose = ?", current.UserId, current.PrivateData.FundingRequestId, "relay").First(&request).Error; err != nil {
			return err
		}
		if request.UserID != current.UserId || request.RequestID != current.PrivateData.FundingRequestId || request.Purpose != "relay" ||
			request.IdentityHash != walletFundingIdentity(request.RequestID, "relay") || request.LegacyBaselineImported || request.PlatformRefundReceiptID != 0 ||
			request.ChannelID != current.ChannelId || request.ModelName != current.Properties.OriginModelName || request.InitialModelName != current.Properties.OriginModelName ||
			request.LastEventID <= 0 || request.Quota < 0 || request.Quota > common.MaxWalletQuota || current.Quota < 0 ||
			(request.Quota != 0 && request.Quota != int64(current.Quota)) {
			return nil
		}
		var last WalletFundingEvent
		// The locked request may point to a refund another recovery just
		// committed. MySQL REPEATABLE READ must not use the earlier origin
		// snapshot to look up that authoritative, newly committed event.
		if err := lockForUpdate(tx).Where("id = ? AND user_id = ? AND funding_request_id = ?", request.LastEventID, current.UserId, request.ID).First(&last).Error; err != nil {
			return err
		}
		if last.RequestID != request.RequestID || last.Purpose != "relay" || last.TargetQuota != request.Quota {
			return ErrWalletFundingInvariant
		}
		if admission.State == H3Released && admission.BillingState == "refunded" && current.Status == TaskStatusFailure && current.Quota == 0 && request.Quota == 0 {
			recovered = &current
			handled = true
			return nil
		}
		if admission.BillingState != "reserved" && admission.BillingState != "refund_pending" && admission.BillingState != "settlement_uncertain" {
			return nil
		}
		var token Token
		if err := lockForUpdate(tx).Where("id = ? AND user_id = ?", current.PrivateData.TokenId, current.UserId).First(&token).Error; err != nil {
			return err
		}
		if request.Quota > 0 && (int64(token.UsedQuota) < request.Quota || int64(token.RemainQuota) < -common.MaxWalletQuota ||
			int64(token.RemainQuota) > common.MaxWalletQuota-request.Quota) {
			return ErrWalletQuotaLimitExceeded
		}
		funding, err := ApplyWalletFundingTargetWithTx(tx, current.UserId, request.RequestID, "relay", 0, false)
		if err != nil {
			return err
		}
		if funding == nil || funding.AppliedDelta > 0 || int64(funding.AppliedDelta) != -request.Quota || funding.Total.Quota != 0 {
			return ErrWalletFundingInvariant
		}
		if funding.AppliedDelta != 0 {
			result := tx.Model(&Token{}).Where("id = ? AND user_id = ?", token.Id, current.UserId).Updates(map[string]any{
				"remain_quota":  gorm.Expr("remain_quota - ?", funding.AppliedDelta),
				"used_quota":    gorm.Expr("used_quota + ?", funding.AppliedDelta),
				"accessed_time": common.GetTimestamp(),
			})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return ErrWalletFundingInvariant
			}
		}
		if err := releaseH3Admission(tx, &admission); err != nil {
			return err
		}
		if err := tx.Model(&H3Admission{}).Where("id = ?", admission.ID).
			Updates(map[string]any{"billing_state": "refunded", "updated_at": time.Now().Unix()}).Error; err != nil {
			return err
		}
		result := tx.Model(&Task{}).Where("id = ? AND status = ?", current.ID, current.Status).Updates(map[string]any{
			"status": TaskStatusFailure, "quota": 0, "finish_time": time.Now().Unix(), "progress": "100%", "fail_reason": reason,
		})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrH3AdmissionUnavailable
		}
		current.Status, current.Quota, current.FinishTime, current.Progress, current.FailReason = TaskStatusFailure, 0, time.Now().Unix(), "100%", reason
		recovered = &current
		handled, changed = true, true
		return nil
	})
	if err != nil {
		return false, err
	}
	if recovered != nil {
		*task = *recovered
	}
	if changed {
		InvalidateWalletFundingCache(task.UserId)
		if err := InvalidateUserTokensCache(task.UserId); err != nil {
			common.SysError(fmt.Sprintf("failed to invalidate committed H3 rejection token cache for user %d: %v", task.UserId, err))
		}
	}
	return handled, nil
}

func validH3CreateObservation(task *Task, observation *H3CreateObservation) bool {
	if !IsH3Task(task) || observation == nil || observation.SchemaVersion != 1 ||
		observation.Method != "POST" || !validH3ObservationURL(observation.URL) ||
		observation.HTTPStatus < 100 || observation.HTTPStatus > 599 || observation.ReceivedAt <= 0 ||
		observation.BodyBytes < 0 || observation.BodyBytes > (1<<20)+1 || !h3ObservationSHA256.MatchString(observation.BodySHA256) ||
		observation.BodyComplete && observation.BodyBytes > 1<<20 ||
		task.PrivateData.H3AdmissionID != task.TaskID || observation.TaskID != task.TaskID || observation.ChannelID != task.ChannelId ||
		task.PrivateData.Key == "" || task.PrivateData.H3IdentityDigest != h3CredentialDigest(task.PrivateData.Key) ||
		observation.CredentialDigest != task.PrivateData.H3IdentityDigest || task.PrivateData.RouteDigest == "" ||
		observation.RouteDigest != task.PrivateData.RouteDigest || task.PrivateData.Execution == nil || task.PrivateData.Execution.TaskPlugin == nil {
		return false
	}
	execution, plugin := task.PrivateData.Execution, task.PrivateData.Execution.TaskPlugin
	if execution.RequestID == "" || observation.RequestID != execution.RequestID || plugin.Key != "hailuo" || plugin.APIVersion != 1 ||
		plugin.Generation == 0 || observation.PluginGeneration != plugin.Generation || observation.PluginVersion != plugin.Version ||
		!h3ObservationSHA256.MatchString(plugin.SourceHash) || observation.PluginSourceHash != plugin.SourceHash ||
		observation.ProviderRequestID != "" && !h3ProviderRequestID.MatchString(observation.ProviderRequestID) {
		return false
	}
	if observation.ErrorType != "" || observation.ErrorHTTPCode != 0 {
		validErrorType := observation.HTTPStatus == 401 && observation.ErrorType == "authorized_error" ||
			observation.HTTPStatus == 403 && (observation.ErrorType == "authorized_error" || observation.ErrorType == "forbidden_error") ||
			observation.HTTPStatus == 402 && observation.ErrorType == "insufficient_balance_error"
		if !validErrorType || observation.ErrorHTTPCode != observation.HTTPStatus {
			return false
		}
	}
	if observation.UpstreamTaskID != "" {
		if !observation.BodyComplete || observation.BodyBytes == 0 || observation.HTTPStatus/100 != 2 ||
			!h3ProviderRequestID.MatchString(observation.UpstreamTaskID) || task.PrivateData.UpstreamTaskID != observation.UpstreamTaskID ||
			observation.RejectionCode != "" || task.PrivateData.H3CreateRejection != nil {
			return false
		}
	}
	if observation.RejectionCode == "" {
		return true
	}
	if !observation.BodyComplete || observation.BodyBytes <= 0 || observation.BodyBytes > 4096 || observation.ProviderRequestID == "" ||
		task.PrivateData.UpstreamTaskID != "" || observation.UpstreamTaskID != "" || task.PrivateData.ResultURL != "" ||
		task.PrivateData.ResultDiscarded || !noCreatePayload(task.Data) || !noCreatePayload(task.PrivateData.PluginState) {
		return false
	}
	if observation.RejectionCode == H3AuthRejectedCode {
		return (observation.HTTPStatus == 401 || observation.HTTPStatus == 403) && task.PrivateData.H3CreateRejection == nil
	}
	if observation.RejectionCode == H3BalanceRejectedCode {
		return observation.HTTPStatus == 402 && observation.ErrorHTTPCode == 402 &&
			observation.ErrorType == "insufficient_balance_error" && task.PrivateData.H3CreateRejection == nil
	}
	proof := task.PrivateData.H3CreateRejection
	if proof == nil || observation.HTTPStatus != 400 || observation.ProviderRequestID != proof.ProviderRequestID ||
		observation.BodyBytes != int64(len(proof.Body)) || observation.BodySHA256 != proof.BodySHA256 || !validH3CreateRejection(task, proof) {
		return false
	}
	rejection, accepted := ParseH3MaterialRejectionBody([]byte(proof.Body))
	return accepted && rejection.Code == observation.RejectionCode
}

func validH3AccountCreateObservation(task *Task) bool {
	return task != nil && task.PrivateData.H3CreateObservation != nil &&
		(task.PrivateData.H3CreateObservation.RejectionCode == H3AuthRejectedCode || task.PrivateData.H3CreateObservation.RejectionCode == H3BalanceRejectedCode) &&
		validH3CreateObservation(task, task.PrivateData.H3CreateObservation)
}

// Same immutable origin is checked on the locked original, not a current
// channel. Polling and receipt writes never adopt changed credentials or route.
func sameH3TaskOrigin(current, incoming *Task) bool {
	return current != nil && incoming != nil && IsH3Task(current) && IsH3Task(incoming) &&
		current.ID == incoming.ID && current.TaskID == incoming.TaskID && current.UserId == incoming.UserId &&
		current.ChannelId == incoming.ChannelId && current.Platform == incoming.Platform &&
		current.Properties == incoming.Properties &&
		current.PrivateData.H3AdmissionID == incoming.PrivateData.H3AdmissionID &&
		current.PrivateData.RouteDigest == incoming.PrivateData.RouteDigest && current.PrivateData.H3IdentityDigest == incoming.PrivateData.H3IdentityDigest &&
		current.PrivateData.Key == incoming.PrivateData.Key && current.PrivateData.FundingRequestId == incoming.PrivateData.FundingRequestId &&
		current.PrivateData.TokenId == incoming.PrivateData.TokenId && current.PrivateData.BillingSource == incoming.PrivateData.BillingSource &&
		current.PrivateData.SubscriptionId == incoming.PrivateData.SubscriptionId && reflect.DeepEqual(current.PrivateData.Execution, incoming.PrivateData.Execution)
}

// mergeH3ReceiptEvidence prevents a stale create/polling snapshot from erasing
// evidence or replacing the original provider identity. Ordinary status/data
// progression is still owned by the caller's existing CAS.
func mergeH3ReceiptEvidence(current, incoming *Task) error {
	if !sameH3TaskOrigin(current, incoming) {
		return ErrH3AdmissionUnavailable
	}
	if current.PrivateData.H3CreateObservation != nil {
		if incoming.PrivateData.H3CreateObservation != nil && !reflect.DeepEqual(current.PrivateData.H3CreateObservation, incoming.PrivateData.H3CreateObservation) {
			return ErrH3AdmissionUnavailable
		}
		incoming.PrivateData.H3CreateObservation = current.PrivateData.H3CreateObservation
	}
	if current.PrivateData.H3CreateRejection != nil {
		if incoming.PrivateData.H3CreateRejection != nil && !reflect.DeepEqual(current.PrivateData.H3CreateRejection, incoming.PrivateData.H3CreateRejection) {
			return ErrH3AdmissionUnavailable
		}
		incoming.PrivateData.H3CreateRejection = current.PrivateData.H3CreateRejection
	}
	if current.PrivateData.UpstreamTaskID != "" {
		if incoming.PrivateData.UpstreamTaskID != "" && incoming.PrivateData.UpstreamTaskID != current.PrivateData.UpstreamTaskID {
			return ErrH3AdmissionUnavailable
		}
		incoming.PrivateData.UpstreamTaskID = current.PrivateData.UpstreamTaskID
	}
	if incoming.PrivateData.H3CreateObservation != nil && !validH3CreateObservation(incoming, incoming.PrivateData.H3CreateObservation) {
		return ErrH3AdmissionUnavailable
	}
	if incoming.PrivateData.H3CreateRejection != nil && !validH3CreateRejection(incoming, incoming.PrivateData.H3CreateRejection) {
		return ErrH3AdmissionUnavailable
	}
	return nil
}

// SaveH3CreateObservation commits the original bounded response before plugin
// parsing or rejection settlement. A trusted provider identity becomes pollable
// in the same transaction; this does not settle or release the original funds.
func SaveH3CreateObservation(ctx context.Context, task *Task) error {
	if task == nil || !validH3CreateObservation(task, task.PrivateData.H3CreateObservation) {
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
			(admission.State != H3Sending && admission.State != H3ReceiptPending && admission.State != H3Unknown && admission.State != H3Active) ||
			(admission.BillingState != "reserved" && admission.BillingState != "settlement_uncertain") {
			return ErrH3AdmissionUnavailable
		}
		var current Task
		if err := lockForUpdate(tx).Where("id = ?", task.ID).First(&current).Error; err != nil {
			return err
		}
		if current.Status == TaskStatusSuccess || current.Status == TaskStatusFailure || mergeH3ReceiptEvidence(&current, task) != nil {
			return ErrH3AdmissionUnavailable
		}
		if current.PrivateData.H3CreateObservation != nil && current.PrivateData.UpstreamTaskID == task.PrivateData.UpstreamTaskID &&
			reflect.DeepEqual(current.PrivateData.H3CreateRejection, task.PrivateData.H3CreateRejection) &&
			(task.PrivateData.UpstreamTaskID == "" || admission.State == H3ReceiptPending || admission.State == H3Active) {
			task.PrivateData = current.PrivateData
			task.Data = current.Data
			task.SubmitTime = current.SubmitTime
			return nil
		}
		if admission.BillingState != "reserved" {
			return ErrH3AdmissionUnavailable
		}
		private := current.PrivateData
		private.H3CreateObservation = task.PrivateData.H3CreateObservation
		private.H3CreateRejection = task.PrivateData.H3CreateRejection
		private.UpstreamTaskID = task.PrivateData.UpstreamTaskID
		updates := map[string]any{"private_data": private}
		if private.UpstreamTaskID != "" {
			if current.SubmitTime == 0 {
				current.SubmitTime = time.Now().Unix()
			}
			updates["submit_time"] = current.SubmitTime
			if admission.State == H3Sending || admission.State == H3Unknown {
				if err := tx.Model(&H3Admission{}).Where("id = ? AND state = ?", admission.ID, admission.State).
					Updates(map[string]any{"state": H3ReceiptPending, "updated_at": time.Now().Unix()}).Error; err != nil {
					return err
				}
			}
		}
		result := tx.Model(&Task{}).Where("id = ? AND status = ?", current.ID, current.Status).Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrH3AdmissionUnavailable
		}
		task.PrivateData = private
		task.SubmitTime = current.SubmitTime
		return nil
	})
}
