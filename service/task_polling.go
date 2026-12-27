package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/relay/channel/task/taskcommon"
	relaycommon "github.com/QuantumNous/new-api/relay/common"

	"github.com/MoeForge/moego/ojson"
	"github.com/bytedance/gopkg/util/gopool"
	"github.com/samber/lo"
)

// TaskPollingAdaptor 定义轮询所需的最小适配器接口，避免 service -> relay 的循环依赖
type TaskPollingAdaptor interface {
	Init(info *relaycommon.RelayInfo)
	FetchTask(baseURL string, key string, task *model.Task, proxy string) (*http.Response, error)
	ParseTaskResult(task *model.Task, resp *http.Response, body []byte) (*relaycommon.TaskInfo, error)
	// AdjustBillingOnComplete 在任务到达终态（成功/失败）时由轮询循环调用。
	// 返回正数触发差额结算（补扣/退还），返回 0 保持预扣费金额不变。
	AdjustBillingOnComplete(task *model.Task, taskResult *relaycommon.TaskInfo) int
}

type BatchTaskPollingAdaptor interface {
	TaskPollingAdaptor
	FetchMode() string
	FetchBatchTasks(baseURL, key string, tasks []*model.Task, proxy string) (*http.Response, error)
	ParseBatchResult(tasks []*model.Task, resp *http.Response, body []byte) (map[string]*BatchTaskResult, error)
}

const (
	pollClassOK           = "ok"
	pollClassOtherClient  = "other_client"
	pollClassNotFound     = "not_found"
	pollClassAuth         = "auth"
	pollClassTransient    = "transient"
	pollClassUnrecognized = "unrecognized"
	pollClassHookError    = "hook_error"
	pollClassTransport    = "transport_error"
)

type BatchTaskResult struct {
	TaskInfo   relaycommon.TaskInfo
	Action     string
	SubmitTime int64
	StartTime  int64
	FinishTime int64
	Data       any
}

// GetTaskAdaptorFunc 由 main 包注入，用于获取指定平台的任务适配器。
// 打破 service -> relay -> relay/channel -> service 的循环依赖。
var GetTaskAdaptorFunc func(platform constant.TaskPlatform) TaskPollingAdaptor

var taskPollingCursor atomic.Int64
var mediaAssetCleanupNext atomic.Int64

// ReportTaskFunc is injected by main: it hands a task that reached its final
// state to the request plugins' report hooks (requestplugin.ReportTask).
var ReportTaskFunc func(task *model.Task)

// reportFinalTask reports a task once, after its final state is stored and
// settled. A task no instance may report costs nothing.
func reportFinalTask(task *model.Task) {
	if ReportTaskFunc != nil && task.PrivateData.RequestPlugins != nil {
		ReportTaskFunc(task)
	}
}

// reportFailedTasks reports tasks failed in one bulk update with reason.
func reportFailedTasks(tasks []*model.Task, reason string) {
	now := time.Now().Unix()
	for _, task := range tasks {
		if task == nil || task.PrivateData.RequestPlugins == nil {
			continue
		}
		task.Status, task.Progress, task.FailReason = model.TaskStatusFailure, "100%", reason
		if task.FinishTime == 0 {
			task.FinishTime = now
		}
		reportFinalTask(task)
	}
}

// sweepTimedOutTasks 在主轮询之前独立清理超时任务。
// 每次最多处理 100 条，剩余的下个周期继续处理。
// 使用 per-task CAS (UpdateWithStatus) 防止覆盖被正常轮询已推进的任务。
func sweepTimedOutTasks(ctx context.Context) {
	if constant.TaskTimeoutMinutes <= 0 {
		return
	}
	cutoff := time.Now().Unix() - int64(constant.TaskTimeoutMinutes)*60
	tasks := model.GetTimedOutUnfinishedTasks(cutoff, 100)
	if len(tasks) == 0 {
		return
	}

	reason := "Task timed out"
	legacyReason := "Task timed out (a task left by the old system is not refunded; contact the administrator)"
	now := time.Now().Unix()
	timedOutCount := 0

	for _, task := range tasks {
		if model.MediaLegacyIdentityUnknown(task) {
			continue
		}
		if model.IsH3Task(task) && task.PrivateData.H3AdmissionID == "" {
			continue
		}
		if task.PrivateData.H3AdmissionID != "" || task.PrivateData.MediaAdmissionID != "" {
			// A local timer is not a vendor observation. In particular, a
			// precreated task may still be reserved/sending with submit_time=0;
			// changing it here would expose it to polling before submission and
			// billing have completed. Only the poller or quiesced reconciliation
			// may recover these ledger-backed tasks.
			continue
		}
		isLegacy := task.SubmitTime > 0 && task.SubmitTime < model.TaskRefundLegacyCutoff

		oldStatus := task.Status
		task.Status = model.TaskStatusFailure
		task.Progress = "100%"
		task.FinishTime = now
		if isLegacy {
			task.FailReason = legacyReason
			// 旧系统任务明确不退款，随终态 CAS 一并清掉 quota，
			// 避免留下可再次退款的计费状态。
			task.Quota = 0
		} else {
			task.FailReason = reason
		}

		won, err := task.UpdateWithStatus(oldStatus)
		if err != nil {
			logger.LogError(ctx, common.LogText("sweepTimedOutTasks CAS update error for task %s: %v", task.TaskID, err))
			continue
		}
		if !won {
			logger.LogInfo(ctx, common.LogText("sweepTimedOutTasks: task %s already transitioned, skip", task.TaskID))
			continue
		}
		RecordTaskFailure(task, "task_timeout", "task_timeout", http.StatusGatewayTimeout, "")
		timedOutCount++
		if !isLegacy && task.Quota != 0 {
			RefundTaskQuota(ctx, task, reason)
		}
		reportFinalTask(task)
	}

	if timedOutCount > 0 {
		logger.LogInfo(ctx, common.LogText("sweepTimedOutTasks: timed out %d tasks", timedOutCount))
	}
}

// TaskPollSummary is the result recorded on an async_task_poll system task row,
// summarizing one polling pass.
type TaskPollSummary struct {
	UnfinishedTasks  int `json:"unfinished_tasks"`
	PlatformsScanned int `json:"platforms_scanned"`
	NullTasksFailed  int `json:"null_tasks_failed"`
}

// RunTaskPollingOnce performs one async-task (Suno/video) polling pass
// synchronously. It honors ctx cancellation (the system-task runner cancels it
// when the lease is lost) and, when report is non-nil, reports progress as
// (processedPlatforms, totalPlatforms). It returns immediately if the task
// adaptor factory has not been wired yet, to avoid a nil call during startup.
func RunTaskPollingOnce(ctx context.Context, report func(processed, total int)) TaskPollSummary {
	summary := TaskPollSummary{}
	if GetTaskAdaptorFunc == nil {
		return summary
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// Only the new, expired private input assets are eligible. Keep the sweep
	// bounded and infrequent; original task artifacts and financial rows stay.
	now := time.Now().Unix()
	if next := mediaAssetCleanupNext.Load(); now >= next && mediaAssetCleanupNext.CompareAndSwap(next, now+300) {
		cleanupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, cleanupErr := CleanupExpiredMediaGenerationAssets(cleanupCtx, model.DB, 20)
		cancel()
		if cleanupErr != nil && !errors.Is(cleanupErr, context.Canceled) && !errors.Is(cleanupErr, context.DeadlineExceeded) {
			logger.LogError(ctx, "Failed to expire private media input assets")
		}
	}

	common.SysLog(common.LogText("task progress polling started"))
	// Release only the local capacity. Original tasks, send fences, polling and
	// financial reservations survive expiry, including missing provider IDs.
	if released, err := model.ExpireMediaCapacity(ctx, time.Now()); err != nil {
		logger.LogError(ctx, common.LogText("Failed to expire media capacity: %v", err))
	} else if released > 0 {
		logger.LogInfo(ctx, common.LogText("Expired %d media capacity holds after 30 minutes; original tasks retained", released))
	}
	// Only an original host-verified create refusal may recover a pending
	// refund here. A missing provider ID or local timeout is never sufficient.
	if rejectedTasks, err := model.PendingMediaCreateRejectionTasks(ctx, 100); err != nil {
		logger.LogError(ctx, "Failed to read pending verified video creation refunds")
	} else {
		for _, task := range rejectedTasks {
			if ctx.Err() != nil {
				return summary
			}
			if err := model.RefundMediaCreateRejection(ctx, task); err != nil {
				logger.LogError(ctx, fmt.Sprintf("Verified video creation refund remains pending for task %s", task.TaskID))
			}
		}
	}
	sweepTimedOutTasks(ctx)
	afterID := taskPollingCursor.Load()
	allTasks := model.GetUnfinishedSyncTasksAfterCursor(constant.TaskQueryLimit, afterID)
	nextCursor := int64(0)
	if len(allTasks) > 0 {
		nextCursor = allTasks[len(allTasks)-1].ID
	}
	if afterID > 0 && len(allTasks) < constant.TaskQueryLimit {
		remaining := constant.TaskQueryLimit - len(allTasks)
		wrapped := model.GetUnfinishedSyncTasksThroughCursor(remaining, afterID)
		allTasks = append(allTasks, wrapped...)
		nextCursor = 0
		if len(wrapped) == remaining {
			nextCursor = wrapped[len(wrapped)-1].ID
		}
	}
	taskPollingCursor.Store(nextCursor)
	summary.UnfinishedTasks = len(allTasks)
	platformTask := make(map[constant.TaskPlatform][]*model.Task)
	for _, t := range allTasks {
		platformTask[t.Platform] = append(platformTask[t.Platform], t)
	}

	totalPlatforms := len(platformTask)
	processedPlatforms := 0
	for platform, tasks := range platformTask {
		if ctx.Err() != nil {
			break
		}
		if report != nil {
			report(processedPlatforms, totalPlatforms)
		}
		processedPlatforms++
		if len(tasks) == 0 {
			continue
		}
		summary.PlatformsScanned++
		taskChannelM := make(map[int][]string)
		taskM := make(map[string]*model.Task)
		nullTaskIds := make([]int64, 0)
		var nullTasks []*model.Task
		for _, task := range tasks {
			if model.MediaLegacyIdentityUnknown(task) {
				continue
			}
			if model.IsH3Task(task) && task.PrivateData.H3AdmissionID == "" {
				continue
			}
			if task.PrivateData.H3AdmissionID != "" {
				// Only a newly persisted, original-response-bound refusal can
				// resume its idempotent original wallet return after a crash.
				// Unknown historical tasks without this proof are untouched.
				if observation := task.PrivateData.H3CreateObservation; observation != nil && observation.RejectionCode != "" {
					recovered, recoveryErr := model.RecoverH3CreateRejection(ctx, task)
					if recoveryErr != nil {
						logger.LogWarn(ctx, "H3 create refusal remains pending original financial reconciliation")
						continue
					}
					if recovered {
						continue
					}
				}
				pollable, admissionErr := model.H3TaskPollable(ctx, task.PrivateData.H3AdmissionID)
				if admissionErr != nil || !pollable || task.GetUpstreamTaskID() == "" {
					continue
				}
			}
			if task.PrivateData.MediaAdmissionID != "" {
				pollable, admissionErr := model.MediaTaskPollable(ctx, task.PrivateData.MediaAdmissionID)
				if admissionErr != nil || !pollable || task.GetUpstreamTaskID() == "" {
					continue
				}
			}
			upstreamID := task.GetUpstreamTaskID()
			if upstreamID == "" {
				// 统计失败的未完成任务
				nullTaskIds = append(nullTaskIds, task.ID)
				nullTasks = append(nullTasks, task)
				continue
			}
			// Provider and historical public IDs may be account-local. The DB
			// primary key keeps every frozen task separate during dispatch.
			dispatchID := strconv.FormatInt(task.ID, 10)
			taskM[dispatchID] = task
			taskChannelM[task.ChannelId] = append(taskChannelM[task.ChannelId], dispatchID)
		}
		if len(nullTaskIds) > 0 {
			summary.NullTasksFailed += len(nullTaskIds)
			err := model.TaskBulkUpdateByID(nullTaskIds, map[string]any{
				"status":   "FAILURE",
				"progress": "100%",
			})
			if err != nil {
				logger.LogError(ctx, common.LogText("Fix null task_id task error: %v", err))
			} else {
				logger.LogInfo(ctx, common.LogText("Fix null task_id task success: %v", nullTaskIds))
				reportFailedTasks(nullTasks, "")
			}
		}
		if len(taskChannelM) == 0 {
			continue
		}

		DispatchPlatformUpdate(ctx, platform, taskChannelM, taskM)
	}
	if report != nil && ctx.Err() == nil {
		report(totalPlatforms, totalPlatforms)
	}
	common.SysLog(common.LogText("task progress polling finished"))
	return summary
}

// DispatchPlatformUpdate 按平台分发轮询更新
func DispatchPlatformUpdate(ctx context.Context, platform constant.TaskPlatform, taskChannelM map[int][]string, taskM map[string]*model.Task) {
	if ctx == nil {
		ctx = context.Background()
	}
	if platform == constant.TaskPlatformMidjourney {
		return
	}
	var wg sync.WaitGroup
	for channelID, ids := range taskChannelM {
		scoped := make(map[string]*model.Task, len(ids))
		for _, id := range ids {
			task := taskM[id]
			if task == nil {
				task = taskM[fmt.Sprintf("%d:%s", channelID, id)]
			} // Compatibility for direct legacy callers.
			if task != nil && task.ChannelId == channelID {
				scoped[id] = task
			}
		}
		wg.Go(func() {
			adaptor := GetTaskAdaptorFunc(platform)
			if batch, ok := adaptor.(BatchTaskPollingAdaptor); ok && batch.FetchMode() == "batch" {
				if err := UpdateBatchTasks(ctx, batch, map[int][]string{channelID: ids}, scoped); err != nil {
					common.SysLog(common.LogText("UpdateBatchTasks fail: %s", err))
				}
				return
			}
			if err := UpdateVideoTasks(ctx, platform, map[int][]string{channelID: ids}, scoped); err != nil {
				common.SysLog(common.LogText("UpdateVideoTasks fail: %s", err))
			}
		})
	}
	wg.Wait()
}

func UpdateBatchTasks(ctx context.Context, adaptor BatchTaskPollingAdaptor, taskChannelM map[int][]string, taskM map[string]*model.Task) error {
	for channelId, taskIds := range taskChannelM {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Two keys on one channel can belong to different provider accounts.
		// Never query a mixed batch using whichever key the channel has now.
		// An OAuth credential line can rotate. Scope even duplicate upstream
		// IDs to the original account, before matching any batch results.
		type identity struct{ key, account string }
		var order []identity
		batches := make(map[identity][]string)
		for _, taskID := range taskIds {
			if task := taskM[taskID]; task != nil && !model.MediaLegacyIdentityUnknown(task) {
				owner := identity{task.PrivateData.Key, task.PrivateData.CredentialAccount}
				if _, exists := batches[owner]; !exists {
					order = append(order, owner)
				}
				batches[owner] = append(batches[owner], taskID)
			}
		}
		for _, owner := range order {
			ids := batches[owner]
			if err := updateBatchTasks(ctx, adaptor, channelId, ids, taskM); err != nil {
				logger.LogError(ctx, common.LogText("channel #%d failed to update async tasks: %s", channelId, err.Error()))
			}
		}
	}
	return nil
}

func updateBatchTasks(ctx context.Context, adaptor BatchTaskPollingAdaptor, channelId int, taskIds []string, taskM map[string]*model.Task) error {
	logger.LogInfo(ctx, common.LogText("channel #%d has %d unfinished tasks", channelId, len(taskIds)))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(taskIds) == 0 {
		return nil
	}
	ch, err := model.CacheGetChannel(channelId)
	if err != nil {
		common.SysLog(common.LogText("CacheGetChannel: %v", err))
		// Collect DB primary key IDs for bulk update (taskIds are upstream IDs, not task_id column values)
		var failedIDs []int64
		var failedTasks []*model.Task
		for _, upstreamID := range taskIds {
			if t, ok := taskM[upstreamID]; ok {
				if t.PrivateData.H3AdmissionID != "" {
					_ = model.HoldH3Unknown(ctx, t)
					continue
				}
				if t.PrivateData.MediaAdmissionID != "" {
					_ = model.HoldMediaUnknown(ctx, t)
					continue
				}
				failedIDs = append(failedIDs, t.ID)
				failedTasks = append(failedTasks, t)
			}
		}
		err = model.TaskBulkUpdateByID(failedIDs, map[string]any{
			"fail_reason": "Failed to get the channel information. Please contact the administrator",
			"status":      "FAILURE",
			"progress":    "100%",
		})
		if err != nil {
			common.SysLog(common.LogText("UpdateSunoTask error: %v", err))
		} else {
			reportFailedTasks(failedTasks, "Failed to get the channel information. Please contact the administrator")
		}
		return err
	}
	proxy := ch.GetSetting().Proxy
	baseURL := ch.GetBaseURL()
	if baseURL == "" {
		baseURL = constant.GetChannelBaseURL(ch.Type)
	}
	tasks := make([]*model.Task, 0, len(taskIds))
	tasksByUpstream := make(map[string]*model.Task, len(taskIds))
	for _, upstreamID := range taskIds {
		if task := taskM[upstreamID]; task != nil {
			if task.PrivateData.H3AdmissionID != "" || task.PrivateData.MediaAdmissionID != "" {
				if !model.MediaTaskRouteMatches(task, ch) {
					if task.PrivateData.MediaAdmissionID != "" {
						if err := model.HoldMediaUnknown(ctx, task); err != nil {
							return err
						}
					} else if err := model.HoldH3Unknown(ctx, task); err != nil {
						return err
					}
					continue
				}
			}
			providerID := task.GetUpstreamTaskID()
			if previous := tasksByUpstream[providerID]; previous != nil && previous.ID != task.ID {
				return recordPollFailureForTasks(ctx, adaptor, []*model.Task{previous, task}, pollClassUnrecognized, 0, "Duplicate upstream task identity")
			}
			tasksByUpstream[providerID] = task
			tasks = append(tasks, task)
		}
	}
	if len(tasks) == 0 {
		return nil
	}
	// The channel type tells plugin adaptors whether the upstream is another
	// New API gateway, the same signal submission derives from the request.
	info := &relaycommon.RelayInfo{}
	info.ChannelMeta = &relaycommon.ChannelMeta{ChannelType: ch.Type, ChannelId: ch.Id, ChannelBaseUrl: baseURL, ChannelSetting: ch.GetSetting(), HeadersOverride: ch.GetHeaderOverride()}
	if ch.OpenAIOrganization != nil {
		info.Organization = *ch.OpenAIOrganization
	}
	key := ch.Key
	if tasks[0].PrivateData.Key != "" {
		key = tasks[0].PrivateData.Key
	}
	info.ApiKey = key
	adaptor.Init(info)
	resp, err := adaptor.FetchBatchTasks(baseURL, key, tasks, proxy)
	if err != nil {
		common.SysLog(common.LogText("Get Task Do req error: %v", err))
		return recordPollFailureForTasks(ctx, adaptor, tasks, pollClassTransport, 0, err.Error())
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		common.SysLog(common.LogText("Get Suno Task parse body error: %v", err))
		return recordPollFailureForTasks(ctx, adaptor, tasks, pollClassTransport, resp.StatusCode, err.Error())
	}
	switch classifyPollHTTP(resp.StatusCode) {
	case pollClassNotFound:
		for _, task := range tasks {
			if task != nil {
				logger.LogWarn(ctx, common.LogText("task %s poll %s (failures=%d, http=%d): %s", task.TaskID, pollClassNotFound, task.PrivateData.PollFailures, resp.StatusCode, unrecognizedPollDetail("", responseBody)))
			}
		}
		return failTasksFromPoll(ctx, adaptor, tasks, "Upstream task not found", taskFailureDiagnostic{stage: "task_poll", code: pollClassNotFound, status: resp.StatusCode, detail: unrecognizedPollDetail("", responseBody)})
	case pollClassAuth:
		logger.LogWarn(ctx, common.LogText("task poll auth failure channel_id=%d http=%d", channelId, resp.StatusCode))
		return recordPollFailureForTasks(ctx, adaptor, tasks, pollClassAuth, resp.StatusCode, unrecognizedPollDetail("", responseBody))
	case pollClassTransient:
		return recordPollFailureForTasks(ctx, adaptor, tasks, pollClassTransient, resp.StatusCode, unrecognizedPollDetail("", responseBody))
	}
	responseItems, err := adaptor.ParseBatchResult(tasks, resp, responseBody)
	if err != nil {
		return recordPollFailureForTasks(ctx, adaptor, tasks, pollClassHookError, resp.StatusCode, err.Error())
	}
	for upstreamID, responseItem := range responseItems {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		task := tasksByUpstream[upstreamID]
		if task == nil {
			logger.LogWarn(ctx, common.LogText("Batch task response ignored: unknown task_id=%s", upstreamID))
			continue
		}
		snap := task.Snapshot()
		httpClass := classifyPollHTTP(resp.StatusCode)
		parsedStatus := model.TaskStatus(responseItem.TaskInfo.Status)
		if (task.PrivateData.MediaAdmissionID != "" || task.PrivateData.H3AdmissionID != "") &&
			(parsedStatus == model.TaskStatusSuccess || parsedStatus == model.TaskStatusFailure) &&
			(resp.StatusCode/100 != 2 || responseItem.TaskInfo.Code != 0) {
			if err := recordPollFailure(ctx, adaptor, task, snap.Status, pollClassUnrecognized, resp.StatusCode, "Media terminal task state was not confirmed"); err != nil {
				return err
			}
			continue
		}
		if parsedStatus == model.TaskStatusUnknown || parsedStatus == "" || !knownPollStatus(parsedStatus) {
			if err := recordPollFailure(ctx, adaptor, task, snap.Status, pollClassUnrecognized, resp.StatusCode, responseItem.TaskInfo.Reason); err != nil {
				common.SysLog(common.LogText("UpdateSunoTask task error: %s", err.Error()))
			}
			continue
		}
		if httpClass == pollClassOtherClient && isNonTerminalPollStatus(parsedStatus) {
			if err := recordPollFailure(ctx, adaptor, task, snap.Status, pollClassUnrecognized, resp.StatusCode, responseItem.TaskInfo.Reason); err != nil {
				common.SysLog(common.LogText("UpdateSunoTask task error: %s", err.Error()))
			}
			continue
		}
		if isNonTerminalPollStatus(parsedStatus) {
			task.PrivateData.PollFailures = 0
		}
		if len(responseItem.TaskInfo.PluginState) > 0 {
			task.PrivateData.PluginState = responseItem.TaskInfo.PluginState
		}
		task.Status = lo.If(parsedStatus != "", parsedStatus).Else(task.Status)
		task.FailReason = lo.If(responseItem.TaskInfo.Reason != "", responseItem.TaskInfo.Reason).Else(task.FailReason)
		task.SubmitTime = lo.If(responseItem.SubmitTime != 0, responseItem.SubmitTime).Else(task.SubmitTime)
		task.StartTime = lo.If(responseItem.StartTime != 0, responseItem.StartTime).Else(task.StartTime)
		task.FinishTime = lo.If(responseItem.FinishTime != 0, responseItem.FinishTime).Else(task.FinishTime)
		if responseItem.TaskInfo.Progress != "" {
			task.Progress = responseItem.TaskInfo.Progress
		}
		if task.Status == model.TaskStatusFailure || responseItem.TaskInfo.Reason != "" && task.PrivateData.H3AdmissionID == "" && task.PrivateData.MediaAdmissionID == "" {
			logger.LogInfo(ctx, common.LogText("%s failed: %s", task.TaskID, task.FailReason))
			task.Status = model.TaskStatusFailure
			task.Progress = "100%"
		}
		if responseItem.TaskInfo.Status == model.TaskStatusSuccess {
			task.Progress = "100%"
		}
		if responseItem.Data != nil {
			task.SetData(responseItem.Data)
		} else if task.Status == model.TaskStatusSuccess || task.Status == model.TaskStatusFailure {
			logger.LogWarn(ctx, common.LogText(
				"Batch task %s reached terminal status without data; preserving existing task data",
				task.TaskID,
			))
		}
		if responseItem.TaskInfo.Url != "" {
			task.PrivateData.ResultURL = responseItem.TaskInfo.Url
		}

		isDone := task.Status == model.TaskStatusSuccess || task.Status == model.TaskStatusFailure
		terminalTransition := isDone && snap.Status != task.Status
		var won bool
		var updateErr error
		if task.PrivateData.MediaAdmissionID != "" {
			won, updateErr = model.UpdateMediaTaskWithStatus(ctx, task, snap.Status, terminalTransition)
		} else if task.PrivateData.H3AdmissionID != "" {
			won, updateErr = model.UpdateH3TaskWithStatus(ctx, task, snap.Status, terminalTransition)
		} else {
			won, updateErr = task.UpdateWithStatus(snap.Status)
		}
		if updateErr != nil {
			common.SysLog(common.LogText("UpdateSunoTask task error: %s", updateErr.Error()))
			continue
		}
		if !won {
			logger.LogWarn(ctx, common.LogText("Batch task %s already transitioned by another process, skip billing", task.TaskID))
			continue
		}
		if terminalTransition {
			diagnostic := TaskFailureDiagnostics{UpstreamHTTPStatus: resp.StatusCode}
			if responseItem.Data != nil {
				diagnostic = TaskFailureDiagnosticsFromData(task.Data, resp.StatusCode)
			}
			recordPollingTaskFailure(task, taskFailureDiagnostic{stage: "task_terminal", code: "task_failed", status: http.StatusBadGateway, evidence: diagnostic})
			finalizeTerminalTask(ctx, adaptor, task, &responseItem.TaskInfo)
		}
	}
	return nil
}

// UpdateVideoTasks 按渠道更新所有视频任务
func UpdateVideoTasks(ctx context.Context, platform constant.TaskPlatform, taskChannelM map[int][]string, taskM map[string]*model.Task) error {
	channelIDs := make([]int, 0, len(taskChannelM))
	for channelID := range taskChannelM {
		channelIDs = append(channelIDs, channelID)
	}
	sort.Ints(channelIDs)

	var wg sync.WaitGroup
	for _, channelId := range channelIDs {
		taskIds := taskChannelM[channelId]
		if len(taskIds) == 0 {
			continue
		}
		taskIds = append([]string(nil), taskIds...)

		wg.Add(1)
		gopool.Go(func() {
			defer wg.Done()
			if err := updateVideoTasks(ctx, platform, channelId, taskIds, taskM); err != nil {
				logger.LogError(ctx, common.LogText("Channel #%d failed to update video async tasks: %s", channelId, err.Error()))
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

func updateVideoTasks(ctx context.Context, platform constant.TaskPlatform, channelId int, taskIds []string, taskM map[string]*model.Task) error {
	logger.LogInfo(ctx, common.LogText("Channel #%d pending video tasks: %d", channelId, len(taskIds)))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(taskIds) == 0 {
		return nil
	}
	cacheGetChannel, err := model.CacheGetChannel(channelId)
	if err != nil {
		// Collect DB primary key IDs for bulk update (taskIds are upstream IDs, not task_id column values)
		var failedIDs []int64
		var failedTasks []*model.Task
		for _, upstreamID := range taskIds {
			if t, ok := taskM[upstreamID]; ok {
				if t.PrivateData.H3AdmissionID != "" {
					_ = model.HoldH3Unknown(ctx, t)
					continue
				}
				if t.PrivateData.MediaAdmissionID != "" {
					_ = model.HoldMediaUnknown(ctx, t)
					continue
				}
				failedIDs = append(failedIDs, t.ID)
				failedTasks = append(failedTasks, t)
			}
		}
		errUpdate := model.TaskBulkUpdateByID(failedIDs, map[string]any{
			"fail_reason": "Failed to get the channel information. Please contact the administrator",
			"status":      "FAILURE",
			"progress":    "100%",
		})
		if errUpdate != nil {
			common.SysLog(common.LogText("UpdateVideoTask error: %v", errUpdate))
		} else {
			reportFailedTasks(failedTasks, "Failed to get the channel information. Please contact the administrator")
		}
		return fmt.Errorf("CacheGetChannel failed: %w", err)
	}
	adaptor := GetTaskAdaptorFunc(platform)
	if adaptor == nil {
		return fmt.Errorf("video adaptor not found")
	}
	info := &relaycommon.RelayInfo{}
	info.ChannelMeta = &relaycommon.ChannelMeta{
		ChannelType:     cacheGetChannel.Type,
		ChannelId:       cacheGetChannel.Id,
		ChannelBaseUrl:  cacheGetChannel.GetBaseURL(),
		ChannelSetting:  cacheGetChannel.GetSetting(),
		HeadersOverride: cacheGetChannel.GetHeaderOverride(),
	}
	if cacheGetChannel.OpenAIOrganization != nil {
		info.Organization = *cacheGetChannel.OpenAIOrganization
	}
	info.ApiKey = cacheGetChannel.Key
	adaptor.Init(info)
	disablePollingSleep := cacheGetChannel.GetOtherSettings().DisableTaskPollingSleep
	for i, taskId := range taskIds {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := updateVideoSingleTask(ctx, adaptor, cacheGetChannel, taskId, taskM); err != nil {
			logger.LogError(ctx, common.LogText("Failed to update video task %s: %s", taskId, err.Error()))
		}
		if disablePollingSleep || i == len(taskIds)-1 {
			continue
		}

		// sleep 1 second between tasks for this channel only.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1 * time.Second):
		}
	}
	return nil
}

func updateVideoSingleTask(ctx context.Context, adaptor TaskPollingAdaptor, ch *model.Channel, taskId string, taskM map[string]*model.Task) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	baseURL := constant.GetChannelBaseURL(ch.Type)
	if ch.GetBaseURL() != "" {
		baseURL = ch.GetBaseURL()
	}
	proxy := ch.GetSetting().Proxy

	task := taskM[taskId]
	if task == nil {
		logger.LogError(ctx, common.LogText("Task %s not found in taskM", taskId))
		return fmt.Errorf("task %s not found", taskId)
	}
	if model.MediaLegacyIdentityUnknown(task) {
		return nil
	}
	if task.PrivateData.H3AdmissionID != "" || task.PrivateData.MediaAdmissionID != "" {
		if !model.MediaTaskRouteMatches(task, ch) {
			if task.PrivateData.MediaAdmissionID != "" {
				return model.HoldMediaUnknown(ctx, task)
			}
			return model.HoldH3Unknown(ctx, task)
		}
	}
	key := ch.Key

	privateData := task.PrivateData
	if privateData.Key != "" {
		key = privateData.Key
	}
	snap := task.Snapshot()
	resp, err := adaptor.FetchTask(baseURL, key, task, proxy)
	if err != nil {
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassTransport, 0, err.Error())
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassTransport, resp.StatusCode, err.Error())
	}

	logger.LogDebug(ctx, "updateVideoSingleTask response: %s", responseBody)

	switch classifyPollHTTP(resp.StatusCode) {
	case pollClassNotFound:
		logger.LogWarn(ctx, common.LogText("task %s poll %s (failures=%d, http=%d): %s", task.TaskID, pollClassNotFound, task.PrivateData.PollFailures, resp.StatusCode, unrecognizedPollDetail("", responseBody)))
		return failTaskFromPoll(ctx, adaptor, task, snap.Status, "Upstream task not found", taskFailureDiagnostic{stage: "task_poll", code: pollClassNotFound, status: resp.StatusCode, detail: unrecognizedPollDetail("", responseBody)})
	case pollClassAuth:
		logger.LogWarn(ctx, common.LogText("task poll auth failure channel_id=%d task=%s http=%d", ch.Id, task.TaskID, resp.StatusCode))
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassAuth, resp.StatusCode, unrecognizedPollDetail("", responseBody))
	case pollClassTransient:
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassTransient, resp.StatusCode, unrecognizedPollDetail("", responseBody))
	}

	taskResult := &relaycommon.TaskInfo{}
	// try parse as New API response format
	var responseItems taskdto.TaskResponse[model.Task]
	if err = common.Unmarshal(responseBody, &responseItems); task.PrivateData.H3AdmissionID == "" && task.PrivateData.MediaAdmissionID == "" && err == nil && responseItems.IsSuccess() {
		logger.LogDebug(ctx, "updateVideoSingleTask parsed as new api response format: %+v", responseItems)
		t := responseItems.Data
		taskResult.TaskID = t.TaskID
		taskResult.Status = string(t.Status)
		taskResult.Url = t.GetResultURL()
		taskResult.Progress = t.Progress
		taskResult.Reason = t.FailReason
		task.Data = t.Data
	} else if taskResult, err = adaptor.ParseTaskResult(task, resp, responseBody); err != nil {
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassHookError, resp.StatusCode, err.Error())
	}

	logger.LogDebug(ctx, "updateVideoSingleTask taskResult: %+v", taskResult)

	parsedStatus := model.TaskStatus(taskResult.Status)
	if (task.PrivateData.H3AdmissionID != "" || task.PrivateData.MediaAdmissionID != "") && (parsedStatus == model.TaskStatusSuccess || parsedStatus == model.TaskStatusFailure) && (resp.StatusCode/100 != 2 || taskResult.Code != 0) {
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassUnrecognized, resp.StatusCode, "Media terminal task state was not confirmed")
	}
	if parsedStatus == model.TaskStatusUnknown || parsedStatus == "" || !knownPollStatus(parsedStatus) {
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassUnrecognized, resp.StatusCode, unrecognizedPollDetail(taskResult.Reason, responseBody))
	}
	if classifyPollHTTP(resp.StatusCode) == pollClassOtherClient && isNonTerminalPollStatus(parsedStatus) {
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassUnrecognized, resp.StatusCode, unrecognizedPollDetail(taskResult.Reason, responseBody))
	}

	task.Data = redactVideoResponseBody(responseBody)
	if len(taskResult.PluginState) > 0 {
		task.PrivateData.PluginState = taskResult.PluginState
	}
	if isNonTerminalPollStatus(parsedStatus) {
		task.PrivateData.PollFailures = 0
	}

	now := time.Now().Unix()
	shouldFinalizeBilling := false

	task.Status = parsedStatus
	switch parsedStatus {
	case model.TaskStatusSubmitted:
		task.Progress = taskcommon.ProgressSubmitted
	case model.TaskStatusQueued:
		task.Progress = taskcommon.ProgressQueued
	case model.TaskStatusInProgress:
		task.Progress = taskcommon.ProgressInProgress
		if task.StartTime == 0 {
			task.StartTime = now
		}
	case model.TaskStatusSuccess:
		task.Progress = taskcommon.ProgressComplete
		if task.FinishTime == 0 {
			task.FinishTime = now
		}
		if strings.HasPrefix(taskResult.Url, "data:") {
			// data: URI (e.g. Vertex base64 encoded video) — keep in Data, not in ResultURL
			task.PrivateData.ResultURL = taskcommon.BuildProxyURL(task.TaskID)
		} else if taskResult.Url != "" {
			// Direct upstream URL (e.g. Kling, Ali, Doubao, etc.)
			task.PrivateData.ResultURL = taskResult.Url
		} else {
			// No URL from adaptor — construct proxy URL using public task ID
			task.PrivateData.ResultURL = taskcommon.BuildProxyURL(task.TaskID)
		}
		shouldFinalizeBilling = true
	case model.TaskStatusFailure:
		logger.LogJson(ctx, common.LogText("Task %s failed", taskId), task)
		task.Status = model.TaskStatusFailure
		task.Progress = taskcommon.ProgressComplete
		if task.FinishTime == 0 {
			task.FinishTime = now
		}
		task.FailReason = taskResult.Reason
		logger.LogInfo(ctx, common.LogText("Task %s failed: %s", task.TaskID, task.FailReason))
		taskResult.Progress = taskcommon.ProgressComplete
		shouldFinalizeBilling = true
	}
	if taskResult.Progress != "" {
		task.Progress = taskResult.Progress
	}

	isDone := task.Status == model.TaskStatusSuccess || task.Status == model.TaskStatusFailure
	if isDone && snap.Status != task.Status {
		var won bool
		var err error
		if task.PrivateData.H3AdmissionID != "" {
			won, err = model.UpdateH3TaskWithStatus(ctx, task, snap.Status, true)
		} else if task.PrivateData.MediaAdmissionID != "" {
			won, err = model.UpdateMediaTaskWithStatus(ctx, task, snap.Status, true)
		} else {
			won, err = task.UpdateWithStatus(snap.Status)
		}
		if err != nil {
			logger.LogError(ctx, common.LogText("UpdateWithStatus failed for task %s: %s", task.TaskID, err.Error()))
			shouldFinalizeBilling = false
		} else if !won {
			logger.LogWarn(ctx, common.LogText("Task %s CAS lost or no-op update, skip billing", task.TaskID))
			shouldFinalizeBilling = false
		} else {
			recordPollingTaskFailure(task, taskFailureDiagnostic{stage: "task_terminal", code: "task_failed", status: http.StatusBadGateway, evidence: TaskFailureDiagnosticsFromData(task.Data, resp.StatusCode)})
		}
	} else if !snap.Equal(task.Snapshot()) {
		if _, err := task.UpdateWithStatus(snap.Status); err != nil {
			logger.LogError(ctx, common.LogText("Failed to update task %s: %s", task.TaskID, err.Error()))
		}
	} else {
		// No changes, skip update
		logger.LogDebug(ctx, "No update needed for task %s", task.TaskID)
	}

	if shouldFinalizeBilling {
		finalizeTerminalTask(ctx, adaptor, task, taskResult)
	}

	return nil
}

// finalizeTerminalTask 终态统一收尾（状态 CAS 赢家调用，恰好一次）：采样 + 结算 + 失败兜底退款。
func finalizeTerminalTask(ctx context.Context, adaptor TaskPollingAdaptor, task *model.Task, taskResult *relaycommon.TaskInfo) {
	if task.PrivateData.MediaAdmissionID != "" {
		review, err := model.MediaBillingNeedsReview(ctx, task.PrivateData.MediaAdmissionID)
		if err != nil || review {
			logger.LogWarn(ctx, "Media task terminal confirmed; billing requires administrator reconciliation")
			return
		}
	}
	if task.PrivateData.H3AdmissionID != "" {
		review, err := model.H3BillingNeedsReview(ctx, task.PrivateData.H3AdmissionID)
		if err != nil || review {
			logger.LogWarn(ctx, "H3 task terminal confirmed; billing requires administrator reconciliation")
			return
		}
	}
	perfmetrics.RecordTaskResult(task, taskResult)
	billingSettled := settleTaskBillingOnComplete(ctx, adaptor, task, taskResult)
	if task.Status == model.TaskStatusFailure && !billingSettled && task.Quota != 0 {
		RefundTaskQuota(ctx, task, task.FailReason)
	}
	reportFinalTask(task)
}

func redactVideoResponseBody(body []byte) []byte {
	// Only the redacted members change; the rest keeps the upstream bytes.
	if !ojson.ValidBytes(body) || !ojson.GetBytesNoCopy(body, "@this").IsObject() {
		return body
	}
	doc := ojson.NewDoc(body)
	if resp := ojson.GetBytesNoCopy(body, "response"); resp.IsObject() {
		_ = doc.Delete("response.bytesBase64Encoded")
		if video := resp.Get("video"); video.Type == ojson.String {
			_ = doc.Set("response.video", truncateBase64(video.Str))
		}
		if videos := resp.Get("videos"); videos.IsArray() {
			for i, video := range videos.Array() {
				if video.IsObject() {
					_ = doc.Delete(fmt.Sprintf("response.videos.%d.bytesBase64Encoded", i))
				}
			}
		}
	}
	if steps := ojson.GetBytesNoCopy(body, "steps"); steps.IsArray() {
		for i, step := range steps.Array() {
			parts := step.Get("content")
			if !parts.IsArray() {
				continue
			}
			for j, part := range parts.Array() {
				if part.Get("type").String() == "video" {
					_ = doc.Delete(fmt.Sprintf("steps.%d.content.%d.data", i, j))
				}
			}
		}
	}
	return doc.Bytes()
}

func truncateBase64(s string) string {
	const maxKeep = 256
	if len(s) <= maxKeep {
		return s
	}
	return s[:maxKeep] + "..."
}

// settleTaskBillingOnComplete 任务完成时的统一计费调整。
// 返回 true 表示用量结算路径已接管最终计费；失败任务仅在返回 false 时补做全额退款。
// 优先级：1. tiered snapshot → 2. adaptor 调整 → 3. token 重算。
//
// 表达式求值失败会保留预扣额度，因此也视为已接管，避免错误全退。
func settleTaskBillingOnComplete(ctx context.Context, adaptor TaskPollingAdaptor, task *model.Task, taskResult *relaycommon.TaskInfo) bool {
	if bc := task.PrivateData.BillingContext; bc != nil && bc.TieredSnapshot != nil {
		// 用量表达式结算只适用于成功任务；失败任务由调用方全额退款。
		if task.Status == model.TaskStatusFailure {
			return false
		}
		result, usageFacts, err := EvaluateTaskCompletionUsage(bc.TieredSnapshot, taskResult.UsageFacts)
		if err != nil {
			logger.LogWarn(ctx, common.LogText("task %s expression settlement failed, keeping the pre-consumed quota: %v", task.TaskID, err))
			return true
		}
		if result.Clamp != nil {
			logger.LogWarn(ctx, common.LogText("task %s expression settlement quota was clamped: %+v", task.TaskID, result.Clamp))
		}
		bc.TieredSnapshot.UsageFacts = usageFacts
		bc.TieredSnapshot.EstimatedTier = result.MatchedTier
		RecalculateTaskQuota(ctx, task, result.ActualQuotaAfterGroup, common.NewMessage("Settled by the task usage expression"), result.Clamp)
		return true
	}
	// 按次计费的成功任务保持预扣；失败任务由调用方全额退款。
	if bc := task.PrivateData.BillingContext; bc != nil && bc.PerCallBilling {
		logger.LogInfo(ctx, common.LogText("task %s is billed per request, skipping difference settlement", task.TaskID))
		return false
	}
	// 优先让 adaptor 决定最终额度。
	if actualQuota := adaptor.AdjustBillingOnComplete(task, taskResult); actualQuota > 0 {
		RecalculateTaskQuota(ctx, task, actualQuota, common.NewMessage("Adjusted by the channel adaptor"))
		return true
	}
	// 回退到 token 重算。
	tokens := taskResult.TotalTokens
	if tokens == 0 && taskResult.CompletionTokens > 0 {
		tokens = taskResult.CompletionTokens
	}
	if tokens > 0 {
		return RecalculateTaskQuotaByTokens(ctx, task, tokens)
	}
	return false
}

func classifyPollHTTP(statusCode int) string {
	switch {
	case statusCode >= 200 && statusCode < 300:
		return pollClassOK
	case statusCode == http.StatusNotFound || statusCode == http.StatusGone:
		return pollClassNotFound
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		return pollClassAuth
	case statusCode == http.StatusTooManyRequests || statusCode >= 500:
		return pollClassTransient
	case statusCode >= 400 && statusCode < 500:
		return pollClassOtherClient
	default:
		return pollClassTransient
	}
}

func knownPollStatus(status model.TaskStatus) bool {
	switch status {
	case model.TaskStatusNotStart, model.TaskStatusSubmitted, model.TaskStatusQueued, model.TaskStatusInProgress, model.TaskStatusSuccess, model.TaskStatusFailure:
		return true
	default:
		return false
	}
}

func isNonTerminalPollStatus(status model.TaskStatus) bool {
	switch status {
	case model.TaskStatusNotStart, model.TaskStatusSubmitted, model.TaskStatusQueued, model.TaskStatusInProgress:
		return true
	default:
		return false
	}
}

// unrecognizedPollDetail pairs the plugin's reason with a bounded copy of the
// upstream body so the WARN line is enough to diagnose a parser gap.
func unrecognizedPollDetail(reason string, body []byte) string {
	const maxBodyChars = 512
	redacted := string(redactVideoResponseBody(body))
	if len(redacted) > maxBodyChars {
		redacted = redacted[:maxBodyChars] + "…"
	}
	if strings.TrimSpace(reason) == "" {
		return "body=" + redacted
	}
	return reason + "; body=" + redacted
}

func recordPollFailure(ctx context.Context, adaptor TaskPollingAdaptor, task *model.Task, fromStatus model.TaskStatus, class string, statusCode int, detail string) error {
	if task.PrivateData.MediaAdmissionID != "" {
		task.PrivateData.PollFailures++
		task.Status, task.Progress, task.FinishTime = model.TaskStatusUnknown, "0%", 0
		if _, err := model.UpdateMediaTaskWithStatus(ctx, task, fromStatus, false); err != nil {
			return err
		}
		return model.HoldMediaUnknown(ctx, task)
	}
	if task.PrivateData.H3AdmissionID != "" {
		task.PrivateData.PollFailures++
		task.Status = model.TaskStatusUnknown
		task.Progress = "0%"
		task.FinishTime = 0
		if _, err := model.UpdateH3TaskWithStatus(ctx, task, fromStatus, false); err != nil {
			return err
		}
		return model.HoldH3Unknown(ctx, task)
	}
	task.PrivateData.PollFailures++
	// TASK_POLL_MAX_FAILURES <= 0 disables the consecutive-failure cutoff, matching
	// TASK_TIMEOUT_MINUTES semantics; the 72h sweep (TASK_TIMEOUT_MINUTES default
	// 4320) remains the only backstop.
	giveUp := constant.TaskPollMaxFailures > 0 && task.PrivateData.PollFailures >= constant.TaskPollMaxFailures
	if giveUp || class == pollClassUnrecognized || class == pollClassHookError {
		// The redacted body is intentionally not persisted to Task.Data on these
		// paths, and the fail reason of a task that is given up is a fixed
		// sentence, so the WARN line is the only operator-visible copy of the
		// class, the status and what the plugin could not interpret.
		logger.LogWarn(ctx, common.LogText("task %s poll %s (failures=%d, http=%d): %s", task.TaskID, class, task.PrivateData.PollFailures, statusCode, detail))
	}
	if giveUp {
		return failTaskFromPoll(ctx, adaptor, task, fromStatus, "Failed to query the upstream task status", taskFailureDiagnostic{stage: "task_poll", code: class, status: statusCode, detail: detail})
	}
	if _, err := task.UpdateWithStatus(fromStatus); err != nil {
		return err
	}
	return nil
}

func recordPollFailureForTasks(ctx context.Context, adaptor TaskPollingAdaptor, tasks []*model.Task, class string, statusCode int, detail string) error {
	var firstErr error
	for _, task := range tasks {
		if task == nil {
			continue
		}
		if err := recordPollFailure(ctx, adaptor, task, task.Status, class, statusCode, detail); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

type taskFailureDiagnostic struct {
	stage    string
	code     string
	status   int
	detail   string
	evidence TaskFailureDiagnostics
}

// recordPollingTaskFailure records diagnostics only; callers retain ownership
// of the pre-existing billing/finalization path and confirm the status CAS.
func recordPollingTaskFailure(task *model.Task, diagnostics ...taskFailureDiagnostic) {
	diagnostic := taskFailureDiagnostic{stage: "task_terminal", code: "task_failed", status: http.StatusBadGateway}
	if len(diagnostics) > 0 {
		diagnostic = diagnostics[0]
	}
	// Poll failures carry a response status only when FetchTask actually returned
	// one; transport failures pass zero. Do not reuse a previous task snapshot.
	if diagnostic.stage == "task_poll" {
		diagnostic.evidence.UpstreamHTTPStatus = diagnostic.status
	}
	RecordTaskFailure(task, diagnostic.stage, diagnostic.code, diagnostic.status, diagnostic.detail, diagnostic.evidence)
}

func failTaskFromPoll(ctx context.Context, adaptor TaskPollingAdaptor, task *model.Task, fromStatus model.TaskStatus, reason string, diagnostic ...taskFailureDiagnostic) error {
	if task.PrivateData.H3AdmissionID != "" || task.PrivateData.MediaAdmissionID != "" {
		return recordPollFailure(ctx, adaptor, task, fromStatus, pollClassUnrecognized, 0, "Media query did not establish a provider terminal state")
	}
	now := time.Now().Unix()
	task.Status = model.TaskStatusFailure
	task.Progress = taskcommon.ProgressComplete
	if task.FinishTime == 0 {
		task.FinishTime = now
	}
	task.FailReason = reason
	won, err := task.UpdateWithStatus(fromStatus)
	if err != nil {
		return err
	}
	if !won {
		return nil
	}
	if fromStatus != model.TaskStatusSuccess && fromStatus != model.TaskStatusFailure {
		recordPollingTaskFailure(task, diagnostic...)
	}
	finalizeTerminalTask(ctx, adaptor, task, relaycommon.FailTaskInfo(reason))
	return nil
}

func failTasksFromPoll(ctx context.Context, adaptor TaskPollingAdaptor, tasks []*model.Task, reason string, diagnostic ...taskFailureDiagnostic) error {
	var firstErr error
	for _, task := range tasks {
		if task == nil {
			continue
		}
		if err := failTaskFromPoll(ctx, adaptor, task, task.Status, reason, diagnostic...); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
