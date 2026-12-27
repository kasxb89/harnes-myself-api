package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
)

const h3SubmissionContextKey = "h3_durable_submission"
const H3CapacityCode = "h3_account_capacity_exhausted"
const H3UnknownCode = "h3_submission_unknown"
const H3NotSentCode = "h3_submission_not_sent"

type H3SubmissionReceipt struct {
	ID                string `json:"id"`
	TaskID            string `json:"task_id"`
	SubmissionCode    string `json:"submission_code"`
	SubmissionState   string `json:"submission_state"`
	BillingState      string `json:"billing_state"`
	UpstreamSubmitted bool   `json:"upstream_submitted"`
	Retryable         bool   `json:"retryable"`
	Resubmittable     bool   `json:"resubmittable"`
	RefundConfirmed   bool   `json:"refund_confirmed,omitempty"`
	Recovery          struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	} `json:"recovery"`
}

// H3TaskProjection is built from one admission read. The original task can
// have verified identity even when no terminal or billing proof exists.
type H3TaskProjection struct {
	AdmissionMatched bool
	ProviderTerminal bool
	Unsent           *H3SubmissionReceipt
	Rejected         *MediaSubmissionReceipt
	current          *model.Task
}

// H3NotSubmittedReceipt is a read-only projection of the durable send and
// billing ledgers. It never releases capacity, changes status, or refunds.
func H3NotSubmittedReceipt(ctx context.Context, task *model.Task) (*H3SubmissionReceipt, error) {
	view, err := readH3Submission(ctx, task)
	return view.Unsent, err
}

// ProjectH3TaskSubmission changes only the caller's read-only response copy.
func ProjectH3TaskSubmission(ctx context.Context, task *model.Task) (*H3SubmissionReceipt, bool, error) {
	view, err := ProjectH3TaskRead(ctx, task)
	return view.Unsent, view.ProviderTerminal, err
}

// ProjectH3TaskRead prevents a local failure from unlocking an uncertain
// operation. A confirmed provider terminal state alone does not prove a refund.
func ProjectH3TaskRead(ctx context.Context, task *model.Task) (H3TaskProjection, error) {
	view, err := readH3Submission(ctx, task)
	if err != nil {
		return view, err
	}
	if view.current != nil {
		// Status and its proof must come from the same original-task snapshot.
		*task = *view.current
	}
	if model.IsH3Task(task) && (task.Status == model.TaskStatusFailure || task.Status == model.TaskStatusUnknown) && view.Unsent == nil && !view.ProviderTerminal && view.Rejected == nil {
		task.Status = model.TaskStatusUnknown
		task.Progress = "0%"
		task.FinishTime = 0
		task.FailReason = ""
		task.Data = nil
		task.PrivateData.ResultURL = ""
	}
	return view, nil
}

// H3CreateRejectionReceipt uses the generic media rejection contract already
// understood by released clients. It must never masquerade as a pre-send H3
// failure or as a provider task reaching its terminal state.
func H3CreateRejectionReceipt(ctx context.Context, task *model.Task) (*MediaSubmissionReceipt, error) {
	view, err := readH3Submission(ctx, task)
	return view.Rejected, err
}

func readH3Submission(ctx context.Context, task *model.Task) (H3TaskProjection, error) {
	evidence, err := model.ReadH3ReceiptEvidence(ctx, task)
	view := H3TaskProjection{AdmissionMatched: evidence.AdmissionMatched, ProviderTerminal: evidence.ProviderTerminal, current: evidence.Task}
	billingState := evidence.BillingState
	if err != nil || billingState == "" {
		return view, err
	}
	if billingState != "rejected_refunded" {
		receipt := &H3SubmissionReceipt{ID: task.TaskID, TaskID: task.TaskID, SubmissionCode: H3NotSentCode, SubmissionState: "not_submitted", BillingState: billingState, Resubmittable: true, RefundConfirmed: billingState == "refunded"}
		receipt.Recovery.Method = http.MethodGet
		receipt.Recovery.Path = "/v1/tasks/" + task.TaskID
		view.Unsent = receipt
		return view, nil
	}
	receipt := &MediaSubmissionReceipt{H3SubmissionReceipt: H3SubmissionReceipt{
		ID: task.TaskID, TaskID: task.TaskID, SubmissionCode: MediaRejectedCode,
		SubmissionState: "not_submitted", BillingState: "refunded", UpstreamSubmitted: true,
		RefundConfirmed: true, Retryable: false, Resubmittable: false,
	}, SchemaVersion: 1, Model: task.Properties.OriginModelName, MediaKind: model.MediaVideo,
		RejectionReason: "upstream_create_rejected", ProviderResponseReceived: true}
	receipt.Recovery.Method = http.MethodGet
	receipt.Recovery.Path = "/v1/tasks/" + task.TaskID
	view.Rejected = receipt
	return view, nil
}

type H3Submission struct {
	Rejected            bool
	RejectedHTTPStatus  int
	RejectedCode        string
	RejectedMessage     string
	SlotReleased        bool
	RefundConfirmed     bool
	Task                *model.Task
	NotSubmittedReceipt *H3SubmissionReceipt
	// Set before attempting the durable send fence. Even a lost DB response
	// may mean it committed; uncertainty must not turn into a refund or retry.
	MayHaveSent      bool
	BillingUncertain bool
	Unknown          bool
}

func H3SubmissionFromContext(c *gin.Context) *H3Submission {
	if c == nil {
		return nil
	}
	value, _ := c.Get(h3SubmissionContextKey)
	submission, _ := value.(*H3Submission)
	return submission
}

func PrepareH3Submission(c *gin.Context, info *relaycommon.RelayInfo, platform constant.TaskPlatform) *dto.TaskError {
	name := info.UpstreamModelName
	if name == "" {
		name = info.OriginModelName
	}
	if !strings.EqualFold(name, "MiniMax-H3") || (platform != "hailuo" && platform != "35") {
		return nil
	}
	if H3SubmissionFromContext(c) != nil {
		return nil
	}
	task := model.InitTask(platform, info)
	task.PrivateData.Execution = TaskExecutionSnapshotFromContext(c)
	task.PrivateData.RouteDigest = mediaSubmissionRouteDigest(c, info)
	if task.PrivateData.RouteDigest == "" {
		return TaskErrorWrapperLocal(errors.New("Media execution route is unconfirmed"), "media_admission_unavailable", http.StatusServiceUnavailable)
	}
	if err := BindVideoQueueTask(c, task); err != nil {
		return TaskErrorWrapperLocal(err, "video_queue_state_unconfirmed", http.StatusServiceUnavailable)
	}
	if err := model.AcquireH3Admission(c.Request.Context(), task, info.ApiKey); err != nil {
		if errors.Is(err, model.ErrH3Capacity) {
			RecordVideoQueueCapacityCandidate(c, task)
			return TaskErrorWrapperLocal(err, H3CapacityCode, http.StatusTooManyRequests)
		}
		return TaskErrorWrapperLocal(errors.New("H3 account admission is unavailable"), "h3_admission_unavailable", http.StatusServiceUnavailable)
	}
	c.Set(h3SubmissionContextKey, &H3Submission{Task: task})
	c.Header("X-New-Api-Task-Id", task.TaskID)
	return nil
}

// PopulateTaskBillingSnapshot records the pre-send H3 funding identity using
// the same facts as the ordinary post-receipt path; it performs no payment.
func PopulateTaskBillingSnapshot(c *gin.Context, info *relaycommon.RelayInfo, task *model.Task) {
	task.PrivateData.Execution = TaskExecutionSnapshotFromContext(c)
	task.PrivateData.BillingSource = info.BillingSource
	task.PrivateData.FundingRequestId = info.FundingRequestId
	task.PrivateData.SubscriptionId = info.SubscriptionId
	task.PrivateData.TokenId = info.TokenId
	task.PrivateData.NodeName = common.NodeName
	task.PrivateData.BillingContext = &model.TaskBillingContext{ModelPrice: info.PriceData.ModelPrice, GroupRatio: info.PriceData.GroupRatioInfo.GroupRatio, ModelRatio: info.PriceData.ModelRatio, OtherRatios: info.PriceData.OtherRatios(), OriginModelName: info.OriginModelName, PerCallBilling: common.StringsContains(constant.TaskPricePatches, info.OriginModelName) || info.PriceData.UsePrice, TieredSnapshot: info.TieredBillingSnapshot}
	task.Action = info.Action
}

func SaveH3SubmissionBilling(c *gin.Context, info *relaycommon.RelayInfo) *dto.TaskError {
	submission := H3SubmissionFromContext(c)
	if submission == nil {
		return nil
	}
	PopulateTaskBillingSnapshot(c, info, submission.Task)
	submission.Task.Quota = info.PriceData.Quota
	if err := model.SaveH3BillingReservation(c.Request.Context(), submission.Task); err != nil {
		return TaskErrorWrapperLocal(errors.New("failed to persist H3 billing reservation"), "h3_billing_snapshot_failed", http.StatusServiceUnavailable)
	}
	submission.BillingUncertain = false
	return nil
}

func BeginH3SubmissionSend(c *gin.Context) *dto.TaskError {
	submission := H3SubmissionFromContext(c)
	if submission == nil {
		return nil
	}
	if err := VerifyVideoQueueSending(c, submission.Task); err != nil {
		return TaskErrorWrapperLocal(err, "video_queue_state_unconfirmed", http.StatusServiceUnavailable)
	}
	submission.MayHaveSent = true
	if err := model.MarkH3Sending(c.Request.Context(), submission.Task.PrivateData.H3AdmissionID); err != nil {
		return TaskErrorWrapperLocal(errors.New("H3 submission fence is uncertain"), H3UnknownCode, http.StatusServiceUnavailable)
	}
	return nil
}

func PreserveH3Unknown(submission *H3Submission) {
	if submission == nil {
		return
	}
	firstUnknown := !submission.Unknown
	submission.Unknown = true
	submission.Task.Status = model.TaskStatusUnknown
	submission.Task.Progress = "0%"
	submission.Task.FinishTime = 0
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// A failed write is still safe: the precreated UNKNOWN task and the send
	// fence were durable before the network operation was permitted.
	_ = model.HoldH3Unknown(ctx, submission.Task)
	if firstUnknown {
		RecordTaskFailure(submission.Task, "task_submit", H3UnknownCode, http.StatusServiceUnavailable, "")
	}
}

func BeginH3Billing(c *gin.Context) error {
	submission := H3SubmissionFromContext(c)
	if submission == nil {
		return nil
	}
	if err := model.SetH3BillingState(c.Request.Context(), submission.Task.PrivateData.H3AdmissionID, "preparing"); err != nil {
		return err
	}
	submission.BillingUncertain = true
	return nil
}

func H3BillingProvenUncharged(c *gin.Context) {
	if submission := H3SubmissionFromContext(c); submission != nil {
		submission.BillingUncertain = false
		// Live execution has proved zero charge; failure to label it must not
		// manufacture a charge. A crash before this label remains conservative.
		_ = model.SetH3BillingState(c.Request.Context(), submission.Task.PrivateData.H3AdmissionID, "proven_uncharged")
	}
}

func SaveH3ProviderReceipt(c *gin.Context, providerID string, data []byte, state []byte) *dto.TaskError {
	submission := H3SubmissionFromContext(c)
	if submission == nil {
		return nil
	}
	submission.Task.PrivateData.UpstreamTaskID = providerID
	submission.Task.PrivateData.PluginState = state
	submission.Task.Data = data
	submission.Task.SubmitTime = time.Now().Unix()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()
	if err := model.SaveH3Receipt(ctx, submission.Task); err != nil {
		return TaskErrorWrapperLocal(errors.New("failed to persist H3 provider receipt"), H3UnknownCode, http.StatusServiceUnavailable)
	}
	return nil
}

const H3AuthRejectedCode = model.H3AuthRejectedCode
const H3BalanceRejectedCode = model.H3BalanceRejectedCode

// ClassifyH3SubmitAccountRejection accepts only exact original authentication
// refusals and the documented 402 insufficient_balance_error/1008 refusal.
// Generic 402 is reserved/ambiguous: its status alone is never nonacceptance
// proof. Both paths require the complete envelope and no provider receipt.
func ClassifyH3SubmitAccountRejection(c *gin.Context, status int, body []byte) bool {
	submission := H3SubmissionFromContext(c)
	if submission == nil || submission.Task == nil || !submission.MayHaveSent || submission.Task.PrivateData.UpstreamTaskID != "" ||
		(status != http.StatusUnauthorized && status != http.StatusForbidden && status != http.StatusPaymentRequired) || len(body) == 0 || len(body) > 4096 {
		return false
	}
	observation := submission.Task.PrivateData.H3CreateObservation
	hash := sha256.Sum256(body)
	if observation == nil || !observation.BodyComplete || observation.HTTPStatus != status || observation.BodyBytes != int64(len(body)) ||
		observation.BodySHA256 != hex.EncodeToString(hash[:]) || observation.ProviderRequestID == "" || observation.UpstreamTaskID != "" {
		return false
	}
	var envelope map[string]any
	if common.Unmarshal(body, &envelope) != nil || len(envelope) != 3 || h3ResponseMembers(body) != 6 || envelope["type"] != "error" || envelope["request_id"] != observation.ProviderRequestID {
		return false
	}
	errorValue, ok := envelope["error"].(map[string]any)
	if !ok || len(errorValue) != 3 {
		return false
	}
	expectedType, expectedCode := "authorized_error", "401"
	if status == http.StatusForbidden {
		expectedType, expectedCode = "forbidden_error", "403"
	} else if status == http.StatusPaymentRequired {
		expectedType, expectedCode = "insufficient_balance_error", "402"
	}
	validType := errorValue["type"] == expectedType || status == http.StatusForbidden && errorValue["type"] == "authorized_error"
	if !validType || errorValue["http_code"] != expectedCode && errorValue["http_code"] != float64(status) {
		return false
	}
	message, ok := errorValue["message"].(string)
	if !ok || len(message) > 2048 || strings.TrimSpace(message) == "" ||
		status == http.StatusPaymentRequired && message != "insufficient balance (1008)" {
		return false
	}
	nodes := 0
	if h3EnvelopeHasReceipt(envelope, 0, &nodes) {
		return false
	}
	submission.Rejected = true
	submission.RejectedHTTPStatus = status
	submission.RejectedCode = H3AuthRejectedCode
	submission.RejectedMessage = "Upstream authentication rejected the video submission"
	if status == http.StatusPaymentRequired {
		submission.RejectedCode = H3BalanceRejectedCode
		submission.RejectedMessage = model.H3BalanceRejectedMessage
	}
	observation.ErrorType, observation.ErrorHTTPCode = expectedType, status
	if status == http.StatusForbidden && errorValue["type"] == "authorized_error" {
		observation.ErrorType = "authorized_error"
	}
	return true
}

// ClassifyH3SubmitMaterialRejection binds a finite parameter refusal to the
// original authenticated POST. A query, redirect, partial body or accepted-task
// envelope cannot release the original reservation.
func ClassifyH3SubmitMaterialRejection(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response, body []byte) bool {
	submission := H3SubmissionFromContext(c)
	if submission == nil || submission.Rejected || !h3OriginalCreateResponse(c, info, resp) || resp.StatusCode != http.StatusBadRequest {
		return false
	}
	rejection, accepted := model.ParseH3MaterialRejectionBody(body)
	if !accepted {
		return false
	}
	task, req := submission.Task, resp.Request
	if task.Status != model.TaskStatusUnknown || task.PrivateData.UpstreamTaskID != "" || task.PrivateData.ResultURL != "" ||
		len(task.Data) != 0 || len(task.PrivateData.PluginState) != 0 || task.PrivateData.H3CreateRejection != nil ||
		task.TaskID == "" || task.PrivateData.H3AdmissionID != task.TaskID || task.UserId != info.UserId || task.ChannelId != info.ChannelId ||
		task.Properties.UpstreamModelName != info.UpstreamModelName || info.ApiKey == "" || info.ApiKey != task.PrivateData.Key ||
		strings.Contains(string(body), info.ApiKey) || task.PrivateData.Execution == nil || task.PrivateData.Execution.TaskPlugin == nil {
		return false
	}
	if hasMediaReceiptHeader(resp.Header) || hasMediaReceiptHeader(resp.Trailer) {
		return false
	}
	contentType, _, contentErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if contentErr != nil || contentType != "application/json" || len(resp.Header.Values("Content-Type")) != 1 {
		return false
	}
	execution, plugin := task.PrivateData.Execution, task.PrivateData.Execution.TaskPlugin
	hash := sha256.Sum256(body)
	task.PrivateData.H3CreateRejection = &model.H3CreateRejection{
		SchemaVersion: 1, TaskID: task.TaskID, RequestID: execution.RequestID, RouteDigest: task.PrivateData.RouteDigest,
		PluginVersion: plugin.Version, PluginSourceHash: plugin.SourceHash, PluginGeneration: plugin.Generation,
		URL: req.URL.String(), Method: req.Method, HTTPStatus: resp.StatusCode, ProviderRequestID: rejection.ProviderRequestID,
		Body: string(body), BodySHA256: hex.EncodeToString(hash[:]),
	}
	submission.Rejected, submission.RejectedHTTPStatus = true, resp.StatusCode
	submission.RejectedCode, submission.RejectedMessage = rejection.Code, rejection.Message
	c.Set(common.UpstreamRequestIdKey, rejection.ProviderRequestID)
	return true
}

func H3SubmitRejectionError(c *gin.Context) *dto.TaskError {
	submission := H3SubmissionFromContext(c)
	if submission == nil || !submission.Rejected {
		return nil
	}
	status := http.StatusBadGateway
	if submission.RejectedCode == model.H3MaterialRejectedCode || submission.RejectedCode == model.H3MaterialDurationRejectedCode {
		status = http.StatusBadRequest
	}
	rejected := TaskErrorWrapperLocal(errors.New(submission.RejectedMessage), submission.RejectedCode, status)
	rejected.NoRetry = true
	return rejected
}

// RecordH3AttemptFailure keeps correlation and the host-owned failure category
// even when a durable task remains UNKNOWN. Arbitrary provider bodies can echo
// prompts, media URLs or credentials, so the log message is a fixed category.
func RecordH3AttemptFailure(c *gin.Context, info *relaycommon.RelayInfo, channelID int, taskErr *dto.TaskError) *dto.TaskError {
	if taskErr == nil {
		taskErr = TaskErrorWrapperLocal(errors.New("Video submission returned no confirmed provider receipt"), "task_submit_missing_receipt", http.StatusBadGateway)
	}
	safe := *taskErr
	message := "Video submission response could not be confirmed"
	if safe.Code == "do_request_failed" {
		message = "Video submission transport failed before a provider receipt was confirmed"
	}
	if h3 := H3SubmissionFromContext(c); h3 != nil && h3.Rejected {
		message = h3.RejectedMessage
	}
	safe.Message, safe.Error, safe.Data = message, errors.New(message), nil
	recording := c.Copy()
	if h3 := H3SubmissionFromContext(c); h3 != nil && h3.Task != nil {
		recording.Set("task_id", h3.Task.TaskID)
	}
	return RecordMediaAttemptFailure(recording, info, channelID, &safe)
}

func h3EnvelopeHasReceipt(value any, depth int, nodes *int) bool {
	*nodes++
	if depth > 32 || *nodes > 32768 {
		return true
	}
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			normalized := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "_", ""), "-", ""))
			switch normalized {
			case "id", "task", "taskid", "job", "jobid", "receipt", "upstreamtaskid", "providertaskid":
				return true
			}
			if h3EnvelopeHasReceipt(child, depth+1, nodes) {
				return true
			}
		}
	case []any:
		for _, child := range value {
			if h3EnvelopeHasReceipt(child, depth+1, nodes) {
				return true
			}
		}
	}
	return false
}
