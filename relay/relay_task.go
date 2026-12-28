package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/codebloom"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
)

type TaskSubmitResult struct {
	UpstreamTaskID string
	TaskData       []byte
	ClientResponse any
	Platform       constant.TaskPlatform
	Quota          int
	Immediate      *relaycommon.TaskInfo
	PluginState    []byte
	//PerCallPrice   types.PriceData
}

// ResolveOriginTask 处理基于已有任务的提交（remix / continuation）：
// 查找原始任务、从中提取模型名称、将渠道锁定到原始任务的渠道
// （通过 info.LockedChannel，重试时复用同一渠道并轮换 key），
// 以及提取 OtherRatios（时长、分辨率）。
// 该函数在控制器的重试循环之前调用一次，其结果通过 info 字段和上下文持久化。
func ResolveOriginTask(c *gin.Context, info *relaycommon.RelayInfo) *dto.TaskError {
	// 检测 remix action
	path := c.Request.URL.Path
	if strings.Contains(path, "/v1/videos/") && strings.HasSuffix(path, "/remix") {
		info.Action = constant.TaskActionRemix
	}

	// 提取 remix 任务的 video_id
	if info.Action == constant.TaskActionRemix {
		videoID := c.Param("video_id")
		if strings.TrimSpace(videoID) == "" {
			return service.TaskErrorWrapperLocal(fmt.Errorf("video_id is required"), "invalid_request", http.StatusBadRequest)
		}
		info.OriginTaskID = videoID
	}

	if info.OriginTaskID == "" {
		return nil
	}

	// 查找原始任务
	originTask, exist, err := model.GetByTaskId(info.UserId, info.OriginTaskID)
	if err != nil {
		return service.TaskErrorWrapper(err, "get_origin_task_failed", http.StatusInternalServerError, common.UpstreamAddresses(c)...)
	}
	if !exist {
		return service.TaskErrorWrapperLocal(errors.New("task_origin_not_exist"), "task_not_exist", http.StatusBadRequest)
	}

	// 从原始任务推导模型名称
	if info.OriginModelName == "" {
		if originTask.Properties.OriginModelName != "" {
			info.OriginModelName = originTask.Properties.OriginModelName
		} else if originTask.Properties.UpstreamModelName != "" {
			info.OriginModelName = originTask.Properties.UpstreamModelName
		} else {
			var taskData map[string]any
			_ = common.Unmarshal(originTask.Data, &taskData)
			if m, ok := taskData["model"].(string); ok && m != "" {
				info.OriginModelName = m
			}
		}
	}

	// 锁定到原始任务的渠道（重试时复用同一渠道，轮换 key）
	ch, err := model.GetChannelById(originTask.ChannelId, true)
	if err != nil {
		return service.TaskErrorWrapperLocal(err, "channel_not_found", http.StatusBadRequest)
	}
	if ch.Status != common.ChannelStatusEnabled {
		return service.TaskErrorWrapperLocal(errors.New("the channel of the origin task is disabled"), "task_channel_disable", http.StatusBadRequest)
	}
	info.LockedChannel = ch

	if originTask.ChannelId != info.ChannelId {
		key, _, newAPIError := ch.GetNextEnabledKey()
		if newAPIError != nil {
			return service.TaskErrorWrapper(newAPIError, "channel_no_available_key", newAPIError.StatusCode, common.UpstreamAddresses(c)...)
		}
		common.SetContextKey(c, constant.ContextKeyChannelKey, key)
		common.SetContextKey(c, constant.ContextKeyChannelType, ch.Type)
		common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, ch.GetBaseURL())
		common.SetContextKey(c, constant.ContextKeyChannelId, originTask.ChannelId)

		info.ChannelBaseUrl = ch.GetBaseURL()
		info.ChannelId = originTask.ChannelId
		info.ChannelType = ch.Type
		info.ApiKey = key
	}

	// 提取 remix 参数（时长、分辨率 → OtherRatios）
	if info.Action == constant.TaskActionRemix {
		if originTask.PrivateData.BillingContext != nil {
			// 新的 remix 逻辑：直接从原始任务的 BillingContext 中提取 OtherRatios（如果存在）
			for s, f := range originTask.PrivateData.BillingContext.OtherRatios {
				info.PriceData.AddOtherRatio(s, f)
			}
		} else {
			// 旧的 remix 逻辑：直接从 task data 解析 seconds 和 size（如果存在）
			var taskData map[string]any
			_ = common.Unmarshal(originTask.Data, &taskData)
			secondsStr, _ := taskData["seconds"].(string)
			seconds, _ := strconv.Atoi(secondsStr)
			if seconds <= 0 {
				seconds = 4
			}
			// 历史任务数据可能包含未经校验的时长，作为计费乘数前必须钳制
			if seconds > relaycommon.MaxTaskDurationSeconds {
				seconds = relaycommon.MaxTaskDurationSeconds
			}
			sizeStr, _ := taskData["size"].(string)
			info.PriceData.AddOtherRatio("seconds", float64(seconds))
			info.PriceData.AddOtherRatio("size", 1)
			if sizeStr == "1792x1024" || sizeStr == "1024x1792" {
				info.PriceData.AddOtherRatio("size", 1.666667)
			}
		}
	}

	return nil
}

// ApplyChannelPin copies plugin-declared origin-task facts from the prepare
// context onto RelayInfo and, when the resolved pin retries on the same
// channel, writes LockedChannel. ResolveOriginTask is unchanged.
func ApplyChannelPin(c *gin.Context, info *relaycommon.RelayInfo) *dto.TaskError {
	if info == nil {
		return nil
	}
	if info.TaskRelayInfo == nil {
		info.TaskRelayInfo = &relaycommon.TaskRelayInfo{}
	}
	if tasks, ok := common.GetContextKeyType[[]*model.Task](c, constant.ContextKeyOriginTasks); ok {
		refs := make([]relaycommon.OriginTaskRef, 0, len(tasks))
		for _, task := range tasks {
			if task == nil {
				continue
			}
			refs = append(refs, relaycommon.OriginTaskRef{
				TaskID:         task.TaskID,
				UpstreamTaskID: task.GetUpstreamTaskID(),
				Action:         task.Action,
				Status:         string(task.Status),
				Data:           append([]byte(nil), task.Data...),
			})
		}
		info.OriginTasks = refs
	}
	pin, found, _ := service.GetChannelConstraints(c).ResolvedPin()
	if !found || pin.RetryMode != dto.PinRetrySameChannel {
		return nil
	}
	ch, err := model.CacheGetChannel(pin.ChannelId)
	if err != nil {
		return service.TaskErrorWrapperLocal(err, "origin_task_channel_disabled", http.StatusBadRequest)
	}
	if ch.Status != common.ChannelStatusEnabled {
		return service.TaskErrorWrapperLocal(errors.New("the channel of the origin task is disabled"), "origin_task_channel_disabled", http.StatusBadRequest)
	}
	info.LockedChannel = ch
	return nil
}

// ApplyOriginTaskAffinity is the compatibility name for ApplyChannelPin.
func ApplyOriginTaskAffinity(c *gin.Context, info *relaycommon.RelayInfo) *dto.TaskError {
	return ApplyChannelPin(c, info)
}

const taskCatalogBudgetKey = "host_task_catalog_budget"
const taskCatalogRejectionKey = "host_task_catalog_rejection"

type taskCatalogCandidateBudget struct{ Deadline time.Time }
type taskCatalogUnsentRejection struct {
	Info                               *relaycommon.RelayInfo
	Error                              *dto.TaskError
	ChannelID                          int
	Key, RequestedModel, UpstreamModel string
}

// BeginTaskCatalogCandidateBudget bounds discovery only. Its context never
// becomes the actual provider POST context, which keeps the normal send fence.
func BeginTaskCatalogCandidateBudget(c *gin.Context) {
	c.Set(taskCatalogBudgetKey, taskCatalogCandidateBudget{Deadline: time.Now().Add(20 * time.Second)})
	c.Set(taskCatalogRejectionKey, nil)
}

func TaskCatalogCandidateBudgetAvailable(c *gin.Context) bool {
	value, _ := c.Get(taskCatalogBudgetKey)
	budget, ok := value.(taskCatalogCandidateBudget)
	return ok && time.Now().Before(budget.Deadline)
}

// ConsumeTaskCatalogUnsentRejection accepts only the host's exact preflight
// error for this selected route/key. Error text, HTTP status and client JSON
// alone cannot authorize switching a provider candidate.
func ConsumeTaskCatalogUnsentRejection(c *gin.Context, info *relaycommon.RelayInfo, taskErr *dto.TaskError) bool {
	value, _ := c.Get(taskCatalogRejectionKey)
	c.Set(taskCatalogRejectionKey, nil)
	proof, ok := value.(taskCatalogUnsentRejection)
	return ok && info != nil && info.ChannelMeta != nil && taskErr != nil && proof.Info == info && proof.Error == taskErr &&
		proof.ChannelID == info.ChannelId && proof.Key == info.ApiKey && proof.Key == common.GetContextKeyString(c, constant.ContextKeyChannelKey) &&
		proof.RequestedModel == info.OriginModelName && proof.UpstreamModel == info.UpstreamModelName &&
		service.MediaSubmissionFromContext(c) == nil && service.H3SubmissionFromContext(c) == nil && info.Billing == nil &&
		taskErr.LocalError && taskErr.NoRetry && (taskErr.Code == "model_not_available" || taskErr.Code == "video_duration_unavailable" || taskErr.Code == "upstream_catalog_unverified")
}

func taskCatalogPreflightRejection(c *gin.Context, info *relaycommon.RelayInfo, unavailable *service.BlackrxModelAvailabilityError) *dto.TaskError {
	taskErr := service.TaskErrorWrapperLocal(unavailable, unavailable.Code, unavailable.HTTPStatus)
	taskErr.NoRetry = true
	if info != nil && info.ChannelMeta != nil && service.MediaSubmissionFromContext(c) == nil && service.H3SubmissionFromContext(c) == nil && info.Billing == nil &&
		(unavailable.Code == "model_not_available" || unavailable.Code == "video_duration_unavailable" || unavailable.Code == "upstream_catalog_unverified") {
		c.Set(taskCatalogRejectionKey, taskCatalogUnsentRejection{Info: info, Error: taskErr, ChannelID: info.ChannelId, Key: info.ApiKey, RequestedModel: info.OriginModelName, UpstreamModel: info.UpstreamModelName})
	}
	return taskErr
}

// RelayTaskSubmit 完成 task 提交的全部流程（每次尝试调用一次）：
// 刷新渠道元数据 → 确定 platform/adaptor → 验证请求 →
// 估算计费(EstimateBilling) → 计算价格 → 预扣费（重试时补足差额）→
// 构建/发送/解析上游请求 → 提交后计费调整(AdjustBillingOnSubmit)。
// 共享控制器编排负责未落库退款、最终额度预留、落库和结算。
func RelayTaskSubmit(c *gin.Context, info *relaycommon.RelayInfo) (_ *TaskSubmitResult, taskErr *dto.TaskError) {
	if configErr := service.CaptureModelConfiguration(c, info.OriginModelName); configErr != nil {
		return nil, service.TaskErrorFromAPIError(configErr)
	}
	c.Set(taskCatalogRejectionKey, nil)
	info.InitChannelMeta(c)
	if !codebloom.PubliclyAvailable(info.OriginModelName) {
		rejected := service.TaskErrorWrapperLocal(errors.New("The selected model is not available"), "model_not_available", http.StatusBadRequest)
		rejected.NoRetry = true
		return nil, rejected
	}

	// The attempt's late request plugins see the client body before it is
	// validated and priced; a changed body is decoded again.
	if changed, apiErr := requestplugin.TaskAttempt(c, info); apiErr != nil {
		return nil, requestplugin.TaskError(apiErr)
	} else if changed {
		if taskErr := middleware.RefreshTaskPluginRequest(c); taskErr != nil {
			return nil, taskErr
		}
	}

	// 1. 确定 platform → 创建适配器 → 验证请求
	platform := constant.TaskPlatform(c.GetString("platform"))
	if platform == "" {
		platform = GetTaskPlatform(c)
	}
	if candidate, ok := codebloom.Lookup(info.OriginModelName); ok && (candidate.Kind != "image" || platform != "codebloom-image") {
		rejected := service.TaskErrorWrapperLocal(errors.New("This model requires its declared generation endpoint"), "model_endpoint_unavailable", http.StatusBadRequest)
		rejected.NoRetry = true
		return nil, rejected
	}
	platform, adaptor := getTaskAdaptorForRequest(c, platform)
	if adaptor == nil {
		code, message := TaskPlatformUnavailableError(platform)
		return nil, service.TaskErrorWrapperLocal(errors.New(message), code, http.StatusBadRequest)
	}
	// buildSubmitRequest runs during validation and the unreleased plugin
	// contract exposes this host-generated id to that hook.
	if queueTaskID := service.VideoQueueTaskID(c); queueTaskID != "" {
		if info.PublicTaskID != "" && info.PublicTaskID != queueTaskID {
			return nil, service.TaskErrorWrapperLocal(model.ErrVideoQueueState, "video_queue_state_unconfirmed", http.StatusServiceUnavailable)
		}
		info.PublicTaskID = queueTaskID
	}
	if info.PublicTaskID == "" {
		info.PublicTaskID = model.GenerateTaskID()
	}
	adaptor.Init(info)
	// Plugin submit hooks run during ValidateRequestAndSetAction and cache the
	// upstream body. OriginModelName is already seeded on that line (protocol
	// resolved_task_model, legacy submit, or GenRelayInfo original_model), so
	// map before validation. The empty-name CoverTaskActionToModelName
	// synthesis happens after validate and cannot move; skip the late block
	// when early mapping ran so a chain is never applied twice.
	mappedBeforeValidate := info.OriginModelName != ""
	if mappedBeforeValidate {
		info.UpstreamModelName = info.OriginModelName
		if err := helper.ModelMappedHelper(c, info, nil); err != nil {
			return nil, service.TaskErrorWrapperLocal(err, "model_mapping_failed", http.StatusBadRequest)
		}
	}
	// Availability is checked against this account before admission or funds.
	// Historical retrieval never enters this fence and keeps its original ID.
	if platform == "blackrxai-video" {
		value, _ := c.Get(taskCatalogBudgetKey)
		budget, ok := value.(taskCatalogCandidateBudget)
		if !ok {
			BeginTaskCatalogCandidateBudget(c)
			value, _ = c.Get(taskCatalogBudgetKey)
			budget = value.(taskCatalogCandidateBudget)
		}
		catalogCtx, cancelCatalog := context.WithDeadline(c.Request.Context(), budget.Deadline)
		defer cancelCatalog()
		if catalogCtx.Err() != nil {
			return nil, taskCatalogPreflightRejection(c, info, &service.BlackrxModelAvailabilityError{Code: "upstream_catalog_unverified", HTTPStatus: http.StatusServiceUnavailable})
		}
		catalogChannel, err := model.GetChannelById(info.ChannelId, true)
		if err != nil {
			return nil, service.TaskErrorWrapperLocal(err, "upstream_catalog_unverified", http.StatusServiceUnavailable)
		}
		if err := service.CheckBlackrxModelAvailability(catalogCtx, catalogChannel, info.ApiKey, info.OriginModelName, info.UpstreamModelName); err != nil {
			var unavailable *service.BlackrxModelAvailabilityError
			if errors.As(err, &unavailable) {
				return nil, taskCatalogPreflightRejection(c, info, unavailable)
			}
			return nil, service.TaskErrorWrapperLocal(err, "upstream_catalog_unverified", http.StatusServiceUnavailable)
		}
		// Resolve the installed plugin's exact duration, including its default,
		// before reserving a slot or money. Live discovery may only narrow it.
		if taskErr := adaptor.ValidateRequestAndSetAction(c, info); taskErr != nil {
			return nil, taskErr
		}
		usageProvider, supported := adaptor.(channel.TaskValidatedUsageFactsProvider)
		if !supported {
			return nil, service.TaskErrorWrapperLocal(errors.New("Video duration could not be verified"), "video_duration_unavailable", http.StatusBadRequest)
		}
		facts, usageErr := usageProvider.ExtractUsageFactsValidated(c, info)
		if usageErr != nil {
			return nil, service.TaskErrorWrapperLocal(usageErr, "plugin_usage_invalid", http.StatusBadRequest)
		}
		encoded, encodeErr := common.Marshal(facts)
		var duration struct {
			Seconds float64 `json:"seconds"`
		}
		if encodeErr != nil || common.Unmarshal(encoded, &duration) != nil || math.IsNaN(duration.Seconds) || math.IsInf(duration.Seconds, 0) || duration.Seconds < 1 || duration.Seconds > relaycommon.MaxTaskDurationSeconds || math.Trunc(duration.Seconds) != duration.Seconds {
			return nil, service.TaskErrorWrapperLocal(errors.New("Video duration could not be verified"), "video_duration_unavailable", http.StatusBadRequest)
		}
		if catalogCtx.Err() != nil {
			return nil, taskCatalogPreflightRejection(c, info, &service.BlackrxModelAvailabilityError{Code: "upstream_catalog_unverified", HTTPStatus: http.StatusServiceUnavailable})
		}
		if err := service.CheckBlackrxVideoDuration(catalogCtx, catalogChannel, info.ApiKey, info.OriginModelName, info.UpstreamModelName, int(duration.Seconds)); err != nil {
			var unavailable *service.BlackrxModelAvailabilityError
			if errors.As(err, &unavailable) {
				return nil, taskCatalogPreflightRejection(c, info, unavailable)
			}
			return nil, service.TaskErrorWrapperLocal(err, "upstream_catalog_unverified", http.StatusServiceUnavailable)
		}
	}
	if taskErr := service.PrepareH3Submission(c, info, platform); taskErr != nil {
		return nil, taskErr
	}
	if taskErr := service.PrepareMediaSubmission(c, info, platform); taskErr != nil {
		return nil, taskErr
	}
	if platform != "blackrxai-video" {
		if taskErr := adaptor.ValidateRequestAndSetAction(c, info); taskErr != nil {
			return nil, taskErr
		}
	}

	// 2. 确定模型名称
	modelName := info.OriginModelName
	if modelName == "" {
		modelName = service.CoverTaskActionToModelName(platform, info.Action)
	}

	if !mappedBeforeValidate {
		info.OriginModelName = modelName
		info.UpstreamModelName = modelName
		if err := helper.ModelMappedHelper(c, info, nil); err != nil {
			return nil, service.TaskErrorWrapperLocal(err, "model_mapping_failed", http.StatusBadRequest)
		}
	}

	var configuredFacts map[string]any
	if service.CapturedModelConfigurationVersion(c) != "" {
		if provider, ok := adaptor.(channel.TaskValidatedUsageFactsProvider); ok {
			var factErr error
			configuredFacts, factErr = provider.ExtractUsageFactsValidated(c, info)
			if factErr != nil {
				return nil, service.TaskErrorWrapperLocal(factErr, "plugin_usage_invalid", http.StatusBadRequest)
			}
		}
	}
	canonicalRequest, _ := c.Get("task_request")
	releaseConfiguration, configErr := service.LockModelConfiguration(c, modelName, canonicalRequest, configuredFacts)
	if configErr != nil {
		return nil, service.TaskErrorFromAPIError(configErr)
	}
	configurationLocked := true
	defer func() {
		if configurationLocked {
			releaseConfiguration()
		}
	}()

	// 4. 价格计算：基础模型价格。重试可能换了插件或渠道，每次尝试都重新定价，
	//    不沿用上一次尝试的表达式快照。
	info.OriginModelName = modelName
	info.TieredBillingSnapshot = nil
	var priceData types.PriceData
	var err error
	pluginKey := c.GetString("task_plugin_key")
	pinnedValue, _ := c.Get(jsplugin.ContextKeyPinnedPlugin)
	pinnedPlugin, _ := pinnedValue.(jsplugin.PinnedPlugin)
	if pinnedPlugin.Plugin != nil {
		pluginKey = pinnedPlugin.Plugin.Meta.Key
	}
	exprStr, overridden, exists := billing_setting.ResolveTaskBillingExpr(pluginKey, modelName, info.UpstreamModelName)
	useTiered := exists || billing_setting.GetBillingMode(modelName) == billing_setting.BillingModeTieredExpr
	// A plugin that also relays the model charges its chat requests with the
	// model-level price. Its tasks share only a per-call price or a usage
	// expression; any other price would charge them a chat price.
	relaysModel := pinnedPlugin.Plugin != nil && pinnedPlugin.Plugin.Meta.RelaysModel(modelName)
	if exists && !billing_setting.TaskPriceExpr(exprStr, overridden, relaysModel) {
		err = errors.New(i18n.T(c, i18n.MsgRelayTaskPriceNotConfigured, map[string]any{"Model": modelName, "Plugin": pluginKey}))
		return nil, service.TaskErrorWrapper(err, "model_price_error", http.StatusBadRequest, common.UpstreamAddresses(c)...)
	}
	if useTiered {
		provider, supported := adaptor.(channel.TaskUsageFactsProvider)
		if billingexpr.UsesFixedPricing(exprStr) {
			return nil, service.TaskErrorWrapper(fmt.Errorf("fixed pricing is not supported for task usage expressions"), "model_price_error", http.StatusBadRequest, common.UpstreamAddresses(c)...)
		}
		if !exists || !supported {
			return nil, service.TaskErrorWrapper(fmt.Errorf("task model %s has no usage expression or meter", modelName), "model_price_error", http.StatusBadRequest, common.UpstreamAddresses(c)...)
		}
		sharedModel := pinnedPlugin.Generation.SharedModel(modelName) || pinnedPlugin.Generation.SharedModel(info.UpstreamModelName)
		if sharedModel && pinnedPlugin.Plugin != nil {
			schema, _ := pinnedPlugin.Plugin.Meta.UsageForModels(info.UpstreamModelName, modelName)
			if !billing_setting.TaskExprCompatible(exprStr, schema) {
				return nil, service.TaskErrorWrapper(fmt.Errorf("task model %s pricing is not configured for plugin %s", modelName, pluginKey), "model_price_error", http.StatusBadRequest, common.UpstreamAddresses(c)...)
			}
		}
		facts := configuredFacts
		if facts == nil {
			if validatedProvider, ok := adaptor.(channel.TaskValidatedUsageFactsProvider); ok {
				facts, err = validatedProvider.ExtractUsageFactsValidated(c, info)
				if err != nil {
					return nil, service.TaskErrorWrapperLocal(err, "plugin_usage_invalid", http.StatusBadRequest)
				}
			} else {
				facts = provider.ExtractUsageFacts(c, info)
			}
		}
		billingTime := info.StartTime
		if billingTime.IsZero() {
			billingTime = time.Now()
		}
		cost, trace, runErr := billingexpr.RunExprWithRequest(exprStr, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: facts, EvaluationTime: billingTime})
		if runErr != nil || cost < 0 {
			if runErr == nil {
				runErr = fmt.Errorf("negative task expression result")
			}
			return nil, service.TaskErrorWrapper(runErr, "model_price_error", http.StatusBadRequest, common.UpstreamAddresses(c)...)
		}
		groupRatioInfo := helper.HandleGroupRatio(c, info)
		quota, clamp := common.QuotaRoundChecked(cost * common.QuotaPerUnit * groupRatioInfo.GroupRatio)
		noteTaskQuotaClamp(info, clamp)
		priceData = types.PriceData{Quota: quota, QuotaToPreConsume: quota, GroupRatioInfo: groupRatioInfo}
		info.TieredBillingSnapshot = &billingexpr.BillingSnapshot{BillingTime: billingTime.Unix(), BillingMode: billing_setting.BillingModeTieredExpr, ModelName: modelName, ExprString: exprStr, ExprHash: billingexpr.ExprHashString(exprStr), GroupRatio: groupRatioInfo.GroupRatio, EstimatedQuotaBeforeGroup: cost * common.QuotaPerUnit, EstimatedQuotaAfterGroup: quota, EstimatedTier: trace.MatchedTier, QuotaPerUnit: common.QuotaPerUnit, ExprVersion: billingexpr.ExprVersion(exprStr), TaskUsageBilling: true, UsageFacts: facts}
	} else {
		if !model.ModelBillingConfigured(modelName) {
			return nil, service.TaskErrorWrapperLocal(errors.New("The selected model has no configured billing tariff"), "model_price_error", http.StatusBadRequest)
		}
		priceData, err = helper.ModelPriceHelperPerCall(c, info)
		if err == nil && relaysModel && !priceData.UsePrice {
			err = errors.New(i18n.T(c, i18n.MsgRelayTaskPriceNotConfigured, map[string]any{"Model": modelName, "Plugin": pluginKey}))
		}
		if err != nil {
			return nil, service.TaskErrorWrapper(err, "model_price_error", http.StatusBadRequest, common.UpstreamAddresses(c)...)
		}
	}
	info.PriceData = priceData

	// 5. 计费估算：让适配器根据用户请求提供 OtherRatios（时长、分辨率等）
	//    必须在 ModelPriceHelperPerCall 之后调用（它会重建 PriceData）。
	//    ResolveOriginTask 可能已在 remix 路径中预设了 OtherRatios，此处合并。
	if info.TieredBillingSnapshot == nil {
		var estimatedRatios map[string]float64
		if validatedProvider, ok := adaptor.(channel.TaskValidatedBillingProvider); ok {
			estimatedRatios, err = validatedProvider.EstimateBillingValidated(c, info)
			if err != nil {
				return nil, service.TaskErrorWrapperLocal(err, "plugin_usage_invalid", http.StatusBadRequest)
			}
		} else {
			estimatedRatios = adaptor.EstimateBilling(c, info)
		}
		if len(estimatedRatios) > 0 {
			for k, v := range estimatedRatios {
				info.PriceData.AddOtherRatio(k, v)
			}
		}
	}

	// 6. 将 OtherRatios 应用到基础额度（饱和转换，防止溢出成负数）
	if info.TieredBillingSnapshot == nil && !common.StringsContains(constant.TaskPricePatches, modelName) {
		quotaWithRatios := info.PriceData.ApplyOtherRatiosToFloat(float64(info.PriceData.Quota))
		quota, clamp := common.QuotaFromFloatChecked(quotaWithRatios)
		info.PriceData.Quota = quota
		noteTaskQuotaClamp(info, clamp)
	}

	if err := service.ValidateMediaGenerationQuotedPrice(c, info); err != nil {
		return nil, service.TaskErrorWrapperLocal(err, "quote_changed", http.StatusConflict)
	}
	service.BindCapturedSupplierLiability(c, info)
	if info.SupplierLiabilityPolicy != nil || info.SupplierLiabilityFundingRequired {
		provider, ok := adaptor.(channel.TaskPreparedRequestEvidenceProvider)
		if !ok {
			return nil, service.TaskErrorWrapperLocal(service.ErrSupplierLiabilityUnavailable, "model_price_error", http.StatusBadRequest)
		}
		evidence, evidenceErr := provider.PreparedTaskRequestEvidence()
		if evidenceErr != nil {
			return nil, service.TaskErrorWrapperLocal(service.ErrSupplierLiabilityUnavailable, "model_price_error", http.StatusBadRequest)
		}
		var usage map[string]any
		if info.TieredBillingSnapshot != nil {
			usage = info.TieredBillingSnapshot.UsageFacts
		}
		if err := service.AssertTaskSupplierLiability(c, info, evidence, usage); err != nil {
			return nil, service.TaskErrorWrapperLocal(err, "model_price_error", http.StatusBadRequest)
		}
	}
	c.Set("model_configuration_billing_started", true)
	// 7. 预扣费：首次尝试创建计费会话；重试时会话已存在，换到更贵的渠道要在
	//    发起上游请求前补足预扣，余额不足就不发请求。
	if info.Billing != nil || !info.PriceData.FreeModel {
		info.ForcePreConsume = true
		if apiErr := service.PreConsumeBilling(c, info.PriceData.Quota, info); apiErr != nil {
			return nil, service.TaskErrorFromAPIError(apiErr)
		}
	}

	if taskErr := service.SaveH3SubmissionBilling(c, info); taskErr != nil {
		return nil, taskErr
	}
	if taskErr := service.SaveMediaSubmissionBilling(c, info); taskErr != nil {
		return nil, taskErr
	}

	releaseConfiguration()
	configurationLocked = false
	// 8. 构建请求体
	requestBody, err := adaptor.BuildRequestBody(c, info)
	if err != nil {
		return nil, service.TaskErrorWrapper(err, "build_request_failed", http.StatusInternalServerError, common.UpstreamAddresses(c)...)
	}
	// The egress request plugins check the body the attempt sends; the
	// reservation of a stopped attempt is refunded.
	requestBody, apiErr := requestplugin.TaskEgress(c, info, requestBody)
	if apiErr != nil {
		return nil, requestplugin.TaskError(apiErr)
	}

	// 9. 发送请求
	if taskErr := service.BeginH3SubmissionSend(c); taskErr != nil {
		return nil, taskErr
	}
	if taskErr := service.BeginMediaSubmissionSend(c); taskErr != nil {
		return nil, taskErr
	}
	if service.H3SubmissionFromContext(c) != nil || service.MediaSubmissionFromContext(c) != nil {
		original := c.Request
		boundedCtx, cancel := context.WithTimeout(context.WithoutCancel(original.Context()), 90*time.Second)
		defer cancel()
		c.Request = original.WithContext(boundedCtx)
		defer func() { c.Request = original }()
	}
	// CodeBloom provides neither an idempotency key nor a retrieval API. Once
	// sending begins, any uncertain result must stop instead of generating again.
	if platform == "codebloom-image" {
		defer func() { taskErr = service.ProtectCodeBloomImageSubmissionFailure(taskErr) }()
	}
	resp, err := adaptor.DoRequest(c, info, requestBody)
	if err != nil {
		return nil, service.TaskErrorWrapper(err, "do_request_failed", http.StatusInternalServerError, common.UpstreamAddresses(c)...)
	}
	if resp == nil {
		return nil, service.TaskErrorWrapperLocal(errors.New("upstream returned an empty response"), "fail_to_fetch_task", http.StatusBadGateway)
	}
	defer resp.Body.Close()
	if h3 := service.H3SubmissionFromContext(c); h3 != nil && service.H3CreateObservationEnabled(info) {
		// Capture the original response before a plugin parser can consume it or
		// fail. The saved facts are private and bounded, never supplier prose.
		responseBody, readErr := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
		if evidenceErr := service.ObserveH3CreateResponse(c, info, resp, responseBody, readErr); evidenceErr != nil {
			return nil, evidenceErr
		}
		if h3.Rejected {
			return nil, service.H3SubmitRejectionError(c)
		}
		if readErr != nil || len(responseBody) > 1<<20 || h3.Task.PrivateData.H3CreateObservation == nil || !h3.Task.PrivateData.H3CreateObservation.BodyComplete {
			return nil, service.TaskErrorWrapperLocal(errors.New("H3 create response was incomplete"), "fail_to_fetch_task", http.StatusBadGateway)
		}
		if resp.StatusCode/100 != 2 {
			return nil, service.TaskErrorWrapperLocal(errors.New("H3 create response did not confirm acceptance or a verified refusal"), "fail_to_fetch_task", resp.StatusCode)
		}
		resp.Body = io.NopCloser(bytes.NewReader(responseBody))
	}
	// Any 2xx is a successful submission: task APIs commonly answer 201 Created
	// or 202 Accepted, and parseSubmitResponse receives the exact status code.
	if resp.StatusCode/100 != 2 {
		reader := io.Reader(resp.Body)
		if service.H3SubmissionFromContext(c) != nil || service.MediaSubmissionFromContext(c) != nil {
			reader = io.LimitReader(resp.Body, (1<<20)+1)
		}
		responseBody, readErr := io.ReadAll(reader)
		if readErr == nil && service.ClassifyMediaCreateRejection(c, info, resp, responseBody) {
			return nil, service.MediaSubmissionFromContext(c).CreateRejectionError()
		}
		return nil, service.TaskErrorWrapper(fmt.Errorf("%s", string(responseBody)), "fail_to_fetch_task", resp.StatusCode, common.UpstreamAddresses(c)...)
	}

	// 10. Parse only. The controller presents the response after the durable
	// task barrier and billing settlement.
	parsed, taskErr := adaptor.ParseResponse(c, resp, info)
	if taskErr != nil {
		return nil, taskErr
	}
	if parsed == nil {
		return nil, service.TaskErrorWrapperLocal(errors.New("task adaptor returned an empty response"), "plugin_submit_response_invalid", http.StatusBadGateway)
	}

	if taskErr := service.SaveH3ProviderReceipt(c, parsed.UpstreamTaskID, parsed.TaskData, parsed.PluginState); taskErr != nil {
		return nil, taskErr
	}
	discardMediaData := parsed.Immediate != nil &&
		(parsed.Immediate.Status == model.TaskStatusSuccess || parsed.Immediate.Status == model.TaskStatusFailure) &&
		jsplugin.DiscardsImmediateResult(c)
	if taskErr := service.SaveMediaProviderReceipt(c, parsed.UpstreamTaskID, parsed.TaskData, parsed.PluginState, discardMediaData); taskErr != nil {
		return nil, taskErr
	}

	// 11. 提交后计费调整：让适配器根据上游实际返回调整 OtherRatios
	finalQuota := info.PriceData.Quota
	if parsed.Immediate != nil && parsed.Immediate.Status == model.TaskStatusFailure {
		finalQuota = 0
	} else if snap := info.TieredBillingSnapshot; snap != nil {
		if parsed.Immediate != nil && parsed.Immediate.Status == model.TaskStatusSuccess && len(parsed.Immediate.UsageFacts) > 0 {
			settlement, facts, err := service.EvaluateTaskCompletionUsage(snap, parsed.Immediate.UsageFacts)
			if err != nil {
				logger.LogWarn(c, common.LogText("task immediate usage settlement failed; retaining reserved quota: %v", err))
			} else {
				finalQuota = settlement.ActualQuotaAfterGroup
				snap.UsageFacts = facts
				snap.EstimatedTier = settlement.MatchedTier
				noteTaskQuotaClamp(info, settlement.Clamp)
			}
		}
	} else {
		if adjustedRatios := adaptor.AdjustBillingOnSubmit(info, parsed.TaskData); len(adjustedRatios) > 0 {
			if adjustedQuota, ok := recalcQuotaFromRatios(info, adjustedRatios); ok {
				// 基于调整后的 ratios 重新计算 quota
				finalQuota = adjustedQuota
				info.PriceData.ReplaceOtherRatios(adjustedRatios)
				info.PriceData.Quota = finalQuota
			}
		}
	}

	info.PriceData.Quota = finalQuota

	return &TaskSubmitResult{
		UpstreamTaskID: parsed.UpstreamTaskID,
		TaskData:       parsed.TaskData,
		ClientResponse: parsed.ClientResponse,
		Platform:       platform,
		Quota:          finalQuota,
		Immediate:      parsed.Immediate,
		PluginState:    parsed.PluginState,
	}, nil
}

// recalcQuotaFromRatios 根据 adjustedRatios 重新计算 quota。
// 公式: baseQuota × ∏(ratio) — 其中 baseQuota 是不含 OtherRatios 的基础额度。
func recalcQuotaFromRatios(info *relaycommon.RelayInfo, ratios map[string]float64) (int, bool) {
	// 从 PriceData 获取不含 OtherRatios 的基础价格
	baseQuota := info.PriceData.RemoveOtherRatiosFromFloat(float64(info.PriceData.Quota))
	priceData := info.PriceData
	if !priceData.ReplaceOtherRatios(ratios) {
		return 0, false
	}
	// 应用新的 ratios
	result := priceData.ApplyOtherRatiosToFloat(baseQuota)
	quota, clamp := common.QuotaFromFloatChecked(result)
	noteTaskQuotaClamp(info, clamp)
	return quota, true
}

// noteTaskQuotaClamp records the first quota saturation event onto the task's
// RelayInfo so LogTaskConsumption can surface it on the submit log's
// admin_info. First non-nil clamp wins.
func noteTaskQuotaClamp(info *relaycommon.RelayInfo, clamp *common.QuotaClamp) {
	if clamp == nil || info == nil {
		return
	}
	if info.QuotaClamp == nil {
		info.QuotaClamp = clamp
	}
}

var fetchRespBuilders = map[int]func(c *gin.Context) (respBody []byte, taskResp *dto.TaskError){
	relayconstant.RelayModeVideoFetchByID: videoFetchByIDRespBodyBuilder,
}

func RelayTaskFetch(c *gin.Context, relayMode int) (taskResp *dto.TaskError) {
	respBuilder, ok := fetchRespBuilders[relayMode]
	if !ok {
		taskResp = service.TaskErrorWrapperLocal(errors.New("invalid_relay_mode"), "invalid_relay_mode", http.StatusBadRequest)
	}

	respBody, taskErr := respBuilder(c)
	if taskErr != nil {
		return taskErr
	}
	if len(respBody) == 0 {
		respBody = []byte("{\"code\":\"success\",\"data\":null}")
	}

	c.Writer.Header().Set("Content-Type", "application/json")
	_, err := io.Copy(c.Writer, bytes.NewBuffer(respBody))
	if err != nil {
		taskResp = service.TaskErrorWrapper(err, "copy_response_body_failed", http.StatusInternalServerError)
		return
	}
	return
}

func videoFetchByIDRespBodyBuilder(c *gin.Context) (respBody []byte, taskResp *dto.TaskError) {
	taskId := c.Param("task_id")
	if taskId == "" {
		taskId = c.GetString("task_id")
	}
	userId := c.GetInt("id")

	originTask, exist, err := model.GetByTaskId(userId, taskId)
	if err != nil {
		taskResp = service.TaskErrorWrapper(err, "get_task_failed", http.StatusInternalServerError)
		return
	}
	if !exist || !originTask.ResultRetrievable() {
		taskResp = service.TaskErrorWrapperLocal(errors.New("task_not_exist"), "task_not_exist", http.StatusBadRequest)
		return
	}
	receipt, providerTerminal, receiptErr := service.ProjectH3TaskSubmission(c.Request.Context(), originTask)
	if receiptErr != nil {
		return nil, service.TaskErrorWrapperLocal(errors.New("failed to verify task submission"), "get_task_failed", http.StatusServiceUnavailable)
	}
	mediaReceipt, mediaTerminal, mediaErr := service.ProjectMediaTaskSubmission(c.Request.Context(), originTask)
	if mediaErr != nil {
		return nil, service.TaskErrorWrapperLocal(errors.New("failed to verify task submission"), "get_task_failed", http.StatusServiceUnavailable)
	}
	providerTerminal = providerTerminal || mediaTerminal
	if model.IsH3Task(originTask) || originTask.PrivateData.MediaAdmissionID != "" {
		c.Header("Cache-Control", "private, no-store")
	}
	defer func() {
		if taskResp != nil {
			return
		}
		var response map[string]any
		if common.Unmarshal(respBody, &response) != nil || response == nil {
			taskResp = service.TaskErrorWrapperLocal(errors.New("failed to present task submission"), "marshal_response_failed", http.StatusInternalServerError)
			return
		}
		sanitized, sanitizeErr := service.SanitizeMediaProofFields(response)
		if sanitizeErr != nil {
			taskResp = service.TaskErrorWrapperLocal(errors.New("failed to present task submission"), "marshal_response_failed", http.StatusInternalServerError)
			return
		}
		response = sanitized.(map[string]any)
		if receipt != nil {
			response["submission_receipt"] = receipt
			if originTask.PrivateData.SubmissionErrorCode == "h3_material_aspect_ratio_invalid" || originTask.PrivateData.SubmissionErrorCode == "h3_material_duration_invalid" || originTask.PrivateData.SubmissionErrorCode == "h3_material_total_duration_invalid" {
				response["failure_code"] = originTask.PrivateData.SubmissionErrorCode
			}
		}
		if mediaReceipt != nil {
			response["media_submission_receipt"] = mediaReceipt
			response["model"] = originTask.Properties.OriginModelName
			response["media_kind"] = mediaReceipt.MediaKind
			if model.IsH3Task(originTask) && mediaReceipt.RejectionReason == "upstream_create_rejected" {
				response["failure_code"] = model.H3MaterialFailureCode(originTask)
			}
		}
		if providerTerminal {
			response["provider_terminal_confirmed"] = true
		}
		if financial := service.ProjectTaskFinancialResolution(c.Request.Context(), originTask); financial != nil {
			response["financial_resolution"] = financial
			if taskData, ok := response["data"].(map[string]any); ok && taskData["task_id"] == originTask.TaskID {
				taskData["financial_resolution"] = financial
			}
		}
		var marshalErr error
		respBody, marshalErr = common.Marshal(response)
		if marshalErr != nil {
			taskResp = service.TaskErrorWrapperLocal(errors.New("failed to present task submission"), "marshal_response_failed", http.StatusInternalServerError)
		}
	}()

	isOpenAIVideoAPI := strings.HasPrefix(c.Request.RequestURI, "/v1/videos/")

	// Gemini/Vertex 支持实时查询：用户 fetch 时直接从上游拉取最新状态
	if realtimeResp := tryRealtimeFetch(originTask, isOpenAIVideoAPI); len(realtimeResp) > 0 {
		respBody = realtimeResp
		return
	}

	// OpenAI Video API 格式: 走各 adaptor 的 ConvertToOpenAIVideo
	if isOpenAIVideoAPI {
		adaptor := GetTaskAdaptor(originTask.Platform)
		if adaptor == nil {
			taskResp = service.TaskErrorWrapperLocal(fmt.Errorf("invalid channel id: %d", originTask.ChannelId), "invalid_channel_id", http.StatusBadRequest)
			return
		}
		if converter, ok := adaptor.(channel.OpenAIVideoConverter); ok {
			openAIVideoData, err := converter.ConvertToOpenAIVideo(originTask)
			if err != nil {
				taskResp = service.TaskErrorWrapper(err, "convert_to_openai_video_failed", http.StatusInternalServerError)
				return
			}
			respBody = openAIVideoData
			return
		}
		taskResp = service.TaskErrorWrapperLocal(fmt.Errorf("not_implemented:%s", originTask.Platform), "not_implemented", http.StatusNotImplemented)
		return
	}

	// 通用 TaskDto 格式
	respBody, err = common.Marshal(dto.TaskResponse[any]{
		Code: "success",
		Data: TaskModel2Dto(originTask),
	})
	if err != nil {
		taskResp = service.TaskErrorWrapper(err, "marshal_response_failed", http.StatusInternalServerError)
	}
	return
}

// tryRealtimeFetch 尝试从上游实时拉取 Gemini/Vertex 任务状态。
// 仅当渠道类型为 Gemini 或 Vertex 时触发；其他渠道或出错时返回 nil。
// 当非 OpenAI Video API 时，还会构建自定义格式的响应体。
func tryRealtimeFetch(task *model.Task, isOpenAIVideoAPI bool) []byte {
	channelModel, err := model.GetChannelById(task.ChannelId, true)
	if err != nil {
		return nil
	}
	if channelModel.Type != constant.ChannelTypeVertexAi && channelModel.Type != constant.ChannelTypeGemini {
		return nil
	}
	// A cached terminal decision must not be reopened by a later poll. An
	// uncertain submission is reconciled by the admission-aware poller only.
	switch task.Status {
	case model.TaskStatusFailure, model.TaskStatusSuccess:
		return realtimeTaskResponse(task, task.Data, isOpenAIVideoAPI)
	case model.TaskStatusUnknown:
		return nil
	}
	if task.GetUpstreamTaskID() == "" {
		return nil
	}

	baseURL := constant.GetChannelBaseURL(channelModel.Type)
	if channelModel.GetBaseURL() != "" {
		baseURL = channelModel.GetBaseURL()
	}
	proxy := channelModel.GetSetting().Proxy
	adaptor := GetTaskAdaptor(constant.TaskPlatform(strconv.Itoa(channelModel.Type)))
	if adaptor == nil {
		return nil
	}
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
		ChannelType:     channelModel.Type,
		ChannelId:       channelModel.Id,
		ChannelBaseUrl:  baseURL,
		ApiKey:          channelModel.Key,
		ChannelSetting:  channelModel.GetSetting(),
		HeadersOverride: channelModel.GetHeaderOverride(),
	}}
	if channelModel.OpenAIOrganization != nil {
		info.Organization = *channelModel.OpenAIOrganization
	}
	adaptor.Init(info)

	resp, err := adaptor.FetchTask(baseURL, channelModel.Key, task, proxy)
	if err != nil || resp == nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil
	}

	ti, err := adaptor.ParseTaskResult(task, resp, body)
	if err != nil || ti == nil {
		return nil
	}

	snap := task.Snapshot()
	status := model.TaskStatus(ti.Status)
	switch status {
	case model.TaskStatusSuccess, model.TaskStatusFailure:
		// Finishing a task settles or refunds it. Let the poller record the
		// final status, as it does for every other task, so that happens once.
		upstreamID := task.GetUpstreamTaskID()
		_ = service.UpdateVideoTasks(context.Background(), task.Platform,
			map[int][]string{task.ChannelId: {upstreamID}}, map[string]*model.Task{upstreamID: task})
	case model.TaskStatusSubmitted, model.TaskStatusQueued, model.TaskStatusInProgress:
		task.Status = status
		if ti.Progress != "" {
			task.Progress = ti.Progress
		}
		if strings.HasPrefix(ti.Url, "data:") {
			// data: URI — kept in Data, not ResultURL
		} else if ti.Url != "" {
			task.PrivateData.ResultURL = ti.Url
		}

		if !snap.Equal(task.Snapshot()) {
			_, _ = task.UpdateWithStatus(snap.Status)
		}
	default:
		// A malformed or unrecognized reply is not a task state transition.
		return nil
	}
	return realtimeTaskResponse(task, body, isOpenAIVideoAPI)
}

func realtimeTaskResponse(task *model.Task, body []byte, isOpenAIVideoAPI bool) []byte {
	// OpenAI Video API 由调用者的 ConvertToOpenAIVideo 分支处理
	if isOpenAIVideoAPI {
		return nil
	}

	// 非 OpenAI Video API: 构建自定义格式响应
	format := detectVideoFormat(body)
	out := map[string]any{
		"error":    nil,
		"format":   format,
		"metadata": nil,
		"status":   mapTaskStatusToSimple(task.Status),
		"task_id":  task.TaskID,
		"url":      task.GetResultURL(),
	}
	respBody, _ := common.Marshal(dto.TaskResponse[any]{
		Code: "success",
		Data: out,
	})
	return respBody
}

// detectVideoFormat 从 Gemini/Vertex 原始响应中探测视频格式
func detectVideoFormat(rawBody []byte) string {
	var raw map[string]any
	if err := common.Unmarshal(rawBody, &raw); err != nil {
		return "mp4"
	}
	respObj, ok := raw["response"].(map[string]any)
	if !ok {
		return "mp4"
	}
	vids, ok := respObj["videos"].([]any)
	if !ok || len(vids) == 0 {
		return "mp4"
	}
	v0, ok := vids[0].(map[string]any)
	if !ok {
		return "mp4"
	}
	mt, ok := v0["mimeType"].(string)
	if !ok || mt == "" || strings.Contains(mt, "mp4") {
		return "mp4"
	}
	return mt
}

// mapTaskStatusToSimple 将内部 TaskStatus 映射为简化状态字符串
func mapTaskStatusToSimple(status model.TaskStatus) string {
	switch status {
	case model.TaskStatusSuccess:
		return "succeeded"
	case model.TaskStatusFailure:
		return "failed"
	case model.TaskStatusQueued, model.TaskStatusSubmitted:
		return "queued"
	default:
		return "processing"
	}
}

func TaskModel2Dto(task *model.Task) *dto.TaskDto {
	return &dto.TaskDto{
		ID:         task.ID,
		CreatedAt:  task.CreatedAt,
		UpdatedAt:  task.UpdatedAt,
		TaskID:     task.TaskID,
		Platform:   string(task.Platform),
		UserId:     task.UserId,
		Group:      task.Group,
		ChannelId:  task.ChannelId,
		Quota:      task.Quota,
		Action:     constant.NormalizeTaskAction(task.Action),
		Status:     string(task.Status),
		FailReason: task.FailReason,
		ResultURL:  task.GetResultURL(),
		SubmitTime: task.SubmitTime,
		StartTime:  task.StartTime,
		FinishTime: task.FinishTime,
		Progress:   task.Progress,
		Properties: task.Properties,
		Username:   task.Username,
		Data:       task.Data,
	}
}
