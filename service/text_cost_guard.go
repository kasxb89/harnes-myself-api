package service

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
)

func reviewedTextCostError() *types.NewAPIError {
	return types.WithOpenAIError(types.OpenAIError{Code: types.ErrorCodeModelPriceError, Type: "invalid_request_error", Message: "当前模型价格暂不可用，请联系管理员。"}, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
}

// The first hop may already have reached the supplier. This error grants no
// unsent proof; it only prevents another origin/credential submission.
func RejectReviewedTextCostRedirect(_ *http.Request, _ []*http.Request) error {
	return reviewedTextCostError()
}

// DeferReviewedTextCostFunding makes strict opt-in sticky for this request.
// A later fallback cannot drop the requirement by selecting a nil policy.
// Requests that never opt in, including the existing managed-zero domain,
// retain their original funding behavior.
func DeferReviewedTextCostFunding(info *relaycommon.RelayInfo) bool {
	if info == nil {
		return false
	}
	if info.TextCostPolicy != nil && !(info.UsingGroup == "yunshu-managed" && info.PriceData.GroupRatioInfo.GroupRatio == 0) {
		info.TextCostFundingRequired = true
	}
	return info.TextCostFundingRequired
}

// PrepareReviewedTextCostFunding is the only funding entry for strict opt-in
// text. It validates the final request before creating or increasing the
// original BillingSession; the configuration lock is released before IO.
func PrepareReviewedTextCostFunding(c *gin.Context, req *http.Request, info *relaycommon.RelayInfo) error {
	if !DeferReviewedTextCostFunding(info) {
		return nil
	}
	if info.TextCostPolicy == nil || info.TextCostProviderAttempted {
		return reviewedTextCostError()
	}
	release, configErr := LockModelConfiguration(c, info.OriginModelName, info.Request)
	if configErr != nil {
		return configErr
	}
	defer release()
	if err := PrepareReviewedTextCostOutbound(c, req, info); err != nil {
		return err
	}
	if info.TextCostSnapshot == nil || info.TieredBillingSnapshot == nil {
		return reviewedTextCostError()
	}
	// The guard admits only paid ratio1 here; a previously free group must not
	// leave its pre-consume-skipped marker on the newly funded attempt.
	info.PriceData.FreeModel = false
	if info.Billing == nil {
		if apiErr := PreConsumeBilling(c, info.TieredBillingSnapshot.EstimatedQuotaAfterGroup, info); apiErr != nil {
			return apiErr
		}
	} else if err := info.Billing.Reserve(info.TieredBillingSnapshot.EstimatedQuotaAfterGroup); err != nil {
		return types.NewError(err, types.ErrorCodeUpdateDataError, types.ErrOptionWithSkipRetry())
	}
	info.FinalPreConsumedQuota = info.Billing.GetPreConsumedQuota()
	c.Set("model_configuration_billing_started", true)
	return nil
}

// PrepareReviewedTextCostOutbound validates after final overrides and capacity
// rewriting. It does not fund, and creates no unsent/no-charge proof flags.
func PrepareReviewedTextCostOutbound(c *gin.Context, req *http.Request, info *relaycommon.RelayInfo) error {
	if info == nil {
		return nil
	}
	if info.TextCostFundingRequired && (info.TextCostPolicy == nil || info.TextCostProviderAttempted) {
		return reviewedTextCostError()
	}
	if info.TextCostPolicy == nil {
		return nil
	}
	info.TextCostSnapshot = nil
	info.TextCostObservation = nil
	group := info.UsingGroup
	if !info.TextCostFundingRequired && group == "yunshu-managed" && info.PriceData.GroupRatioInfo.GroupRatio == 0 {
		return nil
	}
	p := info.TextCostPolicy
	b := info.TieredBillingSnapshot
	currentGroupRatio := ratio_setting.GetGroupRatio(group)
	if special, ok := ratio_setting.GetGroupGroupRatio(info.UserGroup, group); ok {
		currentGroupRatio = special
	}
	native := req != nil && req.URL != nil && req.URL.Path == "/anthropic/v1/messages"
	responses := req != nil && req.URL != nil && req.URL.Path == "/responses"
	fim := req != nil && req.URL != nil && req.URL.Path == "/beta/completions"
	if req == nil || req.URL == nil || info.ChannelMeta == nil || b == nil ||
		info.OriginModelName != "yunshu-flash" || info.UpstreamModelName != "deepseek-flash" || info.ChannelId != p.ChannelID || info.ChannelType != constant.ChannelTypeDeepSeek ||
		(group != "default" && group != "product") || currentGroupRatio != 1 || info.PriceData.GroupRatioInfo.GroupRatio != 1 || b.GroupRatio != 1 ||
		b.QuotaPerUnit != 500000 || common.QuotaPerUnit != 500000 || operation_setting.USDExchangeRate != 7.3 ||
		!billingexpr.TextCostRetailMatches(p, b.ExprString) || b.ExprHash != p.RetailExpressionSHA ||
		req.Method != http.MethodPost || req.URL.Scheme != "https" || req.URL.Host != "api.deepseek.com" || req.URL.User != nil || req.URL.RawQuery != "" || req.URL.Fragment != "" || (!native && !responses && !fim && req.URL.Path != "/v1/chat/completions") ||
		(req.Host != "" && req.Host != req.URL.Host) || len(req.Header.Values("Authorization")) != 1 || req.Header.Get("Authorization") != "Bearer "+info.ApiKey || req.GetBody == nil {
		return reviewedTextCostError()
	}
	ch, err := model.CacheGetChannel(info.ChannelId)
	if err != nil || ch == nil || ch.ChannelInfo.IsMultiKey || ch.Key != info.ApiKey || ch.HeaderOverride != nil && strings.TrimSpace(*ch.HeaderOverride) != "" && strings.TrimSpace(*ch.HeaderOverride) != "{}" || model.CapacityChannelConfigHash(ch) != p.ChannelConfigSHA256 {
		return reviewedTextCostError()
	}
	s, err := billingexpr.FreezeTextCostPolicy(p, b.BillingTime)
	if err != nil {
		return reviewedTextCostError()
	}
	current, err := billingexpr.FreezeTextCostPolicy(p, time.Now().Unix())
	if err != nil || current.Tier == "peak" && s.Tier != "peak" {
		// Keep the approved customer price/time. A later, dearer tariff cannot
		// be substituted silently or funded under the earlier off-peak proof.
		return reviewedTextCostError()
	}
	copy, err := req.GetBody()
	if err != nil {
		return reviewedTextCostError()
	}
	body, err := io.ReadAll(io.LimitReader(copy, 50<<20+1))
	copy.Close()
	if err != nil || len(body) > 50<<20 || !reviewedOrdinaryFlashBody(body, native, responses, fim) {
		return reviewedTextCostError()
	}
	s.Group = group
	s.Protocol = "openai"
	if native {
		s.Protocol = "anthropic"
	} else if responses {
		s.Protocol = "responses"
	} else if fim {
		s.Protocol = "fim"
	}
	s.ModelVersion = CapturedModelConfigurationVersion(c)
	s.CredentialSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(info.ApiKey)))
	s.BodySHA256 = fmt.Sprintf("%x", sha256.Sum256(body))
	info.TextCostSnapshot = s
	return nil
}

// The first reviewed domain is ordinary text and caller-owned function tools.
// Other provider-priced modalities/tools need separate complete tariff evidence.
func reviewedOrdinaryFlashBody(body []byte, native, responses, fim bool) bool {
	var object map[string]any
	if common.Unmarshal(body, &object) != nil || object["model"] != "deepseek-flash" {
		return false
	}
	for _, key := range []string{"audio", "modalities", "video", "web_search_options"} {
		if value, exists := object[key]; exists && value != nil {
			return false
		}
	}
	if fim {
		_, ok := object["prompt"].(string)
		if suffix := object["suffix"]; suffix != nil {
			if _, valid := suffix.(string); !valid {
				return false
			}
		}
		return ok
	}
	messageValue := object["messages"]
	if responses {
		messageValue = object["input"]
		if instructions, ok := object["instructions"].(string); ok && instructions != "" && messageValue == nil {
			messageValue = []any{map[string]any{"content": instructions}}
		}
	}
	if text, ok := messageValue.(string); responses && ok {
		messageValue = []any{map[string]any{"content": text}}
	}
	messages, ok := messageValue.([]any)
	if !ok || len(messages) == 0 {
		return false
	}
	for _, message := range messages {
		m, ok := message.(map[string]any)
		if !ok {
			return false
		}
		if responses {
			switch m["type"] {
			case "function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output", "tool_search_call", "reasoning":
				continue
			case "tool_search_output":
				// Client search may load functions, never an unreviewed supplier tool.
				for _, key := range []string{"tools", "output"} {
					if definitions, exists := m[key]; exists && definitions != nil {
						list, ok := definitions.([]any)
						if !ok {
							return false
						}
						for _, definition := range list {
							tool, ok := definition.(map[string]any)
							if !ok || tool["type"] != "function" && !(tool["type"] == "custom" && tool["name"] == "apply_patch") {
								return false
							}
						}
					}
				}
				continue
			case nil, "message":
			default:
				return false
			}
		}
		for _, key := range []string{"audio", "input_audio", "video_url", "file"} {
			if m[key] != nil {
				return false
			}
		}
		if !reviewedFlashContent(m["content"], native, 0) {
			return false
		}
	}
	if tools, exists := object["tools"]; exists && tools != nil {
		list, ok := tools.([]any)
		if !ok {
			return false
		}
		for _, tool := range list {
			item, ok := tool.(map[string]any)
			if !ok {
				return false
			}
			if responses && (item["type"] == "custom" && item["name"] == "apply_patch" || item["type"] == "tool_search" && item["execution"] == "client") {
				continue
			}
			if !native && item["type"] != "function" || native && item["type"] != nil && item["type"] != "custom" {
				return false
			}
		}
	}
	return true
}

func reviewedFlashContent(value any, native bool, depth int) bool {
	if depth > 8 {
		return false
	}
	switch content := value.(type) {
	case nil, string:
		return true
	case []any:
		for _, part := range content {
			item, ok := part.(map[string]any)
			if !ok {
				return false
			}
			switch item["type"] {
			case "text", "input_text", "output_text":
				if _, ok := item["text"].(string); !ok {
					return false
				}
			case "image_url", "input_image":
				if native {
					return false
				}
			case "image", "tool_use", "thinking", "redacted_thinking":
				if !native {
					return false
				}
			case "tool_result":
				if !native || !reviewedFlashContent(item["content"], true, depth+1) {
					return false
				}
			default:
				return false
			}
		}
		return true
	default:
		return false
	}
}

const reviewedUsageWindow = 256 << 10

type reviewedTextObservation struct {
	mu                 sync.Mutex
	stream             bool
	native             bool
	responses          bool
	buffer             []byte
	skipLine           bool
	overLimit          bool
	complete           bool
	invalid            bool
	prompt, completion int
	cache              *int
	sawUsage           bool
}

// The wrapper never pre-reads, delays, changes, or persists response bytes.
// SSE keeps only a bounded line and can recover after an oversized content
// line; non-stream JSON above the bound remains unknown.
type reviewedTextBody struct {
	io.ReadCloser
	observed *reviewedTextObservation
}

func (b *reviewedTextBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.observed.feed(p[:n], err == io.EOF, err != nil && err != io.EOF)
	return n, err
}
func (b *reviewedTextBody) Close() error {
	err := b.ReadCloser.Close()
	b.observed.mu.Lock()
	if !b.observed.complete {
		b.observed.invalid = true
	}
	b.observed.mu.Unlock()
	return err
}

func ObserveReviewedTextCostResponse(info *relaycommon.RelayInfo, response *http.Response) {
	if info == nil || info.TextCostSnapshot == nil || response == nil || response.StatusCode != http.StatusOK || response.Body == nil {
		return
	}
	media := strings.TrimSpace(strings.Split(response.Header.Get("Content-Type"), ";")[0])
	o := &reviewedTextObservation{stream: strings.EqualFold(media, "text/event-stream"), native: info.TextCostSnapshot.Protocol == "anthropic", responses: info.TextCostSnapshot.Protocol == "responses"}
	info.TextCostObservation = o
	response.Body = &reviewedTextBody{ReadCloser: response.Body, observed: o}
}

func (o *reviewedTextObservation) feed(data []byte, eof, failed bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if failed {
		o.invalid = true
	}
	if !o.stream {
		if !o.overLimit {
			if len(data) > reviewedUsageWindow-len(o.buffer) {
				o.overLimit = true
				o.buffer = nil
			} else {
				o.buffer = append(o.buffer, data...)
			}
		}
		if eof {
			if !o.overLimit {
				o.parse(o.buffer)
				o.buffer = nil
			}
			o.complete = true
		}
		return
	}
	for _, v := range data {
		if v == '\n' {
			if !o.skipLine {
				o.line(o.buffer)
			}
			o.buffer = o.buffer[:0]
			o.skipLine = false
			continue
		}
		if !o.skipLine {
			if len(o.buffer) == reviewedUsageWindow {
				o.skipLine = true
				o.buffer = o.buffer[:0]
			} else {
				o.buffer = append(o.buffer, v)
			}
		}
	}
	if eof && !o.complete {
		o.invalid = true
	}
}

func (o *reviewedTextObservation) line(line []byte) {
	line = bytes.TrimSuffix(line, []byte{'\r'})
	if !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	payload := bytes.TrimSpace(line[5:])
	if o.complete {
		o.invalid = true
		return
	}
	if bytes.Equal(payload, []byte("[DONE]")) {
		if o.native || o.responses {
			o.invalid = true
		} else {
			o.complete = true
		}
		return
	}
	o.parse(payload)
}

func (o *reviewedTextObservation) parse(body []byte) {
	var root map[string]common.RawMessage
	if !reviewedUniqueJSONKeys(body) || common.Unmarshal(body, &root) != nil {
		o.invalid = true
		return
	}
	if errorBody, exists := root["error"]; exists && string(bytes.TrimSpace(errorBody)) != "null" {
		o.invalid = true
	}
	encoded, exists := root["usage"]
	if o.responses {
		o.parseResponses(root, body)
		return
	}
	if o.native {
		var kind string
		if common.Unmarshal(root["type"], &kind) != nil {
			o.invalid = true
			return
		}
		if o.stream && kind == "message_stop" {
			if exists {
				o.invalid = true
			}
			o.complete = true
			return
		}
		if o.stream && kind != "message_delta" {
			return
		}
		if !o.stream && kind != "message" {
			o.invalid = true
			return
		}
		if !exists {
			o.invalid = true
			return
		}
		o.parseNative(encoded)
		return
	}
	if !exists || bytes.Equal(bytes.TrimSpace(encoded), []byte("null")) {
		return
	}
	var usage struct {
		Prompt     *int `json:"prompt_tokens"`
		Completion *int `json:"completion_tokens"`
		Total      *int `json:"total_tokens"`
		Cache      *int `json:"prompt_cache_hit_tokens"`
		Miss       *int `json:"prompt_cache_miss_tokens"`
		Details    struct {
			Cache  *int `json:"cached_tokens"`
			Image  int  `json:"image_tokens"`
			Audio  int  `json:"audio_tokens"`
			Write  int  `json:"cache_write_tokens"`
			Create int  `json:"cached_creation_tokens"`
		} `json:"prompt_tokens_details"`
		Output struct {
			Image int `json:"image_tokens"`
			Audio int `json:"audio_tokens"`
		} `json:"completion_tokens_details"`
	}
	if common.Unmarshal(encoded, &usage) != nil || usage.Prompt == nil || usage.Completion == nil || usage.Total == nil ||
		*usage.Prompt < 0 || *usage.Completion < 0 || *usage.Prompt > common.MaxQuota || *usage.Completion > common.MaxQuota || int64(*usage.Total) != int64(*usage.Prompt)+int64(*usage.Completion) ||
		usage.Details.Image < 0 || usage.Details.Image > *usage.Prompt || usage.Details.Audio != 0 || usage.Details.Write != 0 || usage.Details.Create != 0 || usage.Output.Image != 0 || usage.Output.Audio != 0 {
		o.invalid = true
		return
	}
	cache := usage.Cache
	if usage.Details.Cache != nil {
		if cache != nil && *cache != *usage.Details.Cache {
			o.invalid = true
			return
		}
		cache = usage.Details.Cache
	}
	if cache != nil && (*cache < 0 || *cache > *usage.Prompt) {
		o.invalid = true
		return
	}
	if usage.Miss != nil && (*usage.Miss < 0 || *usage.Miss > *usage.Prompt || cache != nil && int64(*usage.Miss)+int64(*cache) != int64(*usage.Prompt)) {
		o.invalid = true
		return
	}
	if o.sawUsage && (o.prompt != *usage.Prompt || o.completion != *usage.Completion || (o.cache == nil) != (cache == nil) || o.cache != nil && *o.cache != *cache) {
		o.invalid = true
		return
	}
	o.prompt = *usage.Prompt
	o.completion = *usage.Completion
	o.cache = cache
	o.sawUsage = true
}

func (o *reviewedTextObservation) parseResponses(root map[string]common.RawMessage, body []byte) {
	if o.stream {
		var kind string
		if common.Unmarshal(root["type"], &kind) != nil {
			o.invalid = true
			return
		}
		if kind != "response.completed" && kind != "response.incomplete" && kind != "response.failed" {
			return
		}
		o.complete = true
		if kind == "response.failed" {
			o.invalid = true
			return
		}
		body = root["response"]
	}
	var response struct {
		Status string `json:"status"`
		Usage  *struct {
			Input   *int `json:"input_tokens"`
			Output  *int `json:"output_tokens"`
			Total   *int `json:"total_tokens"`
			Details struct {
				Cache *int `json:"cached_tokens"`
				Audio int  `json:"audio_tokens"`
			} `json:"input_tokens_details"`
			OutputDetails struct {
				Reasoning int `json:"reasoning_tokens"`
				Audio     int `json:"audio_tokens"`
				Image     int `json:"image_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	}
	if common.Unmarshal(body, &response) != nil || (response.Status != "completed" && response.Status != "incomplete") || response.Usage == nil {
		o.invalid = true
		return
	}
	u := response.Usage
	if u.Input == nil || u.Output == nil || *u.Input < 0 || *u.Output < 0 || *u.Input > common.MaxQuota || *u.Output > common.MaxQuota || u.Total != nil && int64(*u.Total) != int64(*u.Input)+int64(*u.Output) || u.Details.Audio != 0 || u.OutputDetails.Audio != 0 || u.OutputDetails.Image != 0 || u.OutputDetails.Reasoning < 0 || u.OutputDetails.Reasoning > *u.Output || u.Details.Cache != nil && (*u.Details.Cache < 0 || *u.Details.Cache > *u.Input) {
		o.invalid = true
		return
	}
	o.prompt = *u.Input
	o.completion = *u.Output
	o.cache = u.Details.Cache
	o.sawUsage = true
}

// common.Unmarshal validates JSON; this bounded lexical pass additionally
// rejects duplicate object keys rather than blessing whichever usage wins.
// Escaped strings and distinct array objects keep independent key sets.
func reviewedUniqueJSONKeys(body []byte) bool {
	var stack []map[string]bool
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case '{':
			stack = append(stack, map[string]bool{})
		case '[':
			stack = append(stack, nil)
		case '}', ']':
			if len(stack) == 0 {
				return false
			}
			stack = stack[:len(stack)-1]
		case '"':
			start := i
			i++
			for i < len(body) {
				if body[i] == '\\' {
					i += 2
					continue
				}
				if body[i] == '"' {
					break
				}
				i++
			}
			if i >= len(body) {
				return false
			}
			end := i + 1
			next := end
			for next < len(body) && (body[next] == ' ' || body[next] == '\n' || body[next] == '\r' || body[next] == '\t') {
				next++
			}
			if next < len(body) && body[next] == ':' && len(stack) > 0 && stack[len(stack)-1] != nil {
				var key string
				if common.Unmarshal(body[start:end], &key) != nil {
					return false
				}
				seen := stack[len(stack)-1]
				if seen[key] {
					return false
				}
				seen[key] = true
			}
		}
		if len(stack) > 128 {
			return false
		}
	}
	return len(stack) == 0
}

func (o *reviewedTextObservation) parseNative(body []byte) {
	var u struct {
		Input  *int `json:"input_tokens"`
		Output *int `json:"output_tokens"`
		Read   *int `json:"cache_read_input_tokens"`
		Write  *int `json:"cache_creation_input_tokens"`
	}
	if common.Unmarshal(body, &u) != nil || u.Input == nil || u.Output == nil || u.Read == nil || u.Write == nil || *u.Input < 0 || *u.Output < 0 || *u.Read < 0 || *u.Write != 0 || int64(*u.Input)+int64(*u.Read) > common.MaxQuota || *u.Output > common.MaxQuota {
		o.invalid = true
		return
	}
	prompt := *u.Input + *u.Read
	if o.sawUsage && (o.prompt != prompt || o.completion != *u.Output || o.cache == nil || *o.cache != *u.Read) {
		o.invalid = true
		return
	}
	o.prompt = prompt
	o.completion = *u.Output
	o.cache = u.Read
	o.sawUsage = true
}

func auditReviewedTextMargin(c *gin.Context, info *relaycommon.RelayInfo, usage *dto.Usage, quota int) map[string]any {
	if info == nil || info.TextCostSnapshot == nil {
		return nil
	}
	admin := map[string]any{"snapshot": info.TextCostSnapshot, "status": "UNKNOWN", "actual_supplier_invoice": false}
	o, ok := info.TextCostObservation.(*reviewedTextObservation)
	if !ok || usage == nil || c.Request != nil && c.Request.Context().Err() != nil || common.GetContextKeyBool(c, constant.ContextKeyLocalCountTokens) || usage.BillingUsage != nil && usage.BillingUsage.Estimated {
		return admin
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	expectedPrompt := o.prompt
	if o.native && o.cache != nil {
		expectedPrompt -= *o.cache
	}
	if !o.complete || o.invalid || o.overLimit || !o.sawUsage || usage.PromptTokens != expectedPrompt || usage.CompletionTokens != o.completion || o.native && (usageSemanticFromUsage(info, usage) != "anthropic" || usage.PromptTokensDetails.CachedTokens != *o.cache || usage.PromptTokensDetails.CacheCreationTokensTotal() != 0) {
		return admin
	}
	if o.cache != nil && usage.PromptTokensDetails.CachedTokens != *o.cache {
		return admin
	}
	minimum, cost, err := billingexpr.ReviewedTextCostFloor(info.TextCostSnapshot, o.prompt, o.completion, o.cache)
	if err != nil {
		return admin
	}
	admin["status"] = "REVIEWED_USAGE_COST_BOUND"
	admin["cost_bound_cny_rational"] = cost
	admin["cache_count_present"] = o.cache != nil
	admin["cost_is_upper_bound"] = o.cache == nil
	admin["minimum_quota"] = minimum
	if minimum > quota {
		admin["status"] = "INVARIANT_NOT_PROVEN"
		return admin
	}
	return admin
}
