package service

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/codebloom"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	builtinplugins "github.com/QuantumNous/new-api/plugins"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
)

var ErrSupplierLiabilityUnavailable = errors.New("supplier liability policy unavailable")

type supplierMediaLiabilitySnapshot struct {
	TaskPrepared bool
	Route        billingexpr.SupplierLiabilityRoute
	DomainID     string
	BodySHA256   string
	Quota        int
}

func SupplierLiabilityTaskPrepared(info *relaycommon.RelayInfo) bool {
	if info == nil {
		return false
	}
	s, ok := info.SupplierLiabilitySnapshot.(supplierMediaLiabilitySnapshot)
	return ok && s.TaskPrepared
}

// AssertSupplierLiabilityQuota compares already rounded, after-group quota
// against one whole-operation nominal liability. No charge is changed here.
func AssertSupplierLiabilityQuota(quota int, amount, currency, perUSD, cnyPerUSD, quotaPerUSD string) error {
	a, e1 := billingexpr.SupplierLiabilityDecimal(amount, true)
	fx, e2 := billingexpr.SupplierLiabilityDecimal(cnyPerUSD, true)
	u, e3 := billingexpr.SupplierLiabilityDecimal(quotaPerUSD, true)
	if quota <= 0 || e1 != nil || e2 != nil || e3 != nil {
		return ErrSupplierLiabilityUnavailable
	}
	retail := decimal.NewFromInt(int64(quota))
	var above bool
	switch currency {
	case "CNY":
		above = perUSD == "" && retail.Mul(fx).GreaterThan(a.Mul(u))
	case "USD":
		above = perUSD == "" && retail.GreaterThan(a.Mul(u))
	case "CREDIT":
		r, err := billingexpr.SupplierLiabilityDecimal(perUSD, true)
		above = err == nil && retail.Mul(r).GreaterThan(a.Mul(u))
	}
	if !above {
		return ErrSupplierLiabilityUnavailable
	}
	return nil
}

func supplierLiabilityPolicyCurrent(info *relaycommon.RelayInfo) error {
	if info == nil || info.SupplierLiabilityPolicy == nil || info.QuotaClamp != nil {
		return ErrSupplierLiabilityUnavailable
	}
	p := info.SupplierLiabilityPolicy
	now := time.Now().Unix()
	if billingexpr.ValidateSupplierLiabilityPolicy(p) != nil || p.Policy != "reviewed_domains" || now < p.EffectiveFrom || now >= p.EffectiveUntil || operation_setting.USDExchangeRate <= 0 || math.IsNaN(operation_setting.USDExchangeRate) || math.IsInf(operation_setting.USDExchangeRate, 0) || common.QuotaPerUnit <= 0 || math.IsNaN(common.QuotaPerUnit) || math.IsInf(common.QuotaPerUnit, 0) {
		return ErrSupplierLiabilityUnavailable
	}
	fx, e1 := billingexpr.SupplierLiabilityDecimal(p.CNYPerUSD, true)
	u, e2 := billingexpr.SupplierLiabilityDecimal(p.QuotaPerUSD, true)
	if e1 != nil || e2 != nil || !fx.Equal(decimal.NewFromFloat(operation_setting.USDExchangeRate)) || !u.Equal(decimal.NewFromFloat(common.QuotaPerUnit)) {
		return ErrSupplierLiabilityUnavailable
	}
	return nil
}

// MatchSupplierLiabilityRoute checks the final selected route/account. Policy
// metadata and client headers cannot substitute for the executing credential.
func MatchSupplierLiabilityRoute(info *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest) (*billingexpr.SupplierLiabilityRoute, error) {
	if supplierLiabilityPolicyCurrent(info) != nil || e == nil || info.ChannelMeta == nil || info.SupplierLiabilityProviderAttempted {
		return nil, ErrSupplierLiabilityUnavailable
	}
	u, err := url.Parse(e.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(e.URL, "?#\\") || e.Method != http.MethodPost {
		return nil, ErrSupplierLiabilityUnavailable
	}
	ch, err := model.CacheGetChannel(info.ChannelId)
	if err != nil || ch == nil || ch.ChannelInfo.IsMultiKey || ch.Key != info.ApiKey {
		return nil, ErrSupplierLiabilityUnavailable
	}
	credential := fmt.Sprintf("%x", sha256.Sum256([]byte(info.ApiKey)))
	origin := u.Scheme + "://" + u.Host
	var match *billingexpr.SupplierLiabilityRoute
	for i := range info.SupplierLiabilityPolicy.Routes {
		r := &info.SupplierLiabilityPolicy.Routes[i]
		if r.ChannelID == info.ChannelId && r.ChannelConfigSHA256 == model.CapacityChannelConfigHash(ch) && r.CredentialSHA256 == credential && r.UpstreamModel == info.UpstreamModelName && r.Protocol == e.Protocol && r.Method == e.Method && r.Origin == origin && r.Path == u.EscapedPath() && r.PluginKey == e.PluginKey && r.PluginVersion == e.PluginVersion && r.PluginSourceSHA256 == e.PluginSourceSHA256 && supplierLiabilityHeadersMatch(r.HeadersExact, e) {
			if match != nil {
				return nil, ErrSupplierLiabilityUnavailable
			}
			match = r
		}
	}
	if match == nil {
		return nil, ErrSupplierLiabilityUnavailable
	}
	return match, nil
}

func supplierLiabilityHeadersMatch(expected map[string]string, e *billingexpr.SupplierLiabilityPreparedRequest) bool {
	if e == nil || e.HeaderValues == nil {
		return false
	}
	actual := make(map[string]string, len(e.HeaderValues))
	for key, values := range e.HeaderValues {
		name := strings.ToLower(key)
		if _, duplicate := actual[name]; duplicate || len(values) != 1 {
			return false
		}
		actual[name] = values[0]
	}
	for key, value := range e.Headers {
		if got, ok := actual[strings.ToLower(key)]; !ok || got != value {
			return false
		}
	}
	for name, value := range actual {
		switch name {
		case "authorization", "x-api-key", "content-type", "accept", "user-agent", "content-length", "connection", "accept-encoding":
			if want, explicit := expected[name]; explicit && value != want {
				return false
			}
		default:
			if want, explicit := expected[name]; !explicit || want != value {
				return false
			}
		}
	}
	for name, want := range expected {
		if value, present := actual[name]; !present || value != want {
			return false
		}
	}
	return true
}

func supplierLiabilityEqual(a, b any) bool {
	x, e1 := common.Marshal(a)
	y, e2 := common.Marshal(b)
	return e1 == nil && e2 == nil && string(x) == string(y)
}

func supplierLiabilityDomainMatches(d billingexpr.SupplierLiabilityDomain, params, facts map[string]any) bool {
	if len(params) != len(d.ParamsExact) {
		return false
	}
	for k, want := range d.ParamsExact {
		got, present := params[k]
		if !present || !supplierLiabilityEqual(got, want) {
			return false
		}
	}
	for k, want := range d.UsageExact {
		got, present := facts[k]
		if !present || !supplierLiabilityEqual(got, want) {
			return false
		}
	}
	for k, bound := range d.UsageBounds {
		got, ok := facts[k]
		value, err := billingexpr.SupplierLiabilityDecimal(fmt.Sprint(got), false)
		lo, e1 := billingexpr.SupplierLiabilityDecimal(bound.Min, false)
		hi, e2 := billingexpr.SupplierLiabilityDecimal(bound.Max, false)
		if !ok || err != nil || e1 != nil || e2 != nil || value.LessThan(lo) || value.GreaterThan(hi) {
			return false
		}
	}
	return true
}

// Only the nonsemantic prompt and durable operation identity are omitted.
// Every other outbound scalar must have an exact reviewed value; arrays,
// references and unrecognised request structure remain unsupported here.
func supplierLiabilityMediaParams(body []byte, task bool, upstream string) (map[string]any, error) {
	var object map[string]any
	if common.Unmarshal(body, &object) != nil || object == nil {
		return nil, ErrSupplierLiabilityUnavailable
	}
	if !task && object["model"] != upstream {
		return nil, ErrSupplierLiabilityUnavailable
	}
	params := maps.Clone(object)
	if task {
		if nested, ok := object["params"].(map[string]any); ok {
			for k := range object {
				if k != "model_id" && k != "modality" && k != "operation" && k != "params" && k != "lane_id" && k != "client_request_id" {
					return nil, ErrSupplierLiabilityUnavailable
				}
			}
			if object["modality"] != "image" {
				return nil, ErrSupplierLiabilityUnavailable
			}
			if native, ok := object["model_id"].(string); !ok || native == "" {
				return nil, ErrSupplierLiabilityUnavailable
			}
			params = maps.Clone(nested)
			params["model_id"] = object["model_id"]
			params["modality"] = object["modality"]
			params["operation"] = object["operation"]
			params["lane_id"] = object["lane_id"]
		} else {
			delete(params, "client_request_id")
		}
	}
	if prompt, exists := params["prompt"]; exists {
		if _, text := prompt.(string); !text {
			return nil, ErrSupplierLiabilityUnavailable
		}
	}
	delete(params, "prompt")
	for _, value := range params {
		switch value.(type) {
		case string, bool, float64:
		default:
			return nil, ErrSupplierLiabilityUnavailable
		}
	}
	return params, nil
}

func supplierLiabilityRetailInvariant(expression string, retained bool, facts map[string]any, d billingexpr.SupplierLiabilityDomain) bool {
	_, body := billingexpr.ParseExprVersion(expression)
	tree, err := parser.Parse(body)
	if err != nil {
		return false
	}
	invalid := false
	ast.Find(tree.Node, func(n ast.Node) bool {
		if builtin, ok := n.(*ast.BuiltinNode); ok {
			switch builtin.Name {
			case "max", "min", "abs", "ceil", "floor":
			default:
				invalid = true
			}
		}
		if id, ok := n.(*ast.IdentifierNode); ok {
			switch id.Value {
			case "tier", "fixed", "max", "min", "abs", "ceil", "floor":
			case "u":
				invalid = invalid || !retained
			default:
				invalid = true
			}
		}
		if call, ok := n.(*ast.CallNode); ok {
			if _, named := call.Callee.(*ast.IdentifierNode); !named {
				invalid = true
			}
			if id, ok := call.Callee.(*ast.IdentifierNode); ok && id.Value == "u" {
				if len(call.Arguments) != 1 {
					invalid = true
				} else if key, ok := call.Arguments[0].(*ast.StringNode); !ok {
					invalid = true
				} else if want, present := d.UsageExact[key.Value]; !present || !supplierLiabilityEqual(facts[key.Value], want) {
					invalid = true
				}
			}
		}
		return false
	})
	return !invalid
}

func supplierLiabilityRetainedSource(info *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest) bool {
	if info == nil || e == nil {
		return false
	}
	if supplierLiabilityCodeBloomSource(info, e) {
		return true
	}
	if e.PluginKey != "ycapi" || !e.HasCompletionUsage {
		return false
	}
	entry, ok := ycapi.Lookup(info.OriginModelName)
	if !ok || entry.Kind != "image" && entry.Kind != "video" {
		return false
	}
	source, err := builtinplugins.Source(e.PluginKey)
	return err == nil && e.PluginSourceSHA256 == fmt.Sprintf("%x", sha256.Sum256([]byte(source)))
}

// This exact builtin CodeBloom branch reports image_count=1 at submission and
// returns no completion overlay. A version label or an arbitrary override is
// insufficient. Its actual nominal whole-request liability is still policy
// authority, not inferred from this source capability.
func supplierLiabilityCodeBloomSource(info *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest) bool {
	if info == nil || info.ChannelMeta == nil || e == nil || e.PluginKey != "codebloom-image" || !e.HasCompletionUsage {
		return false
	}
	entry, ok := codebloom.Lookup(info.OriginModelName)
	if !ok || entry.Kind != "image" || info.UpstreamModelName != entry.ID && info.UpstreamModelName != entry.UpstreamID {
		return false
	}
	source, err := builtinplugins.Source(e.PluginKey)
	return err == nil && e.PluginSourceSHA256 == fmt.Sprintf("%x", sha256.Sum256([]byte(source)))
}

func supplierLiabilityRetainedFacts(e *billingexpr.SupplierLiabilityPreparedRequest, d billingexpr.SupplierLiabilityDomain, facts map[string]any) bool {
	if e.PluginKey != "codebloom-image" {
		return true // the original YC proof retains its existing exact-fact rules
	}
	return len(d.UsageExact) == 1 && supplierLiabilityEqual(d.UsageExact["image_count"], 1) && supplierLiabilityEqual(facts["image_count"], 1)
}

func supplierLiabilityPreparedMediaParams(info *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest, task bool) (map[string]any, error) {
	if task && supplierLiabilityCodeBloomSource(info, e) {
		return supplierLiabilityCodeBloomParams(info, e)
	}
	if task && supplierLiabilityToAPIsSource(info, e) {
		return supplierLiabilityToAPIsParams(e)
	}
	return supplierLiabilityMediaParams(e.Body, task, info.UpstreamModelName)
}

// This deployment plugin fixes n=1 but reports every returned image at
// completion. It is not a retained-exact-count carrier. The reviewed account
// tariff is per request/resolution; its amount remains private policy data.
const supplierToAPIsSourceSHA256 = "f841de42549c70ded83443691516e11018d147f50533846bb7ea905cf2bd5a95"

func supplierLiabilityToAPIsSource(info *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest) bool {
	return info != nil && info.ChannelMeta != nil && e != nil && info.OriginModelName == "yunshu-internal-gpt-image-2" &&
		(info.UpstreamModelName == info.OriginModelName || info.UpstreamModelName == "gpt-image-2") && e.Protocol == "task_plugin" &&
		e.PluginKey == "toapis-image" && e.PluginVersion == "1.2.1" && e.PluginSourceSHA256 == supplierToAPIsSourceSHA256 && e.HasCompletionUsage &&
		e.URL == strings.TrimRight(info.ChannelBaseUrl, "/")+"/v1/images/generations"
}

func supplierLiabilityToAPIsParams(e *billingexpr.SupplierLiabilityPreparedRequest) (map[string]any, error) {
	var body map[string]any
	if common.Unmarshal(e.Body, &body) != nil || body["model"] != "gpt-image-2" || body["n"] != float64(1) {
		return nil, ErrSupplierLiabilityUnavailable
	}
	resolution, ok := body["resolution"].(string)
	if !ok || resolution != "1k" && resolution != "2k" && resolution != "4k" {
		return nil, ErrSupplierLiabilityUnavailable
	}
	if prompt, ok := body["prompt"].(string); !ok || strings.TrimSpace(prompt) == "" {
		return nil, ErrSupplierLiabilityUnavailable
	}
	for key, value := range body {
		switch key {
		case "model", "n", "resolution", "prompt":
		case "size":
			ratio, ok := value.(string)
			if !ok || !slices.Contains([]string{"1:1", "3:2", "2:3", "4:3", "3:4", "5:4", "4:5", "16:9", "9:16", "2:1", "1:2", "21:9", "9:21"}, ratio) {
				return nil, ErrSupplierLiabilityUnavailable
			}
		case "reference_images":
			images, ok := value.([]any)
			if !ok || len(images) > 6 {
				return nil, ErrSupplierLiabilityUnavailable
			}
			for _, image := range images {
				if reference, ok := image.(string); !ok || !strings.HasPrefix(reference, "https://") {
					return nil, ErrSupplierLiabilityUnavailable
				}
			}
		default:
			return nil, ErrSupplierLiabilityUnavailable
		}
	}
	// Only account-tariff selectors are projected. The exact source validates
	// unpriced ratio/reference fields, and the entire ordered body stays hashed.
	return map[string]any{"model": body["model"], "n": body["n"], "resolution": resolution}, nil
}

func supplierToAPIsCompletionFloor(snapshot *billingexpr.BillingSnapshot, d billingexpr.SupplierLiabilityDomain) bool {
	if snapshot == nil || snapshot.ExprVersion != 1 || !snapshot.TaskUsageBilling || len(snapshot.ExprString) > 16384 ||
		snapshot.ExprHash != billingexpr.ExprHashString(snapshot.ExprString) || d.RetailExpressionSHA256 != snapshot.ExprHash ||
		d.Kind != "task_fixed" || d.SettlementUsagePolicy != "completed_output_floor" || len(d.UsageExact) != 2 || len(d.UsageBounds) != 0 ||
		len(snapshot.UsageFacts) != 2 || !supplierLiabilityEqual(snapshot.UsageFacts, d.UsageExact) || !supplierLiabilityEqual(d.UsageExact["image_count"], 1) ||
		!supplierLiabilityEqual(d.UsageExact["resolution"], d.ParamsExact["resolution"]) || !supplierLiabilityRetailInvariant(snapshot.ExprString, true, snapshot.UsageFacts, d) {
		return false
	}
	// SUCCESS from this source has at least one image. Enumerate the complete
	// host-valid integer settlement domain, not sampled output counts. This is
	// a retail floor proof, never a supplier-output or liability-count bound.
	for count := 1; count <= dto.MaxImageN; count++ {
		actual, _, err := EvaluateTaskCompletionUsage(snapshot, map[string]any{"image_count": float64(count)})
		if err != nil || actual.Clamp != nil || actual.ActualQuotaAfterGroup < snapshot.EstimatedQuotaAfterGroup || actual.ActualQuotaAfterGroup <= 0 ||
			count == 1 && actual.ActualQuotaAfterGroup != snapshot.EstimatedQuotaAfterGroup {
			return false
		}
	}
	return true
}

// Only the current builtin's no-reference generation shapes are admitted.
// The Chat carrier is an image request, not ordinary token traffic. Omitting
// its one plain-text prompt is equivalent to the scalar prompt omission;
// arrays, uploads, tools and extra fields cannot disappear in this projection.
func supplierLiabilityCodeBloomParams(info *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest) (map[string]any, error) {
	entry, ok := codebloom.Lookup(info.OriginModelName)
	var body map[string]any
	if !ok || common.Unmarshal(e.Body, &body) != nil || body["model"] != entry.UpstreamID {
		return nil, ErrSupplierLiabilityUnavailable
	}
	u, err := url.Parse(e.URL)
	if err != nil {
		return nil, ErrSupplierLiabilityUnavailable
	}
	switch entry.Transport {
	case "images_generations":
		if len(body) != 5 || !strings.HasSuffix(u.Path, "/v1/images/generations") || body["size"] != "1024x1024" || body["n"] != float64(1) || body["response_format"] != "url" {
			return nil, ErrSupplierLiabilityUnavailable
		}
		prompt, text := body["prompt"].(string)
		if !text || strings.TrimSpace(prompt) == "" || len([]rune(prompt)) > 16000 {
			return nil, ErrSupplierLiabilityUnavailable
		}
		delete(body, "prompt")
		return body, nil
	case "chat_completions":
		if len(body) != 3 || !strings.HasSuffix(u.Path, "/v1/chat/completions") || body["stream"] != false {
			return nil, ErrSupplierLiabilityUnavailable
		}
		messages, valid := body["messages"].([]any)
		if !valid || len(messages) != 1 {
			return nil, ErrSupplierLiabilityUnavailable
		}
		message, valid := messages[0].(map[string]any)
		if !valid || len(message) != 2 || message["role"] != "user" {
			return nil, ErrSupplierLiabilityUnavailable
		}
		prompt, text := message["content"].(string)
		if !text || strings.TrimSpace(prompt) == "" || len([]rune(prompt)) > 16000 {
			return nil, ErrSupplierLiabilityUnavailable
		}
		return map[string]any{"model": body["model"], "stream": false}, nil
	default:
		return nil, ErrSupplierLiabilityUnavailable
	}
}

func supplierLiabilityH3Source(info *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest) bool {
	if info == nil || info.ChannelMeta == nil || e == nil || e.PluginKey != "hailuo" || !e.HasCompletionUsage || info.UpstreamModelName != "MiniMax-H3" || !isMetasoH3BaseURL(info.ChannelBaseUrl) || strings.ContainsAny(info.ChannelBaseUrl, "?#\\") || e.URL != strings.TrimRight(info.ChannelBaseUrl, "/")+"/v2/video_generation" {
		return false
	}
	source, err := builtinplugins.Source("hailuo")
	return err == nil && e.PluginSourceSHA256 == fmt.Sprintf("%x", sha256.Sum256([]byte(source)))
}

// Inspect the already-built content in order. No material is omitted or
// deduplicated, and a file placeholder is not an established URL descriptor.
// Audio is recognized but unavailable until its nominal liability is known.
func supplierLiabilityH3Params(info *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest) (map[string]any, map[string]any, map[string]int, error) {
	bad := func() (map[string]any, map[string]any, map[string]int, error) {
		return nil, nil, nil, ErrSupplierLiabilityUnavailable
	}
	var body map[string]any
	if common.Unmarshal(e.Body, &body) != nil || body["model"] != info.UpstreamModelName {
		return bad()
	}
	for key := range body {
		if key != "model" && key != "content" && key != "resolution" && key != "duration" && key != "ratio" && key != "context_ir_enabled" && key != "fast_mode" && key != "callback_url" && key != "aigc_watermark" {
			return bad()
		}
	}
	resolution, ok := body["resolution"].(string)
	resolution = strings.ToUpper(resolution)
	if !ok || resolution != "480P" && resolution != "768P" && resolution != "1080P" && resolution != "2K" {
		return bad()
	}
	duration, ok := body["duration"].(float64)
	maximum := float64(30)
	if resolution == "2K" {
		maximum = 15
	}
	if !ok || duration < 4 || duration > maximum || math.Trunc(duration) != duration {
		return bad()
	}
	for _, flag := range []string{"context_ir_enabled", "fast_mode"} {
		if body[flag] != false {
			return bad()
		}
	}
	content, ok := body["content"].([]any)
	if !ok || len(content) == 0 {
		return bad()
	}
	counts := map[string]int{"image": 0, "video": 0, "audio": 0}
	text, frame, reference, first, last := false, false, false, 0, 0
	for _, raw := range content {
		item, ok := raw.(map[string]any)
		if !ok {
			return bad()
		}
		if item["type"] == "text" {
			value, ok := item["text"].(string)
			if !ok || len(item) != 2 {
				return bad()
			}
			text = text || strings.TrimSpace(value) != ""
			continue
		}
		kind, ok := item["type"].(string)
		if !ok || kind != "image_url" && kind != "video_url" && kind != "audio_url" {
			return bad()
		}
		for key := range item {
			if key != "type" && key != "role" && key != kind {
				return bad()
			}
		}
		payload, ok := item[kind].(map[string]any)
		if !ok || len(payload) != 1 {
			return bad()
		}
		value, ok := payload["url"].(string)
		if !ok || value == "" || value != strings.TrimSpace(value) || strings.HasPrefix(strings.ToLower(value), "mm_file:") {
			return bad()
		}
		role := ""
		if value, present := item["role"]; present {
			var valid bool
			role, valid = value.(string)
			if !valid {
				return bad()
			}
		}
		switch kind {
		case "image_url":
			counts["image"]++
			switch role {
			case "", "first_frame":
				first++
				frame = true
			case "last_frame":
				last++
				frame = true
			case "middle_frame":
				frame = true
			case "reference_image":
				reference = true
			default:
				return bad()
			}
		case "video_url":
			if role != "" && role != "reference_video" {
				return bad()
			}
			counts["video"]++
			reference = true
		case "audio_url":
			return bad()
		}
	}
	if !text || first > 1 || last > 1 || counts["image"] > 9 || counts["video"] > 3 || frame && reference {
		return bad()
	}
	ratio, ok := body["ratio"].(string)
	if !ok || ratio != "adaptive" && ratio != "21:9" && ratio != "16:9" && ratio != "4:3" && ratio != "1:1" && ratio != "3:4" && ratio != "9:16" || ratio == "adaptive" && counts["image"]+counts["video"] == 0 {
		return bad()
	}
	facts := map[string]any{"seconds": duration, "resolution": resolution, "long_video": duration > 15, "input_images": float64(counts["image"]), "input_video_seconds": float64(0)}
	if counts["video"] > 0 {
		facts["input_video_seconds"] = float64(15)
	}
	params := maps.Clone(body)
	delete(params, "content")
	delete(params, "resolution")
	delete(params, "duration")
	for _, value := range params {
		switch value.(type) {
		case string, bool, float64:
		default:
			return bad()
		}
	}
	return params, facts, counts, nil
}

func supplierTaskMaterialsAllowed(policy *billingexpr.SupplierTaskUsageLiability, counts map[string]int) bool {
	if policy == nil {
		return false
	}
	for kind, count := range counts {
		if count == 0 {
			continue
		}
		found := false
		for _, allowed := range policy.AllowedMaterials {
			found = found || allowed == kind
		}
		if !found {
			return false
		}
	}
	return true
}

// Joint affine form in the two continuous H3 dimensions. Discrete resolution,
// long flag and image count are substituted exhaustively. Error bounds cover
// every floating operation, not just a sampled set of completion quantities.
type supplierTaskAffine struct {
	c, seconds, input, error *big.Rat
	integer                  bool
}

func supplierTaskZero() supplierTaskAffine {
	return supplierTaskAffine{c: new(big.Rat), seconds: new(big.Rat), input: new(big.Rat), error: new(big.Rat)}
}

func supplierTaskConstant(value *big.Rat, integer bool) supplierTaskAffine {
	f := supplierTaskZero()
	f.c.Set(value)
	f.integer = integer
	return f
}

func supplierTaskBounds(f supplierTaskAffine, bounds map[string]billingexpr.SupplierLiabilityBound) (*big.Rat, *big.Rat) {
	lo, hi := new(big.Rat).Set(f.c), new(big.Rat).Set(f.c)
	for key, coefficient := range map[string]*big.Rat{"seconds": f.seconds, "input_video_seconds": f.input} {
		a, _ := new(big.Rat).SetString(bounds[key].Min)
		b, _ := new(big.Rat).SetString(bounds[key].Max)
		if coefficient.Sign() < 0 {
			a, b = b, a
		}
		lo.Add(lo, new(big.Rat).Mul(coefficient, a))
		hi.Add(hi, new(big.Rat).Mul(coefficient, b))
	}
	return lo, hi
}

func supplierTaskMagnitude(f supplierTaskAffine, bounds map[string]billingexpr.SupplierLiabilityBound) *big.Rat {
	lo, hi := supplierTaskBounds(f, bounds)
	lo.Abs(lo)
	hi.Abs(hi)
	if lo.Cmp(hi) > 0 {
		return lo
	}
	return hi
}

// One ulp at an upward-rounded magnitude bounds binary64 round-to-nearest
// error, including subnormals. Non-finite intermediate arithmetic is never
// legitimised by later cancellation or a small final result.
func supplierTaskRound(f *supplierTaskAffine, bounds map[string]billingexpr.SupplierLiabilityBound) bool {
	magnitude := new(big.Rat).Add(supplierTaskMagnitude(*f, bounds), f.error)
	value, _ := magnitude.Float64()
	value = math.Nextafter(value, math.Inf(1))
	ulp := math.Nextafter(value, math.Inf(1)) - value
	if math.IsNaN(value) || math.IsInf(value, 0) || math.IsNaN(ulp) || math.IsInf(ulp, 0) || ulp <= 0 {
		return false
	}
	f.error.Add(f.error, new(big.Rat).SetFloat64(ulp))
	return true
}

func supplierTaskBinary(operator string, left, right supplierTaskAffine, bounds map[string]billingexpr.SupplierLiabilityBound) (supplierTaskAffine, bool) {
	f := supplierTaskZero()
	if left.integer && right.integer {
		switch operator {
		case "+":
			f.c.Add(left.c, right.c)
		case "-":
			f.c.Sub(left.c, right.c)
		case "*":
			f.c.Mul(left.c, right.c)
		default:
			return f, false // integer division semantics are outside this proof
		}
		value, _ := f.c.Float64()
		f.integer = f.c.IsInt() && f.c.Num().IsInt64() && !math.IsInf(value, 0) && new(big.Rat).SetFloat64(value).Cmp(f.c) == 0
		return f, f.integer
	}
	switch operator {
	case "+", "-":
		factor := big.NewRat(1, 1)
		if operator == "-" {
			factor.Neg(factor)
		}
		f.c.Add(left.c, new(big.Rat).Mul(right.c, factor))
		f.seconds.Add(left.seconds, new(big.Rat).Mul(right.seconds, factor))
		f.input.Add(left.input, new(big.Rat).Mul(right.input, factor))
		f.error.Add(left.error, right.error)
	case "*", "/":
		if right.seconds.Sign() != 0 || right.input.Sign() != 0 {
			if operator != "*" || left.seconds.Sign() != 0 || left.input.Sign() != 0 {
				return f, false
			}
			left, right = right, left
		}
		factor := new(big.Rat).Set(right.c)
		if operator == "/" {
			if right.c.Sign() <= 0 || right.c.Cmp(right.error) <= 0 {
				return f, false
			}
			factor.Inv(factor)
		}
		f.c.Mul(left.c, factor)
		f.seconds.Mul(left.seconds, factor)
		f.input.Mul(left.input, factor)
		if operator == "*" {
			f.error.Mul(new(big.Rat).Abs(right.c), left.error)
			f.error.Add(f.error, new(big.Rat).Mul(supplierTaskMagnitude(left, bounds), right.error))
			f.error.Add(f.error, new(big.Rat).Mul(left.error, right.error))
		} else {
			f.error.Add(left.error, new(big.Rat).Mul(supplierTaskMagnitude(f, bounds), right.error))
			f.error.Quo(f.error, new(big.Rat).Sub(right.c, right.error))
		}
	default:
		return f, false
	}
	return f, supplierTaskRound(&f, bounds)
}

func supplierTaskDiscrete(node ast.Node, facts map[string]any) (any, bool) {
	switch n := node.(type) {
	case *ast.StringNode:
		return n.Value, true
	case *ast.BoolNode:
		return n.Value, true
	case *ast.IntegerNode:
		return float64(n.Value), n.Value >= -9007199254740991 && n.Value <= 9007199254740991
	case *ast.FloatNode:
		return n.Value, !math.IsNaN(n.Value) && !math.IsInf(n.Value, 0)
	case *ast.CallNode:
		if name, ok := n.Callee.(*ast.IdentifierNode); ok && name.Value == "u" && len(n.Arguments) == 1 {
			if key, ok := n.Arguments[0].(*ast.StringNode); ok && (key.Value == "resolution" || key.Value == "long_video" || key.Value == "input_images") {
				value, found := facts[key.Value]
				return value, found
			}
		}
	case *ast.BinaryNode:
		left, ok := supplierTaskDiscrete(n.Left, facts)
		if !ok {
			return nil, false
		}
		right, ok := supplierTaskDiscrete(n.Right, facts)
		if !ok {
			return nil, false
		}
		switch n.Operator {
		case "==", "!=":
			equal := supplierLiabilityEqual(left, right)
			return equal == (n.Operator == "=="), true
		case "&&", "and", "||", "or":
			a, first := left.(bool)
			b, second := right.(bool)
			if first && second {
				if n.Operator == "&&" || n.Operator == "and" {
					return a && b, true
				}
				return a || b, true
			}
		}
	}
	return nil, false
}

func supplierTaskAffineNode(node ast.Node, facts map[string]any, bounds map[string]billingexpr.SupplierLiabilityBound, depth int) (supplierTaskAffine, bool) {
	f := supplierTaskZero()
	if depth > 64 {
		return f, false
	}
	child := func(n ast.Node) (supplierTaskAffine, bool) { return supplierTaskAffineNode(n, facts, bounds, depth+1) }
	switch n := node.(type) {
	case *ast.IntegerNode:
		value := big.NewRat(int64(n.Value), 1)
		if new(big.Rat).SetFloat64(float64(n.Value)).Cmp(value) != 0 {
			return f, false
		}
		return supplierTaskConstant(value, true), true
	case *ast.FloatNode:
		if math.IsNaN(n.Value) || math.IsInf(n.Value, 0) {
			return f, false
		}
		return supplierTaskConstant(new(big.Rat).SetFloat64(n.Value), false), true
	case *ast.ConditionalNode:
		value, valid := supplierTaskDiscrete(n.Cond, facts)
		selected, boolean := value.(bool)
		if !valid || !boolean {
			return f, false
		}
		if selected {
			return child(n.Exp1)
		}
		return child(n.Exp2)
	case *ast.BinaryNode:
		left, ok := child(n.Left)
		if !ok {
			return f, false
		}
		right, ok := child(n.Right)
		if !ok {
			return f, false
		}
		return supplierTaskBinary(n.Operator, left, right, bounds)
	case *ast.BuiltinNode:
		if n.Name == "max" && len(n.Arguments) == 2 {
			return supplierTaskMaximum(n.Arguments, facts, bounds, depth)
		}
	case *ast.CallNode:
		name, ok := n.Callee.(*ast.IdentifierNode)
		if !ok {
			return f, false
		}
		if name.Value == "tier" && len(n.Arguments) == 2 {
			if _, ok := n.Arguments[0].(*ast.StringNode); !ok {
				return f, false
			}
			f, ok = child(n.Arguments[1])
			f.integer = false
			return f, ok && supplierTaskRound(&f, bounds)
		}
		if name.Value == "max" && len(n.Arguments) == 2 {
			return supplierTaskMaximum(n.Arguments, facts, bounds, depth)
		}
		if name.Value == "u" && len(n.Arguments) == 1 {
			key, ok := n.Arguments[0].(*ast.StringNode)
			if !ok {
				return f, false
			}
			switch key.Value {
			case "seconds":
				f.seconds.SetInt64(1)
				return f, true
			case "input_video_seconds":
				f.input.SetInt64(1)
				return f, true
			case "input_images":
				value, ok := facts[key.Value].(float64)
				if ok && value >= 0 && value <= 9 && math.Trunc(value) == value {
					f.c.SetFloat64(value)
					return f, true
				}
			}
		}
	}
	return f, false
}

func supplierTaskMaximum(nodes []ast.Node, facts map[string]any, bounds map[string]billingexpr.SupplierLiabilityBound, depth int) (supplierTaskAffine, bool) {
	left, first := supplierTaskAffineNode(nodes[0], facts, bounds, depth+1)
	right, second := supplierTaskAffineNode(nodes[1], facts, bounds, depth+1)
	if !first || !second || left.seconds.Sign() != 0 || left.input.Sign() != 0 || right.seconds.Sign() != 0 || right.input.Sign() != 0 {
		return supplierTaskZero(), false // a continuous max needs a separate piecewise proof
	}
	f := left
	if right.c.Cmp(left.c) > 0 {
		f = right
	}
	f.error = new(big.Rat).Set(left.error)
	if right.error.Cmp(f.error) > 0 {
		f.error.Set(right.error)
	}
	f.integer = false
	return f, supplierTaskRound(&f, bounds)
}

func supplierTaskComponentCost(v billingexpr.SupplierTaskUsageVariant, images int) supplierTaskAffine {
	f := supplierTaskZero()
	for _, component := range v.Components {
		amount, _ := new(big.Rat).SetString(component.Amount)
		switch component.UsageKey {
		case "seconds":
			f.seconds.Set(amount)
		case "input_video_seconds":
			f.input.Set(amount)
		case "input_images":
			free, _ := new(big.Rat).SetString(component.FreeQuantity)
			n := new(big.Rat).Sub(big.NewRat(int64(images), 1), free)
			if n.Sign() > 0 {
				f.c.Mul(n, amount)
			}
		}
	}
	return f // the current source-proved non-long profile has multiplier1
}

func supplierH3UsageMarginProven(snapshot *billingexpr.BillingSnapshot, d billingexpr.SupplierLiabilityDomain, policy *billingexpr.SupplierLiabilityPolicy) bool {
	if snapshot == nil || policy == nil || snapshot.UsageFacts == nil || snapshot.ExprVersion != 1 || !snapshot.TaskUsageBilling || snapshot.GroupRatio <= 0 || math.IsNaN(snapshot.GroupRatio) || math.IsInf(snapshot.GroupRatio, 0) || snapshot.QuotaPerUnit <= 0 || math.IsNaN(snapshot.QuotaPerUnit) || math.IsInf(snapshot.QuotaPerUnit, 0) || billingexpr.ValidateSupplierTaskUsageDomain(d) != nil || len(snapshot.ExprString) > 16384 || snapshot.ExprHash != billingexpr.ExprHashString(snapshot.ExprString) || d.RetailExpressionSHA256 != snapshot.ExprHash {
		return false
	}
	qpu, e1 := billingexpr.SupplierLiabilityDecimal(policy.QuotaPerUSD, true)
	fx, e2 := billingexpr.SupplierLiabilityDecimal(policy.CNYPerUSD, true)
	if e1 != nil || e2 != nil || !qpu.Equal(decimal.NewFromFloat(snapshot.QuotaPerUnit)) {
		return false
	}
	costScale, _ := new(big.Rat).SetString(qpu.String())
	switch d.Currency {
	case "CNY":
		rate, _ := new(big.Rat).SetString(fx.String())
		costScale.Quo(costScale, rate)
	case "USD":
	case "CREDIT":
		per, err := billingexpr.SupplierLiabilityDecimal(d.PerUSD, true)
		if err != nil {
			return false
		}
		rate, _ := new(big.Rat).SetString(per.String())
		costScale.Quo(costScale, rate)
	default:
		return false
	}
	_, expression := billingexpr.ParseExprVersion(snapshot.ExprString)
	tree, err := parser.Parse(expression)
	if err != nil {
		return false
	}
	counter := &supplierTokenNodeCounter{}
	ast.Walk(&tree.Node, counter)
	if counter.count > 1024 {
		return false
	}
	for _, variant := range d.TaskUsage.Variants {
		for images := 0; images <= 9; images++ {
			facts := maps.Clone(snapshot.UsageFacts)
			maps.Copy(facts, variant.UsageExact)
			facts["input_images"] = float64(images)
			retail, ok := supplierTaskAffineNode(tree.Node, facts, variant.UsageBounds, 0)
			if !ok {
				return false
			}
			retail, ok = supplierTaskBinary("*", retail, supplierTaskConstant(new(big.Rat).SetFloat64(snapshot.QuotaPerUnit), false), variant.UsageBounds)
			if !ok {
				return false
			}
			retail, ok = supplierTaskBinary("*", retail, supplierTaskConstant(new(big.Rat).SetFloat64(snapshot.GroupRatio), false), variant.UsageBounds)
			if !ok {
				return false
			}
			cost := supplierTaskComponentCost(variant, images)
			cost.c.Mul(cost.c, costScale)
			cost.seconds.Mul(cost.seconds, costScale)
			cost.input.Mul(cost.input, costScale)
			difference := supplierTaskZero()
			difference.c.Sub(retail.c, cost.c)
			difference.seconds.Sub(retail.seconds, cost.seconds)
			difference.input.Sub(retail.input, cost.input)
			minimum, _ := supplierTaskBounds(difference, variant.UsageBounds)
			_, maximum := supplierTaskBounds(retail, variant.UsageBounds)
			uncertainty := new(big.Rat).Add(retail.error, big.NewRat(1, 2))
			if minimum.Cmp(uncertainty) <= 0 || new(big.Rat).Add(maximum, uncertainty).Cmp(big.NewRat(int64(common.MaxQuota), 1)) > 0 {
				return false
			}
			// These are type/engine parity checks. The joint affine lower bound
			// above, not finite sampling, proves the continuous interior.
			for _, seconds := range []string{variant.UsageBounds["seconds"].Min, variant.UsageBounds["seconds"].Max} {
				for _, input := range []string{variant.UsageBounds["input_video_seconds"].Min, variant.UsageBounds["input_video_seconds"].Max} {
					s, _ := new(big.Rat).SetString(seconds)
					v, _ := new(big.Rat).SetString(input)
					facts["seconds"], _ = s.Float64()
					facts["input_video_seconds"], _ = v.Float64()
					actual, err := billingexpr.ComputeTieredQuotaWithRequest(snapshot, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: facts})
					liability := new(big.Rat).Add(cost.c, new(big.Rat).Mul(cost.seconds, s))
					liability.Add(liability, new(big.Rat).Mul(cost.input, v))
					if err != nil || actual.Clamp != nil || actual.ActualQuotaAfterGroup <= 0 || big.NewRat(int64(actual.ActualQuotaAfterGroup), 1).Cmp(liability) <= 0 {
						return false
					}
				}
			}
		}
	}
	return true
}

func supplierLiabilityNonbillable(info *relaycommon.RelayInfo) bool {
	return info != nil && (info.PriceData.FreeModel || info.PriceData.GroupRatioInfo.GroupRatio == 0)
}

// AssertTaskSupplierLiability runs under the existing configuration lock before
// the task's first funding. Accepted-task retrieval never calls this function.
func AssertTaskSupplierLiability(c *gin.Context, info *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest, usage map[string]any) error {
	if info == nil {
		return nil
	}
	if info.SupplierLiabilityPolicy == nil {
		if info.SupplierLiabilityFundingRequired {
			return ErrSupplierLiabilityUnavailable
		}
		return nil
	}
	if _, native := c.Get(mediaGenerationPrivateContextKey); native {
		return ValidateMediaGenerationQuotedPrice(c, info)
	}
	if _, err := MatchSupplierLiabilityRoute(info, e); err != nil || info.TextCostProviderAttempted || !supplierLiabilityBearer(e, info.ApiKey) {
		return ErrSupplierLiabilityUnavailable
	}
	if supplierLiabilityNonbillable(info) {
		return supplierLiabilityFreeAdmission(info)
	}
	info.SupplierLiabilityFundingRequired = true
	return assertSupplierMediaLiability(info, e, usage, "task_fixed", true)
}

func supplierLiabilityFreeAdmission(info *relaycommon.RelayInfo) error {
	if supplierLiabilityPolicyCurrent(info) != nil || info.SupplierLiabilityProviderAttempted || info.TextCostProviderAttempted || info.Billing != nil || info.FundingRequestId != "" || info.FinalPreConsumedQuota != 0 || info.PriceData.Quota != 0 || info.PriceData.QuotaToPreConsume != 0 {
		return ErrSupplierLiabilityUnavailable
	}
	group := ratio_setting.GetGroupRatio(info.UsingGroup)
	if override, ok := ratio_setting.GetGroupGroupRatio(info.UserGroup, info.UsingGroup); ok {
		group = override
	}
	if group != info.PriceData.GroupRatioInfo.GroupRatio || math.IsNaN(group) || math.IsInf(group, 0) || group < 0 || info.TieredBillingSnapshot != nil && info.TieredBillingSnapshot.EstimatedQuotaAfterGroup != 0 {
		return ErrSupplierLiabilityUnavailable
	}
	return nil
}

func assertSupplierMediaLiability(info *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest, usage map[string]any, kind string, task bool) error {
	route, err := MatchSupplierLiabilityRoute(info, e)
	if err != nil || e.BodyType != "json" || fmt.Sprintf("%x", sha256.Sum256(e.Body)) != e.BodySHA256 || !supplierLiabilityBearer(e, info.ApiKey) {
		return ErrSupplierLiabilityUnavailable
	}
	h3 := task && supplierLiabilityH3Source(info, e)
	toapis := task && supplierLiabilityToAPIsSource(info, e)
	var params, submitted map[string]any
	var materialCounts map[string]int
	if h3 {
		params, submitted, materialCounts, err = supplierLiabilityH3Params(info, e)
		if !supplierLiabilityEqual(submitted, usage) {
			return ErrSupplierLiabilityUnavailable
		}
		kind = "task_usage"
	} else {
		params, err = supplierLiabilityPreparedMediaParams(info, e, task)
	}
	if task {
		var body map[string]any
		if common.Unmarshal(e.Body, &body) != nil {
			return ErrSupplierLiabilityUnavailable
		}
		if value, present := body["client_request_id"]; present && (info.PublicTaskID == "" || value != info.PublicTaskID) {
			return ErrSupplierLiabilityUnavailable
		}
	}
	snap := info.TieredBillingSnapshot
	if err != nil || snap == nil || snap.BillingMode != "tiered_expr" || snap.ExprHash != billingexpr.ExprHashString(snap.ExprString) || task && !snap.TaskUsageBilling {
		return ErrSupplierLiabilityUnavailable
	}
	group := ratio_setting.GetGroupRatio(info.UsingGroup)
	if override, ok := ratio_setting.GetGroupGroupRatio(info.UserGroup, info.UsingGroup); ok {
		group = override
	}
	if group <= 0 || group != snap.GroupRatio || group != info.PriceData.GroupRatioInfo.GroupRatio || snap.QuotaPerUnit != common.QuotaPerUnit {
		return ErrSupplierLiabilityUnavailable
	}
	var matched *billingexpr.SupplierLiabilityDomain
	for i := range info.SupplierLiabilityPolicy.Domains {
		d := &info.SupplierLiabilityPolicy.Domains[i]
		if d.RouteID != route.ID || d.Kind != kind || d.RetailExpressionSHA256 != snap.ExprHash || !supplierLiabilityDomainMatches(*d, params, usage) {
			continue
		}
		if h3 {
			if !supplierTaskMaterialsAllowed(d.TaskUsage, materialCounts) || !supplierH3UsageMarginProven(snap, *d, info.SupplierLiabilityPolicy) {
				continue
			}
		} else if toapis {
			if !supplierToAPIsCompletionFloor(snap, *d) {
				continue
			}
		} else {
			retained := d.SettlementUsagePolicy == "retained_exact" && task && supplierLiabilityRetainedSource(info, e) && supplierLiabilityRetainedFacts(e, *d, usage)
			if d.SettlementUsagePolicy != "retail_invariant" && !retained || !supplierLiabilityRetailInvariant(snap.ExprString, retained, usage, *d) {
				continue
			}
		}
		if matched != nil {
			return ErrSupplierLiabilityUnavailable
		}
		matched = d
	}
	if matched == nil {
		return ErrSupplierLiabilityUnavailable
	}
	quota := info.PriceData.QuotaToPreConsume
	if task {
		quota = info.PriceData.Quota
	}
	if quota != snap.EstimatedQuotaAfterGroup || quota <= 0 || !h3 && AssertSupplierLiabilityQuota(quota, matched.MaximumAmount, matched.Currency, matched.PerUSD, info.SupplierLiabilityPolicy.CNYPerUSD, info.SupplierLiabilityPolicy.QuotaPerUSD) != nil {
		return ErrSupplierLiabilityUnavailable
	}
	info.SupplierLiabilitySnapshot = supplierMediaLiabilitySnapshot{TaskPrepared: task, Route: *route, DomainID: matched.ID, BodySHA256: e.BodySHA256, Quota: quota}
	return nil
}

func supplierLiabilityBearer(e *billingexpr.SupplierLiabilityPreparedRequest, key string) bool {
	found := false
	for name, values := range e.HeaderValues {
		if strings.EqualFold(name, "x-api-key") {
			return false
		}
		if strings.EqualFold(name, "authorization") {
			if found || len(values) != 1 || values[0] != "Bearer "+key {
				return false
			}
			found = true
		}
	}
	return found
}

// PrepareSupplierMediaLiability is the final exact-request recheck. A task
// must already have passed the pre-funding guard and normal task funding; this
// late recheck cannot authorise the first task reservation.
func PrepareSupplierMediaLiability(c *gin.Context, req *http.Request, info *relaycommon.RelayInfo) error {
	if info == nil {
		return nil
	}
	if info.SupplierLiabilityPolicy == nil {
		if info.SupplierLiabilityFundingRequired {
			return ErrSupplierLiabilityUnavailable
		}
		return nil
	}
	if supplierLiabilityNonbillable(info) {
		return supplierLiabilityFreeAdmission(info)
	}
	if _, native := c.Get(mediaGenerationPrivateContextKey); native {
		return ValidateMediaGenerationQuotedPrice(c, info)
	}
	if req == nil || req.URL == nil || req.Host != "" && req.Host != req.URL.Host || req.GetBody == nil || len(req.Header.Values("Authorization")) != 1 || req.Header.Get("Authorization") != "Bearer "+info.ApiKey || len(req.Header.Values("X-Api-Key")) != 0 {
		return ErrSupplierLiabilityUnavailable
	}
	body, err := req.GetBody()
	if err != nil {
		return ErrSupplierLiabilityUnavailable
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return ErrSupplierLiabilityUnavailable
	}
	headers := make(map[string]string, len(req.Header))
	for key := range req.Header {
		headers[key] = req.Header.Get(key)
	}
	e := &billingexpr.SupplierLiabilityPreparedRequest{Method: req.Method, URL: req.URL.String(), Protocol: "openai_image", BodyType: "json", Body: data, BodySHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Headers: headers, HeaderValues: req.Header.Clone()}
	if prior, ok := info.SupplierLiabilitySnapshot.(supplierMediaLiabilitySnapshot); ok && prior.TaskPrepared {
		if info.Billing == nil || e.BodySHA256 != prior.BodySHA256 || supplierLiabilityPolicyCurrent(info) != nil || info.SupplierLiabilityProviderAttempted {
			return ErrSupplierLiabilityUnavailable
		}
		e.Protocol, e.PluginKey, e.PluginVersion, e.PluginSourceSHA256 = prior.Route.Protocol, prior.Route.PluginKey, prior.Route.PluginVersion, prior.Route.PluginSourceSHA256
		_, err := MatchSupplierLiabilityRoute(info, e)
		return err
	}
	if info.TaskRelayInfo != nil {
		return ErrSupplierLiabilityUnavailable
	}
	return assertSupplierMediaLiability(info, e, nil, "image_fixed", false)
}
