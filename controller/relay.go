package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	pluginruntime "github.com/QuantumNous/new-api/pkg/jsplugin"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/relay"
	"github.com/QuantumNous/new-api/relay/channel/task/taskcommon"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func relayHandler(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	var err *types.NewAPIError
	switch info.RelayMode {
	case relayconstant.RelayModeImagesGenerations, relayconstant.RelayModeImagesEdits:
		err = relay.ImageHelper(c, info)
	case relayconstant.RelayModeAudioSpeech:
		fallthrough
	case relayconstant.RelayModeAudioTranslation:
		fallthrough
	case relayconstant.RelayModeAudioTranscription:
		err = relay.AudioHelper(c, info)
	case relayconstant.RelayModeRerank:
		err = relay.RerankHelper(c, info)
	case relayconstant.RelayModeEmbeddings:
		err = relay.EmbeddingHelper(c, info)
	case relayconstant.RelayModeResponses, relayconstant.RelayModeResponsesCompact:
		err = relay.ResponsesHelper(c, info)
	case relayconstant.RelayModeAlphaSearch:
		err = relay.AlphaSearchHelper(c, info)
	case relayconstant.RelayModeToolsSearch, relayconstant.RelayModeToolsFetch:
		err = relay.DeepSeekToolsHelper(c, info)
	default:
		err = relay.TextHelper(c, info)
	}
	return err
}

func geminiRelayHandler(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	var err *types.NewAPIError
	if strings.Contains(c.Request.URL.Path, "embed") {
		err = relay.GeminiEmbeddingHandler(c, info)
	} else {
		err = relay.GeminiHelper(c, info)
	}
	return err
}

// A terminal HTTP error may replace only an uncommitted response. After SSE
// output, preserve the committed status and frame the error without a success
// terminal. Other committed bodies and canceled clients must not be written again.
func respondRelayTerminalError(c *gin.Context, status int, body gin.H, relayFormat types.RelayFormat) {
	if c.Request.Context().Err() != nil {
		return
	}
	mediaType, _, parseErr := mime.ParseMediaType(c.Writer.Header().Get("Content-Type"))
	eventStream := parseErr == nil && strings.EqualFold(mediaType, "text/event-stream")
	if c.Writer.Written() {
		if !eventStream {
			return
		}
		encoded, err := common.Marshal(body)
		if err != nil {
			logger.LogError(c, common.LogText("failed to encode terminal relay stream error"))
			return
		}
		prefix := "data: "
		if relayFormat == types.RelayFormatClaude {
			prefix = "event: error\ndata: "
		}
		if _, err = c.Writer.Write([]byte(prefix + string(encoded) + "\n\n")); err != nil {
			logger.LogError(c, common.LogText("failed to write terminal relay stream error"))
			return
		}
		_ = helper.FlushWriter(c)
		return
	}
	if eventStream {
		for _, header := range []string{"Content-Type", "Cache-Control", "Connection", "Transfer-Encoding", "X-Accel-Buffering"} {
			c.Writer.Header().Del(header)
		}
	}
	c.JSON(status, body)
}

func Relay(c *gin.Context, relayFormat types.RelayFormat) {

	requestId := c.GetString(common.RequestIdKey)
	//group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	//originalModel := common.GetContextKeyString(c, constant.ContextKeyOriginalModel)

	var (
		newAPIError *types.NewAPIError
		ws          *websocket.Conn
		relayInfo   *relaycommon.RelayInfo
	)

	if relayFormat == types.RelayFormatOpenAIRealtime {
		var err error
		ws, err = upgrader.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			helper.WssError(c, ws, types.NewError(err, types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry()).ToOpenAIError())
			return
		}
		defer ws.Close()
	}

	var ingressRecord []relaycommon.RequestPluginRecord
	// Registered first so that it runs last: the request plugins' report
	// hooks receive the request once the client has the whole response and
	// the request has settled.
	defer func() {
		requestplugin.Report(c, relayFormat, relayInfo, ingressRecord, newAPIError)
	}()

	defer func() {
		if newAPIError != nil {
			service.RecordRequestPolicyTermination(c, newAPIError)
			service.RecordRelayError(c, newAPIError, relayInfo)
			logger.LogError(c, common.LogText("relay error: %s", common.LocalLogPreview(newAPIError.Error())))
			// The log above keeps the real failure for operators; the client reads
			// congestion, because every channel and fallback model this request was
			// allowed to use has already been tried. An error the client's request
			// caused keeps its own message.
			if service.IsUpstreamSideFailure(c, newAPIError) {
				newAPIError.SetMessage(common.MessageWithRequestId(i18n.T(c, i18n.MsgRelayGroupUpstreamSaturated), requestId))
			} else {
				newAPIError.SetMessage(common.MessageWithRequestId(newAPIError.Error(), requestId))
			}
			upstreamURLs := common.UpstreamAddresses(c)
			if relayFormat != types.RelayFormatOpenAIRealtime && c.Writer.Written() {
				writeRelayStreamError(c, relayFormat, newAPIError)
				return
			}
			switch relayFormat {
			case types.RelayFormatOpenAIRealtime:
				helper.WssError(c, ws, newAPIError.ToOpenAIError(upstreamURLs...))
			case types.RelayFormatClaude:
				respondRelayTerminalError(c, newAPIError.StatusCode, gin.H{
					"type":  "error",
					"error": newAPIError.ToClaudeError(upstreamURLs...),
				}, relayFormat)
			default:
				body := gin.H{
					"error": newAPIError.ToOpenAIError(upstreamURLs...),
				}
				if receipt := service.TextModelReselection(c); receipt != nil {
					body["text_reselection"] = receipt
				}
				respondRelayTerminalError(c, newAPIError.StatusCode, body, relayFormat)
			}
		}
	}()

	// Ingress takes the request plugin plan and may patch the stored body
	// before it is parsed. A Realtime session runs its instances on its
	// events instead.
	var ingressSteps []relaycommon.RequestPluginStep
	if relayFormat == types.RelayFormatOpenAIRealtime {
		requestplugin.StartRealtime(c)
	} else if ingressSteps, ingressRecord, newAPIError = requestplugin.Ingress(c, relayFormat); newAPIError != nil {
		// The request reached no channel; its error log shows what the
		// plugins did.
		ingress := &relaycommon.RelayInfo{}
		ingress.SetRequestPluginIngress(ingressSteps, ingressRecord)
		service.RecordRelayErrorLog(c, 0, newAPIError, ingress)
		return
	}

	request, err := helper.GetAndValidateRequest(c, relayFormat)
	if err != nil {
		// Map "request body too large" to 413 so clients can handle it correctly
		if common.IsRequestBodyTooLargeError(err) || errors.Is(err, common.ErrRequestBodyTooLarge) {
			newAPIError = types.NewErrorWithStatusCode(err, types.ErrorCodeReadRequestBodyFailed, http.StatusRequestEntityTooLarge, types.ErrOptionWithSkipRetry())
		} else {
			newAPIError = types.NewError(err, types.ErrorCodeInvalidRequest, types.ErrOptionWithStatusCode(http.StatusBadRequest), types.ErrOptionWithSkipRetry())
		}
		return
	}

	relayInfo, err = relaycommon.GenRelayInfo(c, relayFormat, request, ws)
	if err != nil {
		newAPIError = types.NewError(err, types.ErrorCodeGenRelayInfoFailed)
		return
	}
	relayInfo.SetRequestPluginIngress(ingressSteps, ingressRecord)

	defer func() {
		recovered := recover()
		resultErr := newAPIError
		if recovered != nil {
			resultErr = types.NewError(fmt.Errorf("relay panic: %v", recovered), types.ErrorCodeBadResponse)
		}
		if relayFormat != types.RelayFormatOpenAIRealtime {
			perfmetrics.RecordRelayResult(c.Request.Context(), relayInfo, resultErr)
		}
		if recovered != nil {
			panic(recovered)
		}
	}()

	if newAPIError = service.CaptureModelConfiguration(c, relayInfo.OriginModelName); newAPIError != nil {
		return
	}
	if newAPIError = service.ClampModelCapacityRequest(c, relayInfo); newAPIError != nil {
		if code := newAPIError.GetErrorCode(); code == "model_not_available" || code == "model_route_unavailable" {
			service.MarkTextModelUnavailableBeforeSubmit(c, relayInfo.OriginModelName)
		}
		return
	}
	if newAPIError = service.CheckModelBillingConfiguration(c, relayInfo.OriginModelName); newAPIError != nil {
		service.MarkTextModelUnavailableBeforeSubmit(c, relayInfo.OriginModelName)
		return
	}
	generalSettings := operation_setting.GetGeneralSetting()
	if relayFormat == types.RelayFormatClaude && relayInfo.IsStream && generalSettings.PingIntervalEnabled {
		stopKeepAlive := helper.StartStreamKeepAlive(c, time.Duration(generalSettings.PingIntervalSeconds)*time.Second)
		defer stopKeepAlive()
	}

	if newAPIError = relay.PrepareRequestBilling(c, relayInfo); newAPIError != nil {
		return
	}
	defer func() {
		newAPIError = relay.RefundFailedRequestBilling(c, relayInfo, newAPIError)
	}()

	// The models this request may be served by, in order: the one it asked for
	// first, then the operator's configured fallbacks for it.
	candidates := append([]string{relayInfo.OriginModelName}, operation_setting.GetModelFallbackCandidates(relayInfo.OriginModelName)...)
	candidateIndex := 0
	retryParam := &service.RetryParam{
		Ctx:         c,
		TokenGroup:  relayInfo.TokenGroup,
		ModelName:   candidates[0],
		RequestPath: c.Request.URL.Path,
		Retry:       common.GetPointer(0),
	}
	relayInfo.RetryIndex = 0
	relayInfo.LastError = nil

	// advanceFallback moves the request onto the next configured model when the
	// failure says the upstream is at fault, and reports whether the attempts
	// should continue. A pass-through request keeps its model (the original body
	// is forwarded unchanged), and so does a realtime socket.
	advanceFallback := func(lastErr *types.NewAPIError) bool {
		if c.Writer.Written() || c.Request.Context().Err() != nil {
			return false
		}
		next := candidateIndex + 1
		if !service.DecideModelFallback(c, lastErr, next, len(candidates)) {
			return false
		}
		if fallbackSuppressed(relayInfo) {
			logger.LogWarn(c, common.LogText("model fallback to %s is unavailable for this request: pass-through and realtime requests cannot change model", candidates[next]))
			return false
		}
		// Another model is selected from the start of the group order.
		common.SetContextKey(c, constant.ContextKeyAutoGroupIndex, 0)
		if fallbackErr := relay.ReprepareFallbackBilling(c, relayInfo, candidates[next]); fallbackErr != nil {
			logger.LogWarn(c, common.LogText("model fallback to %s skipped: %s", candidates[next], fallbackErr.Error()))
			candidateIndex = next
			return false
		}
		logger.LogInfo(c, common.LogText("model fallback: %s -> %s (candidate %d/%d)", candidates[candidateIndex], candidates[next], next, len(candidates)-1))
		service.RequestPolicy(c).AddEvent(service.PolicyEvent{
			ErrorCode:   string(lastErr.GetErrorCode()),
			ErrorSource: "upstream",
			Decision:    service.PolicyDecision{Action: "fallback", Reason: "no_usable_channel", Source: "fallback"},
			Health:      "unchanged",
		})
		candidateIndex = next
		retryParam.ModelName = candidates[next]
		*retryParam.Retry = 0
		relayInfo.LastError = nil
		return true
	}

	for {
		relayInfo.StreamStatus = nil
		relayInfo.PerformanceBusinessRejection = false
		relayInfo.PerformanceOutputTokens = 0
		relayInfo.RetryIndex = retryParam.GetRetry()
		channel, channelErr := getChannel(c, relayInfo, retryParam)
		if channelErr != nil {
			if advanceFallback(channelErr) {
				continue
			}
			logger.LogError(c, channelErr.Error())
			newAPIError = channelErr
			break
		}
		service.AppendUsedChannel(c, channel.Id)
		if billingErr := service.PrepareTieredBillingForSelectedGroup(c, relayInfo); billingErr != nil {
			newAPIError = billingErr
			break
		}

		bodyStorage, bodyErr := common.GetBodyStorage(c)
		if bodyErr != nil {
			// Ensure consistent 413 for oversized bodies even when error occurs later (e.g., retry path)
			if common.IsRequestBodyTooLargeError(bodyErr) || errors.Is(bodyErr, common.ErrRequestBodyTooLarge) {
				newAPIError = types.NewErrorWithStatusCode(bodyErr, types.ErrorCodeReadRequestBodyFailed, http.StatusRequestEntityTooLarge, types.ErrOptionWithSkipRetry())
			} else {
				newAPIError = types.NewErrorWithStatusCode(bodyErr, types.ErrorCodeReadRequestBodyFailed, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
			}
			break
		}
		c.Request.Body = io.NopCloser(bodyStorage)

		// The request plugins' reply checks read the answer this attempt
		// writes; without a reply instance nothing changes.
		finishReply := requestplugin.Reply(c, relayFormat, relayInfo)
		switch relayFormat {
		case types.RelayFormatOpenAIRealtime:
			newAPIError = relay.WssHelper(c, relayInfo)
		case types.RelayFormatClaude:
			newAPIError = relay.ClaudeHelper(c, relayInfo)
		case types.RelayFormatGemini:
			newAPIError = geminiRelayHandler(c, relayInfo)
		default:
			newAPIError = relayHandler(c, relayInfo)
		}
		finishReply()

		if newAPIError == nil {
			service.MarkRequestPolicySuccess(c, relayInfo.StreamStatus)
			service.RecordStreamError(c, relayInfo)
			relayInfo.LastError = nil
			return
		}

		newAPIError = service.NormalizeViolationFeeError(newAPIError)
		relayInfo.LastError = newAPIError

		decision := service.DecideRelayRetry(c, newAPIError, common.RetryTimes-retryParam.GetRetry())
		switch {
		case c.Writer.Written():
			decision = service.PolicyDecision{Action: "stop", Reason: "response_committed", Source: "system"}
		case c.Request.Context().Err() != nil:
			decision = service.PolicyDecision{Action: "stop", Reason: "request_cancelled", Source: "request"}
		case service.SingleTextAttempt(c):
			decision = service.PolicyDecision{Action: "stop", Reason: "single_text_attempt", Source: "request"}
		}
		service.RecordPolicyFailure(c, channel.Id, newAPIError, decision)
		processChannelError(c, *types.NewChannelError(channel.Id, channel.Type, channel.Name, channel.ChannelInfo.IsMultiKey, common.GetContextKeyString(c, constant.ContextKeyChannelKey), channel.GetAutoBan()), newAPIError, relayInfo)

		if decision.Action != "retry" {
			if advanceFallback(newAPIError) {
				continue
			}
			break
		}
		// A channel error retries even with an exhausted budget, so the budget is
		// checked here rather than in the loop condition.
		retryParam.IncreaseRetry()
		if retryParam.GetRetry() > common.RetryTimes {
			if advanceFallback(newAPIError) {
				continue
			}
			break
		}
	}

	useChannel := c.GetStringSlice("use_channel")
	if len(useChannel) > 1 {
		retryLogStr := common.LogText("retry: %s", strings.Trim(strings.Join(strings.Fields(fmt.Sprint(useChannel)), "->"), "[]"))
		logger.LogInfo(c, retryLogStr)
	}
}

// fallbackSuppressed reports whether this request must keep the model it asked
// for: a pass-through request forwards the original body unchanged, so a new
// model name would never reach upstream, and a realtime socket cannot switch
// models mid-stream.
func fallbackSuppressed(relayInfo *relaycommon.RelayInfo) bool {
	if relayInfo.RelayFormat == types.RelayFormatOpenAIRealtime {
		return true
	}
	if model_setting.GetGlobalSettings().PassThroughRequestEnabled {
		return true
	}
	return relayInfo.ChannelMeta != nil && relayInfo.ChannelMeta.ChannelSetting.PassThroughBodyEnabled
}

func writeRelayStreamError(c *gin.Context, format types.RelayFormat, apiError *types.NewAPIError) {
	// 心跳提交响应头后，最终错误继续通过同一个流返回。
	status, _ := common.GetContextKeyType[*relaycommon.StreamStatus](c, constant.ContextKeyResponseStreamStatus)
	if status == nil {
		status = relaycommon.NewStreamStatus()
		common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, status)
	}
	status.MarkFailed(string(apiError.GetErrorCode()), string(apiError.GetErrorType()), apiError.StatusCode)
	upstreamURLs := common.UpstreamAddresses(c)
	if format == types.RelayFormatClaude {
		respondRelayTerminalError(c, apiError.StatusCode, gin.H{"type": "error", "error": apiError.ToClaudeError(upstreamURLs...)}, format)
		return
	}
	body := gin.H{"error": apiError.ToOpenAIError(upstreamURLs...)}
	if receipt := service.TextModelReselection(c); receipt != nil {
		body["text_reselection"] = receipt
	}
	respondRelayTerminalError(c, apiError.StatusCode, body, format)
}

// CountClaudeTokens implements Anthropic's token-counting utility endpoint.
// It deliberately skips upstream generation and billing; callers use this
// endpoint to size prompts before creating a Message.
func CountClaudeTokens(c *gin.Context) {
	request, err := helper.GetAndValidateClaudeRequest(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"type": "error",
			"error": gin.H{
				"type":    "invalid_request_error",
				"message": common.MessageWithRequestId(err.Error(), c.GetString(common.RequestIdKey)),
			},
		})
		return
	}

	info := relaycommon.GenRelayInfoClaude(c, request)
	inputTokens, err := service.CountRequestToken(c, request.GetTokenCountMeta(), info)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"type": "error",
			"error": gin.H{
				"type":    "api_error",
				"message": common.MessageWithRequestId(err.Error(), c.GetString(common.RequestIdKey)),
			},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"input_tokens": inputTokens})
}

var upgrader = websocket.Upgrader{
	Subprotocols: []string{"realtime", "responses"}, // WS 握手支持的协议，如果有使用 Sec-WebSocket-Protocol，则必须在此声明对应的 Protocol
	CheckOrigin: func(r *http.Request) bool {
		return true // 允许跨域
	},
}

func getChannel(c *gin.Context, info *relaycommon.RelayInfo, retryParam *service.RetryParam) (*model.Channel, *types.NewAPIError) {
	if info.ChannelMeta == nil {
		autoBan := c.GetBool("auto_ban")
		autoBanInt := 1
		if !autoBan {
			autoBanInt = 0
		}
		channel := &model.Channel{
			Id:      c.GetInt("channel_id"),
			Type:    c.GetInt("channel_type"),
			Name:    c.GetString("channel_name"),
			AutoBan: &autoBanInt,
		}
		service.RequestPolicy(c).BeginAttempt(channel, info.UsingGroup)
		return channel, nil
	}
	channel, selectGroup, err := service.CacheGetRandomSatisfiedChannel(retryParam)
	if err != nil {
		return nil, types.NewError(errors.New(i18n.T(c, i18n.MsgRelayRetryGetChannelFailed, map[string]any{"Group": selectGroup, "Model": info.OriginModelName, "Error": err.Error()})), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}
	if channel == nil {
		return nil, types.NewError(errors.New(i18n.T(c, i18n.MsgRelayRetryNoAvailableChannel, map[string]any{"Group": selectGroup, "Model": info.OriginModelName})), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}

	info.PriceData.GroupRatioInfo = helper.HandleGroupRatio(c, info)

	service.RequestPolicy(c).BeginAttempt(channel, selectGroup)
	newAPIError := middleware.SetupContextForSelectedChannel(c, channel, info.OriginModelName)
	if newAPIError != nil {
		return nil, newAPIError
	}
	return channel, nil
}

func processChannelError(c *gin.Context, channelError types.ChannelError, err *types.NewAPIError, relayInfo *relaycommon.RelayInfo) {
	service.ProcessChannelError(c, channelError, err, relayInfo)
}

func RelayMidjourney(c *gin.Context) {
	policy := service.RequestPolicy(c)
	defer func() {
		if policy.Attempts > 0 && !policy.Successful {
			service.RecordRequestPolicyTermination(c, types.NewErrorWithStatusCode(errors.New("Midjourney submission failed"), types.ErrorCodeBadResponseStatusCode, http.StatusBadGateway, types.ErrOptionWithSkipRetry()))
		}
	}()
	var relayInfo *relaycommon.RelayInfo
	var reportErr *types.NewAPIError
	// Registered first so that it runs last: the request plugins' report
	// hooks receive a submission once the client has the response.
	defer func() {
		requestplugin.Report(c, types.RelayFormatMjProxy, relayInfo, nil, reportErr)
	}()
	relayInfo, err := relaycommon.GenRelayInfo(c, types.RelayFormatMjProxy, nil, nil)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"description": fmt.Sprintf("failed to generate relay info: %s", err.Error()),
			"type":        "upstream_error",
			"code":        4,
		})
		return
	}

	var mjErr *taskdto.MidjourneyResponse
	switch relayInfo.RelayMode {
	case relayconstant.RelayModeMidjourneyNotify:
		mjErr = relay.RelayMidjourneyNotify(c)
	case relayconstant.RelayModeMidjourneyTaskFetch, relayconstant.RelayModeMidjourneyTaskFetchByCondition:
		mjErr = relay.RelayMidjourneyTask(c, relayInfo.RelayMode)
	case relayconstant.RelayModeMidjourneyTaskImageSeed:
		mjErr = relay.RelayMidjourneyTaskImageSeed(c)
	default:
		if reportErr = midjourneyRequestPlugins(c, relayInfo); reportErr != nil {
			code := constant.MjRequestError
			if reportErr.StatusCode >= http.StatusInternalServerError {
				code = constant.MjErrorUnknown
			}
			c.JSON(reportErr.StatusCode, gin.H{
				"description": common.MessageWithRequestId(reportErr.Error(), c.GetString(common.RequestIdKey)),
				"type":        string(reportErr.GetErrorCode()),
				"code":        code,
			})
			return
		}
		if relayInfo.RelayMode == relayconstant.RelayModeSwapFace {
			mjErr = relay.RelaySwapFace(c, relayInfo)
		} else {
			mjErr = relay.RelayMidjourneySubmit(c, relayInfo)
		}
	}
	//err = relayMidjourneySubmit(c, relayMode)
	log.Println(mjErr)
	if mjErr != nil {
		policy.Successful = false
		statusCode := http.StatusBadRequest
		if mjErr.Code == 30 {
			mjErr.Result = i18n.T(c, i18n.MsgRelayGroupSaturated)
			statusCode = http.StatusTooManyRequests
		}
		reportErr = types.NewErrorWithStatusCode(fmt.Errorf("%s %s", mjErr.Description, mjErr.Result), types.ErrorCodeBadResponseStatusCode, statusCode)
		c.JSON(statusCode, gin.H{
			"description": fmt.Sprintf("%s %s", mjErr.Description, mjErr.Result),
			"type":        "upstream_error",
			"code":        mjErr.Code,
		})
		channelId := c.GetInt("channel_id")
		logger.LogError(c, common.LogText("relay error (channel #%d, status code %d): %s", channelId, statusCode, fmt.Sprintf("%s %s", mjErr.Description, mjErr.Result)))
	}
}

// midjourneyRequestPlugins runs the request plugins of a Midjourney
// submission on its client body before the body is read: the request's
// ingress, then the late ingress of its channel. A Midjourney submission
// has one attempt, so the late record stays with the request's. A stop is
// written to the error log.
func midjourneyRequestPlugins(c *gin.Context, relayInfo *relaycommon.RelayInfo) *types.NewAPIError {
	_, steps, record, apiErr := requestplugin.SubmitIngress(c, types.RelayFormatMjProxy, common.GetContextKeyString(c, constant.ContextKeyOriginalModel))
	relayInfo.SetRequestPluginIngress(steps, record)
	channelID := 0
	if apiErr == nil {
		relayInfo.InitChannelMeta(c)
		channelID = relayInfo.ChannelId
		_, apiErr = requestplugin.TaskAttempt(c, relayInfo)
		relayInfo.SetRequestPluginIngress(relayInfo.RequestPluginSteps, relayInfo.RequestPluginRecord)
	}
	if apiErr != nil {
		service.RecordRelayErrorLog(c, channelID, apiErr, relayInfo)
	}
	return apiErr
}

func RelayNotImplemented(c *gin.Context) {
	err := types.OpenAIError{
		Message: "API not implemented",
		Type:    "new_api_error",
		Param:   "",
		Code:    "api_not_implemented",
	}
	c.JSON(http.StatusNotImplemented, gin.H{
		"error": err,
	})
}

func RelayNotFound(c *gin.Context) {
	// The web fallback may already have applied static-asset cache headers.
	// A missing API or asset can appear after an upgrade; never cache its 404.
	c.Header("Cache-Control", "no-store, no-cache, must-revalidate, private, max-age=0")
	c.Header("Pragma", "no-cache")
	c.Header("Expires", "0")
	err := types.OpenAIError{
		Message: fmt.Sprintf("Invalid URL (%s %s)", c.Request.Method, c.Request.URL.Path),
		Type:    "invalid_request_error",
		Param:   "",
		Code:    "",
	}
	c.JSON(http.StatusNotFound, gin.H{
		"error": err,
	})
}

// RelayTaskPluginEndpoint keeps unclaimed shared-endpoint traffic on its
// existing handler while claimed requests enter the generation-pinned
// host-owned protocol bridge.
func RelayTaskPluginEndpoint(c *gin.Context, fallback gin.HandlerFunc) {
	pinnedValue, exists := c.Get(pluginruntime.ContextKeyPinnedEndpoint)
	if !exists {
		fallback(c)
		return
	}
	pinned, ok := pinnedValue.(pluginruntime.PinnedEndpoint)
	if !ok || pinned.Plugin == nil || pinned.Generation == nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"error": gin.H{
				"message": "Task protocol request failed",
				"type":    "new_api_error",
				"code":    "task_protocol_error",
			},
		})
		return
	}
	switch pinned.Protocol {
	case "openai_responses":
		serveTaskPluginProtocol(c, pinned, defaultPluginProtocolBridgeDeps())
	case pluginruntime.ProtocolOpenAIImage:
		serveTaskPluginImageProtocol(c, pinned, defaultPluginProtocolBridgeDeps())
	default:
		fallback(c)
	}
}

func RelayTaskFetch(c *gin.Context) {
	service.CaptureTaskClientSource(c)
	relayInfo, err := relaycommon.GenRelayInfo(c, types.RelayFormatTask, nil, nil)
	if err != nil {
		respondTaskError(c, &taskdto.TaskError{
			Code:       "gen_relay_info_failed",
			Message:    err.Error(),
			StatusCode: http.StatusInternalServerError,
		})
		return
	}
	if taskErr := relay.RelayTaskFetch(c, relayInfo.RelayMode); taskErr != nil {
		respondTaskError(c, taskErr)
	}
}

type taskSubmissionOutcome struct {
	Result    *relay.TaskSubmitResult
	Task      *model.Task
	RelayInfo *relaycommon.RelayInfo
}

func RelayTask(c *gin.Context) {
	var relayInfo *relaycommon.RelayInfo
	var taskErr *taskdto.TaskError
	// Registered first so that it runs last: the request plugins' report
	// hooks receive the submission once the client has the response.
	defer func() {
		requestplugin.Report(c, types.RelayFormatTask, relayInfo, nil, taskReportError(taskErr))
	}()
	relayInfo, err := relaycommon.GenRelayInfo(c, types.RelayFormatTask, nil, nil)
	if err != nil {
		respondTaskSubmissionError(c, &taskdto.TaskError{
			Code:       "gen_relay_info_failed",
			Message:    err.Error(),
			StatusCode: http.StatusInternalServerError,
		})
		return
	}
	if action := c.GetString("task_action"); action != "" {
		relayInfo.Action = action
	}

	if taskErr = relay.ResolveOriginTask(c, relayInfo); taskErr != nil {
		respondTaskSubmissionError(c, taskErr)
		return
	}
	if taskErr = relay.ApplyOriginTaskAffinity(c, relayInfo); taskErr != nil {
		respondTaskSubmissionError(c, taskErr)
		return
	}

	var outcome *taskSubmissionOutcome
	outcome, taskErr = executeTaskSubmission(c, relayInfo)
	if taskErr != nil {
		respondTaskSubmissionError(c, taskErr)
		return
	}
	presentTaskSubmission(c, outcome)
}

// taskReportError is the error a task submission's client received, as the
// request plugins' report record shows it; nil when it succeeded.
func taskReportError(taskErr *taskdto.TaskError) *types.NewAPIError {
	if taskErr == nil {
		return nil
	}
	err := taskErr.Error
	if err == nil {
		err = errors.New(taskErr.Message)
	}
	return types.NewErrorWithStatusCode(err, types.ErrorCode(taskErr.Code), taskErr.StatusCode)
}

// executeTaskSubmission owns the retry, billing, and persistence lifecycle.
// It deliberately performs no client response writes so JSON and protocol
// presenters share the same durable task barrier. Its cancellation semantics
// come from c.Request.Context: native task endpoints use the client context,
// while the Responses bridge supplies an independently bounded context.
func executeTaskSubmission(c *gin.Context, relayInfo *relaycommon.RelayInfo) (*taskSubmissionOutcome, *taskdto.TaskError) {
	return executeTaskSubmissionWith(c, relayInfo, relay.RelayTaskSubmit)
}

type taskSubmitAttempt func(*gin.Context, *relaycommon.RelayInfo) (*relay.TaskSubmitResult, *taskdto.TaskError)

func executeTaskSubmissionWith(
	c *gin.Context,
	relayInfo *relaycommon.RelayInfo,
	submit taskSubmitAttempt,
) (outcome *taskSubmissionOutcome, submissionErr *taskdto.TaskError) {
	service.CaptureTaskClientSource(c)
	defer func() {
		if submissionErr != nil {
			if dispatch := service.VideoQueueDispatchFromContext(c); dispatch != nil && !dispatch.Prepared && !dispatch.SendFenced {
				dispatch.PreflightCode, _ = service.TaskSubmissionFailure(submissionErr.Code)
			}
			service.RecordRelayError(c, taskSubmissionAPIError(submissionErr), relayInfo)
		}
	}()
	policy := service.RequestPolicy(c)
	diagnostics := newTaskPluginSubmitDiagnostics(c)
	diagnostics.start(relayInfo)
	var result *relay.TaskSubmitResult
	var taskErr *taskdto.TaskError
	durable := false
	stage := "start"
	defer func() {
		if media := service.MediaSubmissionFromContext(c); media != nil {
			if media.SlotReleased && media.NotSubmittedReceipt != nil {
				return
			}
			if media.MayHaveSent || media.BillingUncertain {
				if outcome == nil || submissionErr != nil {
					service.PreserveMediaUnknown(media)
					outcome, submissionErr = mediaUnknownOutcome(c, relayInfo), nil
				}
				return
			}
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			service.SetTaskSubmissionFailure(media.Task, submissionErr)
			refundRequired := media.Task.Quota > 0 || relayInfo.Billing != nil && relayInfo.Billing.NeedsRefund()
			if err := model.ReleaseMediaUnsentWithRefund(cleanupCtx, media.Task, refundRequired); err != nil {
				service.PreserveMediaUnknown(media)
				outcome, submissionErr = mediaUnknownOutcome(c, relayInfo), nil
				return
			}
			media.SlotReleased = true
			if refundRequired {
				if relayInfo.Billing != nil {
					diagnostics.refund(stage)
					relayInfo.Billing.Refund(c)
				}
				if !media.RefundConfirmed {
					service.PreserveMediaUnknown(media)
					outcome, submissionErr = mediaUnknownOutcome(c, relayInfo), nil
					return
				}
			}
			receipt, _, err := service.ProjectMediaTaskSubmission(cleanupCtx, media.Task)
			if err != nil || receipt == nil {
				service.PreserveMediaUnknown(media)
				outcome, submissionErr = mediaUnknownOutcome(c, relayInfo), nil
				return
			}
			media.NotSubmittedReceipt = receipt
			return
		}
		if h3 := service.H3SubmissionFromContext(c); h3 != nil {
			if h3.Rejected {
				cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := model.RejectH3Submission(cleanupCtx, h3.Task); err != nil {
					service.PreserveH3Unknown(h3)
					outcome = h3UnknownOutcome(c, relayInfo)
					submissionErr = nil
					return
				}
				h3.SlotReleased = true
				h3.Task.Status = model.TaskStatusFailure
				h3.Task.FailReason = h3.RejectedMessage
				service.RecordH3AttemptFailure(c, relayInfo, h3.Task.ChannelId, service.H3SubmitRejectionError(c))
				if relayInfo.Billing != nil {
					relayInfo.Billing.Refund(c)
				}
				if !h3.RefundConfirmed {
					service.PreserveH3Unknown(h3)
					outcome = h3UnknownOutcome(c, relayInfo)
					submissionErr = nil
				}
				return
			}
			if h3.MayHaveSent || h3.BillingUncertain {
				if outcome == nil || submissionErr != nil {
					service.PreserveH3Unknown(h3)
					outcome = h3UnknownOutcome(c, relayInfo)
					submissionErr = nil
				}
				return
			}
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			service.SetTaskSubmissionFailure(h3.Task, submissionErr)
			refundRequired := h3.Task.Quota > 0 || (relayInfo.Billing != nil && relayInfo.Billing.NeedsRefund())
			if releaseErr := model.ReleaseH3BeforeSendWithRefund(cleanupCtx, h3.Task, refundRequired); releaseErr != nil {
				logger.LogError(c, "failed to release unsent H3 admission")
				service.PreserveH3Unknown(h3)
				outcome = h3UnknownOutcome(c, relayInfo)
				submissionErr = nil
				return
			}
			h3.SlotReleased = true
			if refundRequired {
				if relayInfo.Billing != nil {
					diagnostics.refund(stage)
					relayInfo.Billing.Refund(c)
				}
				if !h3.RefundConfirmed {
					service.PreserveH3Unknown(h3)
					outcome = h3UnknownOutcome(c, relayInfo)
					submissionErr = nil
					return
				}
			}
			receipt, receiptErr := service.H3NotSubmittedReceipt(cleanupCtx, h3.Task)
			if receiptErr != nil || receipt == nil {
				service.PreserveH3Unknown(h3)
				outcome = h3UnknownOutcome(c, relayInfo)
				submissionErr = nil
				return
			}
			h3.NotSubmittedReceipt = receipt
			return
		}
		// The client of a relayed event stream already holds the vendor's
		// work, so the submission is billed instead of refunded.
		if !durable && relayInfo.Billing != nil && !c.Writer.Written() {
			diagnostics.refund(stage)
			relayInfo.Billing.Refund(c)
		}
	}()
	defer func() {
		if recovered := recover(); recovered != nil {
			if media := service.MediaSubmissionFromContext(c); media != nil && (media.MayHaveSent || media.BillingUncertain) {
				service.PreserveMediaUnknown(media)
				outcome, submissionErr = mediaUnknownOutcome(c, relayInfo), nil
				return
			}
			if h3 := service.H3SubmissionFromContext(c); h3 != nil && (h3.MayHaveSent || h3.BillingUncertain) {
				service.PreserveH3Unknown(h3)
				outcome = h3UnknownOutcome(c, relayInfo)
				submissionErr = nil
				return
			}
			panic(recovered)
		}
	}()
	stage = "before_attempt"
	if requestErr := c.Request.Context().Err(); requestErr != nil {
		diagnostics.cancelled("before_attempt", 0)
		return nil, service.TaskErrorWrapperLocal(requestErr, "request_cancelled", http.StatusRequestTimeout)
	}

	// The request plugins' ingress runs once, on the client body, before the
	// submission is validated, priced or reserved; a changed body is decoded
	// again.
	stage = "request_plugins"
	var format types.RelayFormat = types.RelayFormatTask
	if pinnedValue, exists := c.Get(pluginruntime.ContextKeyPinnedEndpoint); exists {
		if pinned, ok := pinnedValue.(pluginruntime.PinnedEndpoint); ok && (pinned.Protocol == string(types.RelayFormatOpenAIResponses) || pinned.Protocol == pluginruntime.ProtocolOpenAIImage) {
			format = types.RelayFormat(pinned.Protocol)
		}
	}
	ingressModel := relayInfo.OriginModelName
	if ingressModel == "" {
		ingressModel = common.GetContextKeyString(c, constant.ContextKeyOriginalModel)
	}
	changed, ingressSteps, ingressRecord, ingressErr := requestplugin.SubmitIngress(c, format, ingressModel)
	relayInfo.SetRequestPluginIngress(ingressSteps, ingressRecord)
	if ingressErr != nil {
		// The submission reached no channel and reserved nothing; its error
		// log shows what the plugins did.
		service.RecordRelayErrorLog(c, 0, ingressErr, relayInfo)
		taskErr = requestplugin.TaskError(ingressErr)
		diagnostics.failed(stage, "request_plugin", taskErr, false)
		return nil, taskErr
	}
	if changed {
		if taskErr = middleware.RefreshTaskPluginRequest(c); taskErr != nil {
			diagnostics.failed(stage, "request_decode", taskErr, false)
			return nil, taskErr
		}
	}

	retryParam := &service.RetryParam{
		Ctx:         c,
		TokenGroup:  relayInfo.TokenGroup,
		ModelName:   relayInfo.OriginModelName,
		RequestPath: c.Request.URL.Path,
		Retry:       common.GetPointer(0),
	}
	var mediaRetryChannel *model.Channel
	var mediaRetryKey string
	var mediaRetryKeyIndex int
	mediaAttemptedKeys := make(map[int]map[string]bool)
	// Catalog rejection candidates are verified before any admission or funds.
	// They have a separate budget and never masquerade as capacity failures.
	relay.BeginTaskCatalogCandidateBudget(c)
	catalogCandidates := 0
	var lastCatalogError *taskdto.TaskError

	for ; retryParam.GetRetry() <= common.RetryTimes; retryParam.IncreaseRetry() {
		relayInfo.RetryIndex = retryParam.GetRetry()
		relayInfo.RuntimeHeadersOverride = nil
		relayInfo.UseRuntimeHeadersOverride = false

		stage = "select_channel"
		if requestErr := c.Request.Context().Err(); requestErr != nil {
			diagnostics.cancelled("before_attempt", retryParam.GetRetry()+1)
			taskErr = service.TaskErrorWrapperLocal(requestErr, "request_cancelled", http.StatusRequestTimeout)
			break
		}
		var channel *model.Channel

		if mediaRetryChannel != nil {
			channel = mediaRetryChannel
			mediaRetryChannel = nil
			common.SetContextKey(c, constant.ContextKeyChannelKey, mediaRetryKey)
			common.SetContextKey(c, constant.ContextKeyChannelMultiKeyIndex, mediaRetryKeyIndex)
			policy.BeginAttempt(channel, relayInfo.UsingGroup)
		} else if lockedCh, ok := relayInfo.LockedChannel.(*model.Channel); ok && lockedCh != nil {
			channel = lockedCh
			policy.BeginAttempt(channel, relayInfo.UsingGroup)
			if retryParam.GetRetry() > 0 {
				if setupErr := middleware.SetupContextForSelectedChannel(c, channel, relayInfo.OriginModelName); setupErr != nil {
					taskErr = service.TaskErrorWrapperLocal(setupErr.Err, "setup_locked_channel_failed", http.StatusInternalServerError)
					break
				}
			}
		} else {
			var channelErr *types.NewAPIError
			channel, channelErr = getChannel(c, relayInfo, retryParam)
			if channelErr != nil {
				if lastCatalogError != nil {
					taskErr = lastCatalogError
					break
				}
				if len(h3FullChannels(c)) > 0 {
					taskErr = service.TaskErrorWrapperLocal(model.ErrH3Capacity, service.H3CapacityCode, http.StatusTooManyRequests)
					taskErr.NoRetry = true
					break
				}
				if len(mediaFullChannels(c)) > 0 {
					taskErr = service.TaskErrorWrapperLocal(model.ErrMediaCapacity, service.MediaCapacityCode, http.StatusTooManyRequests)
					taskErr.NoRetry = true
					break
				}
				logger.LogError(c, channelErr.Error())
				taskErr = service.TaskErrorWrapperLocal(channelErr.Err, "get_channel_failed", channelErr.StatusCode)
				break
			}
		}
		diagnostics.attempt(retryParam.GetRetry()+1, channel, relayInfo.LockedChannel != nil)

		service.AppendUsedChannel(c, channel.Id)
		bodyStorage, bodyErr := common.GetBodyStorage(c)
		if bodyErr != nil {
			stage = "read_body"
			if common.IsRequestBodyTooLargeError(bodyErr) || errors.Is(bodyErr, common.ErrRequestBodyTooLarge) {
				taskErr = service.TaskErrorWrapperLocal(bodyErr, "read_request_body_failed", http.StatusRequestEntityTooLarge)
			} else {
				taskErr = service.TaskErrorWrapperLocal(bodyErr, "read_request_body_failed", http.StatusBadRequest)
			}
			break
		}
		c.Request.Body = io.NopCloser(bodyStorage)

		stage = "submit"
		result, taskErr = submit(c, relayInfo)
		if relay.ConsumeTaskCatalogUnsentRejection(c, relayInfo, taskErr) {
			catalogCandidates++
			lastCatalogError = taskErr
			diagnostics.attemptFailed(retryParam.GetRetry()+1, channel, taskErr, false)
			if catalogCandidates >= 16 || !relay.TaskCatalogCandidateBudgetAvailable(c) {
				break
			}
			attempted := mediaAttemptedKeys[channel.Id]
			if attempted == nil {
				attempted = make(map[string]bool)
				mediaAttemptedKeys[channel.Id] = attempted
			}
			attempted[common.GetContextKeyString(c, constant.ContextKeyChannelKey)] = true
			nextKey, nextIndex, nextErr := service.NextMediaAdmissionKey(c, channel, relayInfo, attempted)
			if nextErr != nil {
				break
			}
			if nextKey != "" {
				mediaRetryChannel, mediaRetryKey, mediaRetryKeyIndex = channel, nextKey, nextIndex
				retryParam.ResetRetryNextTry()
				continue
			}
			_, pinned, _ := service.GetChannelConstraints(c).ResolvedPin()
			if pinned || relayInfo.LockedChannel != nil || policy.SessionMode == "strict" {
				break
			}
			service.GetChannelConstraints(c).AddFilter(taskdto.ChannelFilter{Kind: taskdto.FilterExcludedChannels, ExcludedChannelIDs: []int{channel.Id}})
			retryParam.ResetRetryNextTry()
			continue
		}
		lastCatalogError = nil
		media := service.MediaSubmissionFromContext(c)
		// An error code alone never proves a refusal. The resolver requires
		// the original bound POST evidence and a committed refund receipt.
		if media != nil && media.MayHaveSent && result == nil && taskErr != nil && taskErr.Code == service.MediaRejectedCode && taskErr.NoRetry {
			diagnosticErr := service.RecordMediaAttemptFailure(c, relayInfo, channel.Id, taskErr)
			diagnostics.attemptFailed(retryParam.GetRetry()+1, channel, diagnosticErr, false)
			if err := service.ResolveMediaCreateRejection(c, relayInfo); err != nil {
				service.PreserveMediaUnknown(media)
				return mediaUnknownOutcome(c, relayInfo), nil
			}
			return nil, taskErr
		}
		if media != nil && media.MayHaveSent && (taskErr != nil || result == nil) {
			diagnosticErr := service.RecordMediaAttemptFailure(c, relayInfo, channel.Id, taskErr)
			diagnostics.attemptFailed(retryParam.GetRetry()+1, channel, diagnosticErr, false)
			service.PreserveMediaUnknown(media)
			return mediaUnknownOutcome(c, relayInfo), nil
		}
		if h3 := service.H3SubmissionFromContext(c); h3 != nil && h3.MayHaveSent && !h3.Rejected && (taskErr != nil || result == nil) {
			diagnosticErr := service.RecordH3AttemptFailure(c, relayInfo, channel.Id, taskErr)
			diagnostics.attemptFailed(retryParam.GetRetry()+1, channel, diagnosticErr, false)
			service.PreserveH3Unknown(h3)
			return h3UnknownOutcome(c, relayInfo), nil
		}
		if taskErr != nil && taskErr.Code == service.H3CapacityCode {
			_, pinned, _ := service.GetChannelConstraints(c).ResolvedPin()
			full := append(h3FullChannels(c), channel.Id)
			c.Set("h3_full_channels", full)
			if pinned || relayInfo.LockedChannel != nil || policy.SessionMode == "strict" || len(full) >= 16 {
				taskErr.NoRetry = true
				break
			}
			service.GetChannelConstraints(c).AddFilter(taskdto.ChannelFilter{Kind: taskdto.FilterExcludedChannels, ExcludedChannelIDs: []int{channel.Id}})
			retryParam.ResetRetryNextTry()
			continue
		}
		if taskErr != nil && taskErr.Code == service.MediaCapacityCode {
			attempted := mediaAttemptedKeys[channel.Id]
			if attempted == nil {
				attempted = make(map[string]bool)
				mediaAttemptedKeys[channel.Id] = attempted
			}
			attempted[common.GetContextKeyString(c, constant.ContextKeyChannelKey)] = true
			nextKey, nextIndex, nextErr := service.NextMediaAdmissionKey(c, channel, relayInfo, attempted)
			if nextErr != nil {
				taskErr = service.TaskErrorWrapperLocal(errors.New("Media account admission is unavailable"), "media_admission_unavailable", http.StatusServiceUnavailable)
				taskErr.NoRetry = true
				break
			}
			if nextKey != "" {
				mediaRetryChannel, mediaRetryKey, mediaRetryKeyIndex = channel, nextKey, nextIndex
				retryParam.ResetRetryNextTry()
				continue
			}
			_, pinned, _ := service.GetChannelConstraints(c).ResolvedPin()
			full := append(mediaFullChannels(c), channel.Id)
			c.Set("media_full_channels", full)
			if pinned || relayInfo.LockedChannel != nil || policy.SessionMode == "strict" || len(full) >= 64 {
				taskErr.NoRetry = true
				break
			}
			service.GetChannelConstraints(c).AddFilter(taskdto.ChannelFilter{Kind: taskdto.FilterExcludedChannels, ExcludedChannelIDs: []int{channel.Id}})
			retryParam.ResetRetryNextTry()
			continue
		}
		if taskErr != nil && service.H3SubmissionFromContext(c) != nil {
			taskErr.NoRetry = true
		}
		if taskErr != nil && service.MediaSubmissionFromContext(c) != nil {
			taskErr.NoRetry = true
		}
		if requestErr := c.Request.Context().Err(); requestErr != nil && service.H3SubmissionFromContext(c) == nil && service.MediaSubmissionFromContext(c) == nil {
			diagnostics.cancelled("after_submit", retryParam.GetRetry()+1)
			taskErr = service.TaskErrorWrapperLocal(requestErr, "request_cancelled", http.StatusRequestTimeout)
			break
		}
		if taskErr == nil {
			diagnostics.attemptSucceeded(retryParam.GetRetry()+1, result)
			break
		}

		taskAPIError := taskSubmissionAPIError(taskErr)
		relayInfo.LastError = taskAPIError
		decision := decideTaskRetry(c, taskErr, common.RetryTimes-retryParam.GetRetry())
		service.RecordPolicyFailure(c, channel.Id, taskAPIError, decision)
		if !taskErr.LocalError {
			processChannelError(c,
				*types.NewChannelError(channel.Id, channel.Type, channel.Name, channel.ChannelInfo.IsMultiKey,
					common.GetContextKeyString(c, constant.ContextKeyChannelKey), channel.GetAutoBan()),
				taskAPIError,
				relayInfo)
		} else if requestplugin.Stopped(taskErr) {
			// A request plugin stopped the attempt; its error log shows what
			// the plugins did.
			service.RecordRelayErrorLog(c, channel.Id, taskReportError(taskErr), relayInfo)
		}

		willRetry := decision.Action == "retry"
		diagnostics.attemptFailed(retryParam.GetRetry()+1, channel, taskErr, willRetry)
		if !willRetry {
			break
		}
	}

	useChannel := c.GetStringSlice("use_channel")
	if len(useChannel) > 1 {
		retryLogStr := common.LogText("retry: %s", strings.Trim(strings.Join(strings.Fields(fmt.Sprint(useChannel)), "->"), "[]"))
		logger.LogInfo(c, retryLogStr)
	}

	if taskErr != nil {
		if taskErr.Code == service.MediaCapacityCode {
			if rejectionErr := service.RecordMediaCapacityRejection(c); rejectionErr != nil {
				taskErr = rejectionErr
			}
		}
		diagnostics.failed(stage, "task_error", taskErr, false)
		return nil, taskErr
	}
	if result == nil {
		taskErr = service.TaskErrorWrapperLocal(errors.New("task submission returned no result"), "task_submit_failed", http.StatusInternalServerError)
		diagnostics.failed("submit", "missing_result", taskErr, false)
		return nil, taskErr
	}
	if requestErr := c.Request.Context().Err(); requestErr != nil && service.H3SubmissionFromContext(c) == nil && service.MediaSubmissionFromContext(c) == nil {
		diagnostics.cancelled("before_reserve", retryParam.GetRetry()+1)
		return nil, service.TaskErrorWrapperLocal(requestErr, "request_cancelled", http.StatusRequestTimeout)
	}

	// Reserve any submit-time upward billing adjustment before persistence.
	// This keeps insertion failures fully refundable while ensuring settlement
	// after the barrier normally has a zero positive delta. A relayed event
	// stream is billed even when this reserve fails: settlement then charges
	// past the available quota, as it does for any usage above its reservation.
	if relayInfo.Billing != nil {
		stage = "reserve"
		diagnostics.reserve("reserve_start", result.Quota)
		if err := markH3BillingUncertain(c); err != nil {
			return nil, service.TaskErrorWrapperLocal(errors.New("failed to persist H3 billing adjustment fence"), "h3_billing_snapshot_failed", http.StatusServiceUnavailable)
		}
		if err := markMediaBillingUncertain(c); err != nil {
			return nil, service.TaskErrorWrapperLocal(errors.New("failed to persist media billing adjustment fence"), "media_billing_snapshot_failed", http.StatusServiceUnavailable)
		}
		if reserveErr := relayInfo.Billing.Reserve(result.Quota); reserveErr != nil {
			common.SysError(common.LogText("reserve adjusted task billing error: %s", reserveErr.Error()))
			if !c.Writer.Written() {
				taskErr = service.TaskErrorWrapperLocal(errors.New("insufficient quota for adjusted task cost"), string(types.ErrorCodeInsufficientUserQuota), http.StatusForbidden)
				diagnostics.failed("reserve", "insufficient_quota", taskErr, false)
				return nil, taskErr
			}
		} else {
			diagnostics.reserve("reserve_complete", result.Quota)
		}
	}
	if requestErr := c.Request.Context().Err(); requestErr != nil && service.H3SubmissionFromContext(c) == nil && service.MediaSubmissionFromContext(c) == nil {
		diagnostics.cancelled("before_insert", retryParam.GetRetry()+1)
		return nil, service.TaskErrorWrapperLocal(requestErr, "request_cancelled", http.StatusRequestTimeout)
	}

	stage = "insert"
	task := model.InitTask(result.Platform, relayInfo)
	if h3 := service.H3SubmissionFromContext(c); h3 != nil {
		task = h3.Task
		if task.SubmitTime == 0 {
			task.SubmitTime = time.Now().Unix()
		}
		task.Status = model.TaskStatusNotStart
	}
	if media := service.MediaSubmissionFromContext(c); media != nil {
		task = media.Task
		if task.SubmitTime == 0 {
			task.SubmitTime = time.Now().Unix()
		}
		task.Status = model.TaskStatusNotStart
	}
	task.PrivateData.Execution = service.TaskExecutionSnapshotFromContext(c)
	task.PrivateData.UpstreamTaskID = result.UpstreamTaskID
	task.PrivateData.BillingSource = relayInfo.BillingSource
	task.PrivateData.FundingRequestId = relayInfo.FundingRequestId
	task.PrivateData.SubscriptionId = relayInfo.SubscriptionId
	task.PrivateData.TokenId = relayInfo.TokenId
	task.PrivateData.NodeName = common.NodeName
	task.PrivateData.BillingContext = &model.TaskBillingContext{
		ModelPrice:      relayInfo.PriceData.ModelPrice,
		GroupRatio:      relayInfo.PriceData.GroupRatioInfo.GroupRatio,
		ModelRatio:      relayInfo.PriceData.ModelRatio,
		OtherRatios:     relayInfo.PriceData.OtherRatios(),
		OriginModelName: relayInfo.OriginModelName,
		PerCallBilling:  common.StringsContains(constant.TaskPricePatches, relayInfo.OriginModelName) || relayInfo.PriceData.UsePrice,
		TieredSnapshot:  relayInfo.TieredBillingSnapshot,
	}
	task.Quota = result.Quota
	task.Data = result.TaskData
	if len(result.PluginState) > 0 {
		task.PrivateData.PluginState = result.PluginState
	}
	// A request plugin instance that may report the task gets it once, at
	// its final state.
	task.PrivateData.RequestPlugins = requestplugin.TaskReport(c, relayInfo)
	task.Action = relayInfo.Action
	if immediate := result.Immediate; immediate != nil {
		task.Status = model.TaskStatus(immediate.Status)
		task.Progress = immediate.Progress
		if immediate.Status == model.TaskStatusSuccess || immediate.Status == model.TaskStatusFailure {
			task.FinishTime = time.Now().Unix()
		}
		if immediate.Status == model.TaskStatusFailure {
			task.FailReason = immediate.Reason
		}
		if immediate.Url != "" {
			task.PrivateData.ResultURL = immediate.Url
		} else if immediate.Status == model.TaskStatusSuccess {
			task.PrivateData.ResultURL = taskcommon.BuildProxyURL(task.TaskID)
		}
	}
	// The presenter reads the in-memory snapshot. Asynchronous tasks also
	// need it in storage for polling and retrieval.
	var insertOmits []string
	immediateTerminal := result.Immediate != nil && (result.Immediate.Status == model.TaskStatusSuccess || result.Immediate.Status == model.TaskStatusFailure)
	if pluginruntime.DiscardsImmediateResult(c) {
		if immediateTerminal {
			task.PrivateData.ResultDiscarded = true
			insertOmits = append(insertOmits, "data")
		} else if pinned, ok := common.GetContextKeyType[pluginruntime.PinnedRoute](c, pluginruntime.ContextKeyPinnedRoute); ok {
			logger.LogWarn(c, common.LogText("task plugin route %s %s declares retainResult: false but returned an asynchronous result; retaining task %s", pinned.Route.Method, pinned.Route.Path, task.TaskID))
		}
	}
	diagnostics.insertStart(task)
	var insertErr error
	if service.H3SubmissionFromContext(c) != nil {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
		insertErr = model.CompleteH3Submission(persistCtx, task, immediateTerminal)
		cancel()
	} else if service.MediaSubmissionFromContext(c) != nil {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
		persistedTask := *task
		if task.PrivateData.ResultDiscarded {
			persistedTask.Data = nil
		}
		insertErr = model.CompleteMediaSubmission(persistCtx, &persistedTask, immediateTerminal)
		cancel()
	} else {
		insertErr = task.InsertWithContext(c.Request.Context(), insertOmits...)
	}
	if insertErr != nil {
		_ = markH3BillingUncertain(c)
		_ = markMediaBillingUncertain(c)
		common.SysError(common.LogText("insert task error: %s", insertErr.Error()))
		taskErr = service.TaskErrorWrapperLocal(errors.New("failed to persist task"), "task_insert_failed", http.StatusInternalServerError)
		diagnostics.failed("insert", "database_error", taskErr, false)
		// The client of a relayed event stream already holds the vendor's
		// work, so it is settled and logged without a task row.
		if c.Writer.Written() {
			if settleErr := service.SettleBilling(c, relayInfo, result.Quota); settleErr != nil {
				common.SysError(common.LogText("settle task billing error: %s", settleErr.Error()))
				return nil, taskErr
			}
			service.LogTaskConsumption(c, relayInfo, task)
		}
		return nil, taskErr
	}
	durable = true
	model.MarkVideoIngressAccepted(c.Request.Context())
	requestplugin.TaskCreated(c)
	if immediateTerminal {
		// Reported once settled, whatever the settlement did.
		defer requestplugin.ReportTask(task)
	}
	stage = "settle"
	diagnostics.durable(task)
	diagnostics.settleStart(task, result.Quota)

	if settleErr := service.SettleBilling(c, relayInfo, result.Quota); settleErr != nil {
		_ = markH3BillingUncertain(c)
		_ = markMediaBillingUncertain(c)
		common.SysError(common.LogText("settle task billing error: %s", settleErr.Error()))
		taskErr = service.TaskErrorWrapperLocal(errors.New("failed to settle task billing"), "task_billing_settlement_failed", http.StatusInternalServerError)
		diagnostics.failed("settle", "billing_error", taskErr, true)
		return nil, taskErr
	}
	perfmetrics.RecordImmediateTaskResult(relayInfo, result.Immediate)
	if task.Status != model.TaskStatusFailure {
		service.MarkRequestPolicySuccess(c, nil)
	} else {
		policy.AddEvent(service.PolicyEvent{Decision: service.PolicyDecision{Action: "stop", Reason: "task_failed", Source: "upstream"}})
		service.RecordTaskFailure(task, "task_submit", "task_failed", http.StatusBadGateway, "", service.TaskFailureDiagnosticsFromData(task.Data, 0))
	}
	service.LogTaskConsumption(c, relayInfo, task)
	diagnostics.complete(task, result.Quota)

	return &taskSubmissionOutcome{Result: result, Task: task, RelayInfo: relayInfo}, nil
}

func h3FullChannels(c *gin.Context) []int {
	value, _ := c.Get("h3_full_channels")
	channels, _ := value.([]int)
	return channels
}

func mediaFullChannels(c *gin.Context) []int {
	value, _ := c.Get("media_full_channels")
	channels, _ := value.([]int)
	return channels
}

func mediaUnknownOutcome(c *gin.Context, info *relaycommon.RelayInfo) *taskSubmissionOutcome {
	media := service.MediaSubmissionFromContext(c)
	return &taskSubmissionOutcome{Result: &relay.TaskSubmitResult{Platform: media.Task.Platform, Quota: media.Task.Quota}, Task: media.Task, RelayInfo: info}
}

func markMediaBillingUncertain(c *gin.Context) error {
	if media := service.MediaSubmissionFromContext(c); media != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		media.BillingUncertain = true
		return model.MarkMediaBillingUncertain(ctx, media.Task.PrivateData.MediaAdmissionID)
	}
	return nil
}

func h3UnknownOutcome(c *gin.Context, info *relaycommon.RelayInfo) *taskSubmissionOutcome {
	h3 := service.H3SubmissionFromContext(c)
	return &taskSubmissionOutcome{Result: &relay.TaskSubmitResult{Platform: h3.Task.Platform, Quota: h3.Task.Quota}, Task: h3.Task, RelayInfo: info}
}

func markH3BillingUncertain(c *gin.Context) error {
	if h3 := service.H3SubmissionFromContext(c); h3 != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return model.MarkH3BillingUncertain(ctx, h3.Task.PrivateData.H3AdmissionID)
	}
	return nil
}

func presentTaskSubmission(c *gin.Context, outcome *taskSubmissionOutcome) {
	diagnostics := newTaskPluginSubmitDiagnostics(c)
	// A native route that relayed the vendor's event stream has answered.
	if c.Writer.Written() {
		diagnostics.present(outcome.Task, "native_stream")
		return
	}
	if media := service.MediaSubmissionFromContext(c); media != nil && media.Unknown {
		presentMediaUnknown(c, media)
		return
	}
	if h3 := service.H3SubmissionFromContext(c); h3 != nil && h3.Unknown {
		presentH3Unknown(c, h3)
		return
	}
	otherRatios := outcome.RelayInfo.PriceData.OtherRatios()
	if otherRatios == nil {
		otherRatios = map[string]float64{}
	}
	if ratiosJSON, err := common.Marshal(otherRatios); err == nil {
		c.Header("X-New-Api-Other-Ratios", string(ratiosJSON))
	}
	if pinnedValue, exists := c.Get(pluginruntime.ContextKeyPinnedRoute); exists {
		if pinned, ok := pinnedValue.(pluginruntime.PinnedRoute); ok && pinned.Plugin != nil && pinned.Route.Render != "" {
			view, err := service.BuildTaskPluginView(outcome.Task)
			requestValue, _ := c.Get(pluginruntime.ContextKeyRouteRequest)
			requestContext, _ := requestValue.(pluginruntime.RouteRequestContext)
			if err == nil {
				viewValue, valueErr := taskPluginProtocolJSONValue(view)
				if valueErr == nil {
					if body, callErr := pinned.Plugin.Engine.CallPath(c.Request.Context(), "native", []string{pinned.Route.Render}, requestContext.JSValue(), viewValue); callErr == nil {
						if sanitized, sanitizeErr := service.SanitizeMediaProofFields(body); sanitizeErr == nil {
							if replyErr := middleware.WriteNativeReply(c, http.StatusOK, sanitized); replyErr == nil {
								diagnostics.present(outcome.Task, "native_presenter")
								return
							} else {
								logger.LogError(c, common.LogText("task plugin native submit presenter failed: %s", replyErr.Error()))
							}
						}
					} else {
						logger.LogError(c, common.LogText("task plugin native submit presenter failed: %s", callErr.Error()))
					}
				} else {
					logger.LogError(c, common.LogText("encode task plugin native submit view failed: %s", valueErr.Error()))
				}
			} else {
				logger.LogError(c, common.LogText("build task plugin native submit view failed: %s", err.Error()))
			}
		}
	}
	if pinnedValue, exists := c.Get(pluginruntime.ContextKeyPinnedEndpoint); exists {
		if pinned, ok := pinnedValue.(pluginruntime.PinnedEndpoint); ok && pinned.Protocol == "openai_video" && pinned.Operation.Name == "create" {
			diagnostics.present(outcome.Task, "openai_video_create")
			c.JSON(http.StatusOK, outcome.Task.ToOpenAIVideo())
			return
		}
	}
	createdAt := outcome.Task.CreatedAt
	if createdAt == 0 {
		createdAt = outcome.Task.SubmitTime
	}
	diagnostics.present(outcome.Task, "host_fallback")
	c.JSON(http.StatusOK, map[string]any{
		"id":         outcome.Task.TaskID,
		"task_id":    outcome.Task.TaskID,
		"status":     "queued",
		"model":      outcome.RelayInfo.OriginModelName,
		"created_at": createdAt,
	})
}

func respondTaskSubmissionError(c *gin.Context, taskErr *taskdto.TaskError) {
	if respondModelConfigurationUnsent(c, taskErr.StatusCode, taskErr.Code, taskErr.Message) {
		return
	}
	service.RecordRequestPolicyTermination(c, taskSubmissionAPIError(taskErr))
	service.RecordRelayError(c, taskSubmissionAPIError(taskErr), nil)
	newTaskPluginSubmitDiagnostics(c).presentError(taskErr)
	// The client of a relayed event stream already has the vendor's events,
	// including any error event; nothing can follow them.
	if c.Writer.Written() {
		return
	}
	if respondMediaNotSubmittedError(c, taskErr, false) {
		return
	}
	if respondH3NotSubmittedError(c, taskErr, false) {
		return
	}
	if respondH3CreateRejectionError(c, taskErr, false) {
		return
	}
	if taskErr.StatusCode == http.StatusTooManyRequests && taskErr.Code == service.H3CapacityCode {
		c.Header("X-New-Api-Task-Id", "")
		c.JSON(http.StatusTooManyRequests, gin.H{"code": taskErr.Code, "message": taskErr.Message, "data": nil, "submission_state": "not_submitted", "retryable": false, "resubmittable": true})
		return
	}
	if h3 := service.H3SubmissionFromContext(c); h3 != nil && taskErr.Code == service.H3AuthRejectedCode && h3.Rejected && h3.SlotReleased && h3.RefundConfirmed {
		c.Header("X-New-Api-Task-Id", h3.Task.TaskID)
		c.JSON(http.StatusBadGateway, gin.H{"code": service.H3AuthRejectedCode, "message": "Upstream authentication rejected the video submission", "data": nil, "submission_state": "failed", "id": h3.Task.TaskID, "task_id": h3.Task.TaskID, "refund_confirmed": true, "retryable": false, "resubmittable": false})
		return
	}
	if middleware.RespondTaskPluginError(c, taskErr) {
		return
	}
	respondTaskError(c, taskErr)
}

func presentMediaUnknown(c *gin.Context, submission *service.MediaSubmission) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-New-Api-Task-Id", submission.Task.TaskID)
	c.JSON(http.StatusAccepted, gin.H{"id": submission.Task.TaskID, "task_id": submission.Task.TaskID,
		"object": submission.MediaKind, "media_kind": submission.MediaKind, "model": submission.Task.Properties.OriginModelName, "status": "unknown",
		"submission_state": "unknown", "retryable": false, "resubmittable": false,
		"recovery": gin.H{"method": "GET", "path": "/v1/tasks/" + submission.Task.TaskID},
		"error":    gin.H{"code": service.MediaUnknownCode, "message": "Submission status is unknown; query this task and do not submit it again"}})
}

func presentH3Unknown(c *gin.Context, submission *service.H3Submission) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-New-Api-Task-Id", submission.Task.TaskID)
	c.JSON(http.StatusAccepted, gin.H{"id": submission.Task.TaskID, "task_id": submission.Task.TaskID,
		"object": "video", "model": submission.Task.Properties.OriginModelName, "status": "unknown", "submission_state": "unknown",
		"resubmittable": false, "retryable": false, "recovery": gin.H{"method": "GET", "path": "/v1/tasks/" + submission.Task.TaskID},
		"error": gin.H{"code": service.H3UnknownCode, "message": "Submission status is unknown; query this task and do not submit it again"}})
}

func respondMediaNotSubmittedError(c *gin.Context, taskErr *taskdto.TaskError, protocol bool) bool {
	media := service.MediaSubmissionFromContext(c)
	if media == nil || media.Unknown || media.NotSubmittedReceipt == nil || taskErr == nil {
		return false
	}
	receipt := media.NotSubmittedReceipt
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-New-Api-Task-Id", receipt.TaskID)
	body := gin.H{"id": receipt.ID, "task_id": receipt.TaskID, "model": receipt.Model,
		"media_kind": receipt.MediaKind,
		"code":       taskErr.Code, "message": taskErr.Message, "data": nil,
		"submission_state": receipt.SubmissionState, "retryable": receipt.Retryable, "resubmittable": receipt.Resubmittable,
		"media_submission_receipt": receipt, "recovery": receipt.Recovery}
	if protocol {
		body["error"] = gin.H{"code": taskErr.Code, "type": "new_api_error", "message": taskErr.Message}
	}
	c.JSON(taskErr.StatusCode, body)
	return true
}

func respondH3CreateRejectionError(c *gin.Context, taskErr *taskdto.TaskError, protocol bool) bool {
	h3 := service.H3SubmissionFromContext(c)
	if h3 == nil || taskErr == nil || (taskErr.Code != model.H3MaterialRejectedCode && taskErr.Code != model.H3MaterialDurationRejectedCode) || !h3.Rejected || !h3.SlotReleased || !h3.RefundConfirmed {
		return false
	}
	receipt, err := service.H3CreateRejectionReceipt(c.Request.Context(), h3.Task)
	failureCode := model.H3MaterialFailureCode(h3.Task)
	if err != nil || receipt == nil || failureCode == "" {
		service.PreserveH3Unknown(h3)
		presentH3Unknown(c, h3)
		return true
	}
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-New-Api-Task-Id", h3.Task.TaskID)
	rejection, _ := model.ParseH3MaterialRejectionBody([]byte(h3.Task.PrivateData.H3CreateRejection.Body))
	body := gin.H{"code": service.MediaRejectedCode, "failure_code": failureCode,
		"message": rejection.Message, "model": h3.Task.Properties.OriginModelName, "media_kind": model.MediaVideo,
		"id": h3.Task.TaskID, "task_id": h3.Task.TaskID, "submission_state": "not_submitted", "refund_confirmed": true,
		"retryable": false, "resubmittable": false, "media_submission_receipt": receipt}
	if protocol {
		body["error"] = gin.H{"code": service.MediaRejectedCode, "type": "invalid_request_error", "message": rejection.Message}
	}
	c.JSON(http.StatusBadRequest, body)
	return true
}

// The receipt was verified from the database after cleanup completed. Both
// task and Responses presenters retain the original business error and HTTP
// status while allowing clients to distinguish this from a lost submission.
func respondH3NotSubmittedError(c *gin.Context, taskErr *taskdto.TaskError, protocol bool) bool {
	h3 := service.H3SubmissionFromContext(c)
	if h3 == nil || h3.Unknown || h3.NotSubmittedReceipt == nil || taskErr == nil {
		return false
	}
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-New-Api-Task-Id", h3.Task.TaskID)
	body := gin.H{"code": taskErr.Code, "message": taskErr.Message, "data": taskErr.Data}
	receipt := h3.NotSubmittedReceipt
	var material *service.H3MaterialValidationError
	if errors.As(taskErr.Error, &material) && material.Code == taskErr.Code {
		details := gin.H{"kind": material.Kind, "index": material.KindIndex, "content_index": material.ContentIndex}
		switch material.Code {
		case "h3_material_aspect_ratio_invalid":
			details["width"], details["height"] = material.Width, material.Height
			body["material_error"] = details
		case "h3_material_duration_invalid":
			details["duration_seconds"], details["minimum_seconds"], details["maximum_seconds"] = material.DurationSeconds, 2, 15
			body["material_error"] = details
		case "h3_material_total_duration_invalid":
			details["duration_seconds"], details["total_duration_seconds"], details["maximum_seconds"] = material.DurationSeconds, material.TotalDurationSeconds, 15
			body["material_error"] = details
		}
	}
	body["id"], body["task_id"] = receipt.ID, receipt.TaskID
	body["submission_code"], body["submission_state"] = receipt.SubmissionCode, receipt.SubmissionState
	body["billing_state"], body["upstream_submitted"] = receipt.BillingState, receipt.UpstreamSubmitted
	body["retryable"], body["resubmittable"], body["recovery"] = receipt.Retryable, receipt.Resubmittable, receipt.Recovery
	if receipt.RefundConfirmed {
		body["refund_confirmed"] = true
	}
	if protocol {
		message := "Task protocol request failed"
		switch taskErr.StatusCode {
		case http.StatusBadRequest:
			message = "Invalid task protocol request"
			if taskErr.Code == "invalid_request" || strings.HasPrefix(taskErr.Code, "invalid_request") {
				message = taskErr.Message
			}
		case http.StatusUnauthorized:
			message = "Authentication failed"
		case http.StatusForbidden:
			message = "Task protocol request was denied"
			if taskErr.Code == "insufficient_user_quota" || taskErr.Code == "pre_consume_token_quota_failed" {
				message = taskErr.Message
			}
		case http.StatusTooManyRequests:
			message = "Too many requests"
		}
		body["message"], body["data"] = message, nil
		body["error"] = gin.H{"code": taskErr.Code, "type": "new_api_error", "message": message}
	}
	c.JSON(taskErr.StatusCode, body)
	return true
}

// respondTaskError 统一输出 Task 错误响应（含 429 限流提示改写）
func respondTaskError(c *gin.Context, taskErr *taskdto.TaskError) {
	service.RecordRelayError(c, taskSubmissionAPIError(taskErr), nil)
	if taskErr.StatusCode == http.StatusTooManyRequests {
		taskErr.Message = i18n.T(c, i18n.MsgRelayGroupUpstreamSaturated)
	}
	c.JSON(taskErr.StatusCode, taskErr)
}

// taskSubmissionAPIError adapts a task error for the shared relay error paths.
// TaskError.Error is nil for many local rejections, so fall back to the message.
func taskSubmissionAPIError(taskErr *taskdto.TaskError) *types.NewAPIError {
	err := taskErr.Error
	if err == nil {
		err = errors.New(taskErr.Message)
	}
	return types.NewOpenAIError(err, types.ErrorCodeBadResponseStatusCode, taskErr.StatusCode)
}

// decideTaskRetry is the single retry decision for task submissions. The
// reason is recorded in the request policy decision events of the log details.
func decideTaskRetry(c *gin.Context, taskErr *taskdto.TaskError, retryTimes int) service.PolicyDecision {
	stop := service.PolicyDecision{Action: "stop", Source: "system"}
	retry := service.PolicyDecision{Action: "retry", Reason: "retry_status_matched", Source: "system"}
	switch {
	case taskErr == nil:
		stop.Reason = "request_completed"
	case taskErr.NoRetry:
		stop.Reason = "task_accepted"
	case requestplugin.Stopped(taskErr):
		stop.Reason, stop.Source = "local_rejection", "plugin"
	case types.IsSkipRetryError(taskSubmissionAPIError(taskErr)):
		stop.Reason = "non_retryable_error"
	case service.ShouldSkipRetryAfterChannelAffinityFailure(c):
		stop.Reason, stop.Source = "strict_session", "session_rule"
		if source := service.RequestPolicy(c).SessionModeSource; source != "" {
			stop.Source = source
		}
	case retryTimes <= 0:
		stop.Reason, stop.Source = "attempt_budget_exhausted", "global"
	case service.GetChannelConstraints(c).SuppressesRetry():
		stop.Reason, stop.Source = "pinned_channel", "channel_constraint"
	case taskErr.StatusCode == http.StatusTooManyRequests, taskErr.StatusCode == 307:
		return retry
	case taskErr.StatusCode/100 == 5:
		// 超时不重试
		if operation_setting.IsAlwaysSkipRetryStatusCode(taskErr.StatusCode) {
			stop.Reason = "system_retry_exclusion"
			break
		}
		return retry
	case taskErr.StatusCode == http.StatusBadRequest, taskErr.StatusCode == 408:
		// azure处理超时不重试
		stop.Reason = "status_not_retryable"
	case taskErr.LocalError:
		stop.Reason = "local_rejection"
	case taskErr.StatusCode/100 == 2:
		stop.Reason = "system_retry_exclusion"
	default:
		return retry
	}
	return stop
}
