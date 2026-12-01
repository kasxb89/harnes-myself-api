package service

import (
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"
	"github.com/gin-gonic/gin"
)

// This requirement belongs to the whole request, not the current route. Once a
// paid request opts in, fallback cannot discard the policy before funding.
func DeferSupplierLiabilityFunding(info *relaycommon.RelayInfo) bool {
	if info == nil {
		return false
	}
	if info.SupplierLiabilityPolicy != nil && info.SupplierLiabilityPolicy.Policy != "disabled" {
		info.SupplierLiabilityFundingRequired = true
	}
	return info.SupplierLiabilityFundingRequired
}

// PrepareSupplierLiabilityFunding runs after final transport/body overrides and
// before the pinger, first reserve, or provider IO. The normal billing expression
// remains the sole charge; this function never constructs a replacement price.
func PrepareSupplierLiabilityFunding(c *gin.Context, req *http.Request, info *relaycommon.RelayInfo) error {
	if !DeferSupplierLiabilityFunding(info) {
		return nil
	}
	if info.SupplierLiabilityPolicy == nil || info.TextCostPolicy != nil || info.SupplierLiabilityProviderAttempted || info.TextCostProviderAttempted {
		return reviewedTextCostError()
	}
	request := any(info.Request)
	var usage []map[string]any
	if info.TaskRelayInfo != nil || info.RelayFormat == types.RelayFormatTask || SupplierLiabilityTaskPrepared(info) {
		var present bool
		request, present = c.Get("task_request")
		if !present || request == nil {
			return reviewedTextCostError()
		}
		if info.TieredBillingSnapshot != nil {
			usage = append(usage, info.TieredBillingSnapshot.UsageFacts)
		}
	}
	release, err := LockModelConfiguration(c, info.OriginModelName, request, usage...)
	if err != nil {
		return err
	}
	defer release()
	if supplierLiabilityPolicyCurrent(info) != nil {
		return reviewedTextCostError()
	}
	group := info.PriceData.GroupRatioInfo.GroupRatio
	current := ratio_setting.GetGroupRatio(info.UsingGroup)
	if special, ok := ratio_setting.GetGroupGroupRatio(info.UserGroup, info.UsingGroup); ok {
		current = special
	}
	if group != current || math.IsNaN(group) || math.IsInf(group, 0) || group < 0 {
		return reviewedTextCostError()
	}
	if group == 0 {
		// An explicitly nonbillable offer does not acquire a one-quota charge.
		if info.Billing != nil {
			return reviewedTextCostError()
		}
		info.PriceData.FreeModel = true
		c.Set("model_configuration_billing_started", true)
		return nil
	}
	if info.TaskRelayInfo != nil || info.RelayFormat == types.RelayFormatTask || SupplierLiabilityTaskPrepared(info) {
		if err := PrepareSupplierMediaLiability(c, req, info); err != nil {
			return reviewedTextCostError()
		}
		return nil // original task flow alone owns its first and later reservations
	}
	hasTokenDomain := false
	for _, domain := range info.SupplierLiabilityPolicy.Domains {
		if domain.Kind == "token_affine" {
			hasTokenDomain = true
		}
	}
	if !hasTokenDomain || info.RelayFormat == types.RelayFormatOpenAIImage {
		if err := PrepareSupplierMediaLiability(c, req, info); err != nil {
			return reviewedTextCostError()
		}
	} else if err := PrepareSupplierTextLiability(c, req, info); err != nil {
		return err
	}
	if info.SupplierLiabilitySnapshot == nil {
		return reviewedTextCostError()
	}
	info.PriceData.FreeModel = false
	quota := info.PriceData.QuotaToPreConsume
	if info.TieredBillingSnapshot != nil {
		quota = info.TieredBillingSnapshot.EstimatedQuotaAfterGroup
	}
	if info.Billing == nil {
		if err := PreConsumeBilling(c, quota, info); err != nil {
			return err
		}
	} else if err := info.Billing.Reserve(quota); err != nil {
		return types.NewError(err, types.ErrorCodeUpdateDataError, types.ErrOptionWithSkipRetry())
	}
	info.FinalPreConsumedQuota = info.Billing.GetPreConsumedQuota()
	c.Set("model_configuration_billing_started", true)
	return nil
}

// A token snapshot is prospective domain evidence, not an upstream invoice or
// a new accepted-task contract. No prompt, credential, or body is persisted.
type supplierTextLiabilitySnapshot struct {
	DomainID       string
	BodySHA256     string
	ModelVersion   string
	GroupRatio     float64
	BillingTime    int64
	EvidenceSHA256 string
	Proof          string
	CounterCost    *supplierTokenCounterSnapshot `json:",omitempty"`
}

// PrepareSupplierTextLiability admits only the reviewed token domain of the
// actual request. Reporting CostRules are deliberately never consulted.
func PrepareSupplierTextLiability(c *gin.Context, req *http.Request, info *relaycommon.RelayInfo) error {
	if info == nil || info.SupplierLiabilityPolicy == nil {
		return reviewedTextCostError()
	}
	info.SupplierLiabilitySnapshot = nil
	p, b := info.SupplierLiabilityPolicy, info.TieredBillingSnapshot
	now := time.Now().Unix()
	if billingexpr.ValidateSupplierLiabilityPolicy(p) != nil || p.Policy != "reviewed_domains" || now < p.EffectiveFrom || now >= p.EffectiveUntil || b == nil || b.BillingMode != "tiered_expr" || b.ExprVersion != 1 ||
		supplierLiabilityPolicyCurrent(info) != nil || b.QuotaPerUnit != common.QuotaPerUnit || b.GroupRatio != info.PriceData.GroupRatioInfo.GroupRatio ||
		req == nil || req.URL == nil || req.GetBody == nil {
		return reviewedTextCostError()
	}
	reader, err := req.GetBody()
	if err != nil {
		return reviewedTextCostError()
	}
	body, err := io.ReadAll(io.LimitReader(reader, (50<<20)+1))
	reader.Close()
	if err != nil || len(body) > 50<<20 {
		return reviewedTextCostError()
	}
	protocol := supplierTokenProtocol(req.URL.Path)
	var object map[string]any
	if common.Unmarshal(body, &object) != nil {
		return reviewedTextCostError()
	}
	usageProtocol := protocol
	if req.URL.Path == "/api/v1/model-runtime/invoke" {
		var valid bool
		object, valid = supplierYCTextEnvelope(info, object)
		if !valid {
			return reviewedTextCostError()
		}
		protocol, usageProtocol = "ycapi_fixed_lane", "openai"
	} else if object["model"] != info.UpstreamModelName {
		return reviewedTextCostError()
	}
	prepared := &billingexpr.SupplierLiabilityPreparedRequest{Method: req.Method, URL: req.URL.String(), Protocol: protocol, BodyType: "application/json", BodySHA256: fmt.Sprintf("%x", sha256.Sum256(body)), Body: body, Headers: map[string]string{}, HeaderValues: req.Header.Clone()}
	for key := range req.Header {
		prepared.Headers[key] = req.Header.Get(key)
	}
	if req.Host != "" && req.Host != req.URL.Host {
		return reviewedTextCostError()
	}
	bearer := req.Header.Values("Authorization")
	nativeKey := req.Header.Values("X-Api-Key")
	if !(len(bearer) == 1 && bearer[0] == "Bearer "+info.ApiKey && len(nativeKey) == 0) && !(protocol == "anthropic" && len(bearer) == 0 && len(nativeKey) == 1 && nativeKey[0] == info.ApiKey) {
		return reviewedTextCostError()
	}
	route, err := MatchSupplierLiabilityRoute(info, prepared)
	if err != nil {
		return reviewedTextCostError()
	}
	var matched *billingexpr.SupplierLiabilityDomain
	for i := range p.Domains {
		d := &p.Domains[i]
		if d.RouteID != route.ID || d.Kind != "token_affine" || d.Token == nil || len(d.UsageExact) != 0 || len(d.UsageBounds) != 0 || !supplierTokenParamsMatch(object, d.ParamsExact) || !supplierTokenRootFields(object, d.ParamsExact) {
			continue
		}
		if !supplierOrdinaryTokenBody(object, usageProtocol, d.Token) || !supplierTokenCapacityBound(c, info, object, usageProtocol, d.Token) {
			continue
		}
		if d.Token.CounterRecipe != "" && protocol != "openai" && protocol != "responses" {
			continue
		}
		if matched != nil {
			return reviewedTextCostError()
		}
		matched = d
	}
	if matched == nil || matched.RetailExpressionSHA256 != b.ExprHash || billingexpr.ExprHashString(b.ExprString) != b.ExprHash || !supplierTokenMarginProven(b.ExprString, b.GroupRatio, matched, p) {
		return reviewedTextCostError()
	}
	snapshot := &supplierTextLiabilitySnapshot{DomainID: matched.ID, BodySHA256: prepared.BodySHA256, ModelVersion: CapturedModelConfigurationVersion(c), GroupRatio: b.GroupRatio, BillingTime: b.BillingTime, EvidenceSHA256: p.EvidenceSHA256, Proof: "reviewed_token_upper_bound_expression_only"}
	if matched.Token.CounterRecipe != "" {
		snapshot.CounterCost = &supplierTokenCounterSnapshot{Token: *matched.Token, Currency: matched.Currency, PerUSD: matched.PerUSD, CNYPerUSD: p.CNYPerUSD, QuotaPerUSD: p.QuotaPerUSD, RetailExpressionSHA256: b.ExprHash}
	}
	info.SupplierLiabilitySnapshot = snapshot
	return nil
}

// The existing YC adaptor has already built this fixed-lane envelope. Inspect
// an owned token view, without rebuilding or changing the actual request. The
// three envelope price coordinates remain mandatory exact policy selectors.
func supplierYCTextEnvelope(info *relaycommon.RelayInfo, body map[string]any) (map[string]any, bool) {
	if info == nil || info.ChannelMeta == nil || len(body) != 6 {
		return nil, false
	}
	entry, ok := YCAPITextModel(info)
	if !ok || entry.Kind != "text" || len(entry.Prices) != 2 || entry.Prices[0].LaneID == "" || entry.Prices[0].LaneID != entry.Prices[1].LaneID || info.UpstreamModelName != entry.ID && info.UpstreamModelName != entry.UpstreamID {
		return nil, false
	}
	for _, key := range []string{"model_id", "modality", "lane_id", "messages", "stream", "params"} {
		if _, present := body[key]; !present {
			return nil, false
		}
	}
	if body["model_id"] != entry.UpstreamID || body["modality"] != "chat" || body["lane_id"] != entry.Prices[0].LaneID {
		return nil, false
	}
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) == 0 {
		return nil, false
	}
	if _, ok := body["stream"].(bool); !ok {
		return nil, false
	}
	params, ok := body["params"].(map[string]any)
	if !ok || params["max_tokens"] == nil {
		return nil, false
	}
	for _, key := range []string{"model", "model_id", "modality", "lane_id", "messages", "stream", "params", "parameters", "operation", "attachments", "lane_ids", "pinned_lane_id", "pinned_lane_ids", "extra_body"} {
		if _, present := params[key]; present {
			return nil, false
		}
	}
	// These nested YC controls have no reviewed ordinary-token accounting
	// contract here. Do not inherit the standard OpenAI metadata allowlist or
	// interpret an opaque vendor extension as a free default.
	for _, key := range []string{"metadata", "store", "audio", "modalities", "video", "web_search_options"} {
		if _, present := params[key]; present {
			return nil, false
		}
	}
	view := maps.Clone(params)
	view["model"], view["messages"], view["stream"] = info.UpstreamModelName, messages, body["stream"]
	for _, key := range []string{"model_id", "modality", "lane_id"} {
		view[key] = body[key]
	}
	return view, true
}

func supplierTokenProtocol(path string) string {
	switch {
	case strings.HasSuffix(path, "/embeddings"):
		return "embedding"
	case strings.HasSuffix(path, "/chat/completions"):
		return "openai"
	case strings.HasSuffix(path, "/messages"):
		return "anthropic"
	case strings.HasSuffix(path, "/responses"):
		return "responses"
	case strings.HasSuffix(path, "/completions"):
		return "fim"
	}
	return ""
}

func supplierTokenParamsMatch(body, exact map[string]any) bool {
	for key, expected := range exact {
		value, ok := body[key]
		if !ok {
			return false
		}
		left, e1 := common.Marshal(value)
		right, e2 := common.Marshal(expected)
		if e1 != nil || e2 != nil || string(left) != string(right) {
			return false
		}
	}
	return true
}

func supplierTokenRootFields(body, exact map[string]any) bool {
	// Controls that can select a different supplier tariff are never treated as
	// harmless defaults. They require their own exact reviewed domain selector.
	known := map[string]bool{}
	for _, key := range strings.Fields("model messages input instructions prompt suffix system stream stream_options max_tokens max_completion_tokens max_output_tokens temperature top_p top_k n stop stop_sequences presence_penalty frequency_penalty logit_bias logprobs top_logprobs seed user response_format tools tool_choice parallel_tool_calls functions function_call reasoning reasoning_effort thinking enable_thinking return_reasoning include_reasoning metadata store encoding_format dimensions") {
		known[key] = true
	}
	for key, value := range body {
		if known[key] {
			continue
		}
		if _, present := exact[key]; !present {
			return false
		}
		switch value.(type) {
		case string, bool, float64:
		default:
			return false
		}
	}
	return true
}

func supplierTokenCacheControl(value any, mode string) bool {
	if value == nil {
		return true
	}
	if mode != "write" && mode != "write_ttl" {
		return false
	}
	object, ok := value.(map[string]any)
	if !ok || object["type"] != "ephemeral" {
		return false
	}
	for key := range object {
		if key != "type" && key != "ttl" {
			return false
		}
	}
	ttl, exists := object["ttl"]
	if !exists {
		return true
	}
	return ttl == "5m" || ttl == "1h" && mode == "write_ttl"
}

func supplierOrdinaryTokenBody(body map[string]any, protocol string, token *billingexpr.SupplierTokenLiability) bool {
	if token == nil || token.RateScope != "maximum_reviewed_domain" {
		return false
	}
	if token.InputSemantic == "openai_includes_cache" && (token.CacheMode == "write" || token.CacheMode == "write_ttl") && (token.CounterRecipe == "" || !billingexpr.ValidSupplierTokenCounterRecipe(token) || protocol != "openai" && protocol != "responses") {
		return false
	}
	for _, name := range []string{"audio", "modalities", "video", "web_search_options"} {
		if body[name] != nil {
			return false
		}
	}
	for _, name := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		if value, ok := body[name]; ok {
			f, ok := value.(float64)
			if !ok || f < 1 || f > float64(token.MaximumTokens) || math.Trunc(f) != f {
				return false
			}
		}
	}
	if protocol == "embedding" {
		output, known := supplierRat(token.OutputAmount)
		if token.CacheMode != "none" || token.InputSemantic != "openai_includes_cache" || !known || output.Sign() != 0 {
			return false
		}
		switch input := body["input"].(type) {
		case string:
			return input != ""
		case []any:
			if len(input) == 0 {
				return false
			}
			for _, item := range input {
				if _, ok := item.(string); !ok {
					return false
				}
			}
			return true
		}
		return false
	}
	if protocol == "" || protocol == "anthropic" && token.InputSemantic != "anthropic_excludes_cache" || protocol != "anthropic" && token.InputSemantic != "openai_includes_cache" {
		return false
	}
	if tools, exists := body["tools"]; exists && tools != nil {
		list, ok := tools.([]any)
		if !ok {
			return false
		}
		for _, item := range list {
			tool, ok := item.(map[string]any)
			if !ok || !supplierTokenCacheControl(tool["cache_control"], token.CacheMode) {
				return false
			}
			t, _ := tool["type"].(string)
			if t != "function" && !(protocol == "anthropic" && t == "" && tool["name"] != nil && tool["input_schema"] != nil) {
				return false
			}
		}
	}
	if protocol == "fim" {
		_, ok := body["prompt"].(string)
		if suffix := body["suffix"]; suffix != nil {
			if _, valid := suffix.(string); !valid {
				return false
			}
		}
		return ok
	}
	if body["system"] != nil && !supplierTokenContent(body["system"], protocol, token.CacheMode) {
		return false
	}
	input := body["messages"]
	if protocol == "responses" {
		input = body["input"]
		if input == nil {
			input = body["instructions"]
		}
	}
	if input == nil {
		return false
	}
	return supplierTokenContent(input, protocol, token.CacheMode)
}

// These limits are independently reviewed provider capacities, not a tokenizer
// estimate. The policy must cover every supported context and time tier. A
// batch embedding request can expose one full context per submitted input.
func supplierTokenCapacityBound(c *gin.Context, info *relaycommon.RelayInfo, body map[string]any, protocol string, token *billingexpr.SupplierTokenLiability) bool {
	caps, err := ModelCapacityForGroups(info.OriginModelName, []string{info.UsingGroup})
	if err != nil || !caps.Managed {
		return false
	}
	var window, output *int
	for _, route := range caps.Routes {
		if route.ChannelID == info.ChannelId && route.RouteModel == info.OriginModelName && route.Group == info.UsingGroup {
			window, output = route.ContextWindow, route.MaxOutputTokens
			break
		}
	}
	if window == nil || *window <= 0 {
		return false
	}
	count := int64(1)
	if n, ok := body["n"].(float64); ok {
		if n < 1 || n > 128 || math.Trunc(n) != n {
			return false
		}
		count = int64(n)
	}
	if protocol == "embedding" {
		if input, ok := body["input"].([]any); ok {
			count = int64(len(input))
		}
	}
	if count < 1 || int64(*window) > token.MaximumTokens/count {
		return false
	}
	if protocol != "embedding" && (output == nil || *output <= 0 || int64(*output) > token.MaximumTokens/count) {
		return false
	}
	// Missing output limits may otherwise let a provider use a larger default.
	if protocol != "embedding" {
		found := false
		for _, key := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
			if body[key] != nil {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func supplierTokenContent(value any, protocol, cacheMode string) bool {
	switch v := value.(type) {
	case nil:
		return true // assistant tool-call messages may have nil content
	case string:
		return true
	case []any:
		for _, item := range v {
			if !supplierTokenContent(item, protocol, cacheMode) {
				return false
			}
		}
		return true
	case map[string]any:
		if !supplierTokenCacheControl(v["cache_control"], cacheMode) {
			return false
		}
		for _, name := range []string{"audio", "input_audio", "image_url", "input_image", "source", "video_url", "file", "file_id", "file_data"} {
			if v[name] != nil {
				return false
			}
		}
		t, _ := v["type"].(string)
		switch t {
		case "text", "input_text", "output_text":
			_, ok := v["text"].(string)
			return ok
		case "", "message":
			return supplierTokenContent(v["content"], protocol, cacheMode)
		case "tool_use", "function_call", "function_call_output":
			return supplierTokenFunctionValue(v, 0)
		case "tool_result":
			return supplierTokenContent(v["content"], protocol, cacheMode)
		default:
			return false
		}
	}
	return false
}

func supplierTokenFunctionValue(value any, depth int) bool {
	if depth > 64 {
		return false
	}
	switch v := value.(type) {
	case map[string]any:
		if kind, _ := v["type"].(string); kind == "image" || kind == "input_image" || kind == "input_audio" || kind == "audio" || kind == "video" || kind == "document" {
			return false
		}
		for key, item := range v {
			if key == "image_url" || key == "video_url" || key == "audio_url" || key == "file_id" || key == "file_data" {
				return false
			}
			if !supplierTokenFunctionValue(item, depth+1) {
				return false
			}
		}
	case []any:
		for _, item := range v {
			if !supplierTokenFunctionValue(item, depth+1) {
				return false
			}
		}
	}
	return true
}

var supplierTokenVars = []string{"p", "c", "cr", "cc", "cc1h"}

type supplierTokenAffine struct {
	coefficients map[string]*big.Rat
	constant     *big.Rat
	operations   int
}

func supplierNewAffine() supplierTokenAffine {
	return supplierTokenAffine{coefficients: map[string]*big.Rat{}, constant: new(big.Rat)}
}
func supplierRat(s string) (*big.Rat, bool) {
	r, ok := new(big.Rat).SetString(s)
	return r, ok && r.Sign() >= 0
}

// The proof is deliberately narrower than the expression language. Only
// nonnegative affine arithmetic is admitted; cancellation, subnormal scales,
// usage calls and unknown dimensions never become mathematical evidence.
func supplierTokenAffineNode(node ast.Node, active map[string]bool) (f supplierTokenAffine, valid bool) {
	f = supplierNewAffine()
	defer func() {
		if !valid {
			return
		}
		// Reject extreme intermediate scales before an exact algebraic proof can
		// hide floating-point overflow or underflow behind a later inverse factor.
		for _, amount := range append([]*big.Rat{f.constant}, supplierCoefficientValues(f)...) {
			if amount.Sign() == 0 {
				continue
			}
			v, _ := amount.Float64()
			if v < 1e-100 || v > 1e100 || math.IsInf(v, 0) || math.IsNaN(v) {
				valid = false
				return
			}
		}
	}()
	switch n := node.(type) {
	case *ast.IntegerNode:
		if n.Value < 0 || n.Value > 1e12 {
			return f, false
		}
		f.constant.SetInt64(int64(n.Value))
		return f, true
	case *ast.FloatNode:
		if math.IsNaN(n.Value) || math.IsInf(n.Value, 0) || n.Value < 0 || n.Value != 0 && (n.Value < 1e-12 || n.Value > 1e12) {
			return f, false
		}
		f.constant.SetFloat64(n.Value)
		return f, true
	case *ast.IdentifierNode:
		if !active[n.Value] {
			return f, false
		}
		f.coefficients[n.Value] = big.NewRat(1, 1)
		return f, true
	case *ast.CallNode:
		name, ok := n.Callee.(*ast.IdentifierNode)
		if ok && name.Value == "tier" && len(n.Arguments) == 2 {
			return supplierTokenAffineNode(n.Arguments[1], active)
		}
	case *ast.ConditionalNode:
		if supplierPositiveCondition(n.Cond, active) && supplierZeroNode(n.Exp2) {
			return supplierTokenAffineNode(n.Exp1, active)
		}
	case *ast.BinaryNode:
		left, ok := supplierTokenAffineNode(n.Left, active)
		if !ok {
			return f, false
		}
		right, ok := supplierTokenAffineNode(n.Right, active)
		if !ok {
			return f, false
		}
		if len(left.coefficients) == 0 && len(right.coefficients) == 0 {
			return f, false
		}
		f.operations = left.operations + right.operations + 1
		switch n.Operator {
		case "+":
			f.constant.Add(left.constant, right.constant)
			for _, name := range supplierTokenVars {
				value := new(big.Rat).Add(supplierCoefficient(left, name), supplierCoefficient(right, name))
				if value.Sign() != 0 {
					f.coefficients[name] = value
				}
			}
			return f, true
		case "*", "/":
			if len(right.coefficients) != 0 {
				if n.Operator != "*" || len(left.coefficients) != 0 {
					return f, false
				}
				left, right = right, left
			}
			if n.Operator == "/" && right.constant.Sign() <= 0 {
				return f, false
			}
			factor := new(big.Rat).Set(right.constant)
			if n.Operator == "/" {
				factor.Inv(factor)
			}
			f.constant.Mul(left.constant, factor)
			for name, coefficient := range left.coefficients {
				f.coefficients[name] = new(big.Rat).Mul(coefficient, factor)
			}
			return f, true
		}
	}
	return f, false
}

func supplierCoefficientValues(f supplierTokenAffine) []*big.Rat {
	values := make([]*big.Rat, 0, len(f.coefficients))
	for _, amount := range f.coefficients {
		values = append(values, amount)
	}
	return values
}

func supplierCoefficient(f supplierTokenAffine, name string) *big.Rat {
	if n := f.coefficients[name]; n != nil {
		return n
	}
	return new(big.Rat)
}

func supplierZeroNode(node ast.Node) bool {
	active := map[string]bool{}
	for _, name := range supplierTokenVars {
		active[name] = true
	}
	switch n := node.(type) {
	case *ast.BuiltinNode:
		return n.Name == "max" && len(n.Arguments) == 2 && supplierZeroNode(n.Arguments[0]) && supplierZeroNode(n.Arguments[1])
	case *ast.ConditionalNode:
		if supplierConditionFalseAtZero(n.Cond, active) {
			return supplierZeroNode(n.Exp2)
		}
		return supplierZeroNode(n.Exp1) && supplierZeroNode(n.Exp2)
	case *ast.CallNode:
		if name, yes := n.Callee.(*ast.IdentifierNode); yes {
			if name.Value == "tier" && len(n.Arguments) == 2 {
				return supplierZeroNode(n.Arguments[1])
			}
			if name.Value == "max" && len(n.Arguments) == 2 {
				return supplierZeroNode(n.Arguments[0]) && supplierZeroNode(n.Arguments[1])
			}
		}
	case *ast.BinaryNode:
		switch n.Operator {
		case "+":
			return supplierZeroNode(n.Left) && supplierZeroNode(n.Right)
		case "*":
			return supplierZeroNode(n.Left) || supplierZeroNode(n.Right)
		case "/":
			denominator, ok := supplierTokenAffineNode(n.Right, map[string]bool{})
			return ok && denominator.constant.Sign() > 0 && supplierZeroNode(n.Left)
		}
	}
	f, ok := supplierTokenAffineNode(node, active)
	return ok && f.constant.Sign() == 0
}

func supplierConditionFalseAtZero(node ast.Node, active map[string]bool) bool {
	n, ok := node.(*ast.BinaryNode)
	if !ok || n.Operator != ">" {
		return false
	}
	left, ok := supplierTokenAffineNode(n.Left, active)
	if !ok || left.constant.Sign() != 0 {
		return false
	}
	right, ok := supplierTokenAffineNode(n.Right, map[string]bool{})
	return ok && right.constant.Sign() == 0
}

func supplierPositiveCondition(node ast.Node, active map[string]bool) bool {
	n, ok := node.(*ast.BinaryNode)
	if !ok || n.Operator != ">" {
		return false
	}
	zero, ok := supplierTokenAffineNode(n.Right, map[string]bool{})
	if !ok || zero.constant.Sign() != 0 {
		return false
	}
	sum, ok := supplierTokenAffineNode(n.Left, active)
	if !ok || sum.constant.Sign() != 0 {
		return false
	}
	for name := range active {
		if supplierCoefficient(sum, name).Sign() <= 0 {
			return false
		}
	}
	return true
}

type supplierTokenNodeCounter struct{ count int }

func (v *supplierTokenNodeCounter) Visit(_ *ast.Node) { v.count++ }

// Every branch must be finite and nonnegative, including the branch a max
// lower-bound proof does not need. Pure constant arithmetic is excluded so
// integer constant folding cannot wrap before a float token participates.
func supplierTokenSafeMaximum(node ast.Node, active map[string]bool, maximum int64) (value *big.Rat, valid bool) {
	defer func() {
		if valid && value.Sign() != 0 {
			f, _ := value.Float64()
			if f < 1e-100 || f > 1e100 || math.IsNaN(f) || math.IsInf(f, 0) {
				valid = false
			}
		}
	}()
	if f, ok := supplierTokenAffineNode(node, active); ok {
		value := new(big.Rat).Set(f.constant)
		for _, coefficient := range f.coefficients {
			value.Add(value, new(big.Rat).Mul(coefficient, big.NewRat(maximum, 1)))
		}
		return value, true
	}
	switch n := node.(type) {
	case *ast.BuiltinNode:
		if n.Name != "max" || len(n.Arguments) != 2 {
			return nil, false
		}
		left, ok := supplierTokenSafeMaximum(n.Arguments[0], active, maximum)
		if !ok {
			return nil, false
		}
		right, ok := supplierTokenSafeMaximum(n.Arguments[1], active, maximum)
		if !ok {
			return nil, false
		}
		if right.Cmp(left) > 0 {
			return right, true
		}
		return left, true
	case *ast.CallNode:
		name, ok := n.Callee.(*ast.IdentifierNode)
		if !ok {
			return nil, false
		}
		if name.Value == "tier" && len(n.Arguments) == 2 {
			if _, ok := n.Arguments[0].(*ast.StringNode); !ok {
				return nil, false
			}
			return supplierTokenSafeMaximum(n.Arguments[1], active, maximum)
		}
		if name.Value == "max" && len(n.Arguments) == 2 {
			left, ok := supplierTokenSafeMaximum(n.Arguments[0], active, maximum)
			if !ok {
				return nil, false
			}
			right, ok := supplierTokenSafeMaximum(n.Arguments[1], active, maximum)
			if !ok {
				return nil, false
			}
			if right.Cmp(left) > 0 {
				return right, true
			}
			return left, true
		}
	case *ast.ConditionalNode:
		if !supplierTokenConditionSafe(n.Cond, active) {
			return nil, false
		}
		left, ok := supplierTokenSafeMaximum(n.Exp1, active, maximum)
		if !ok {
			return nil, false
		}
		right, ok := supplierTokenSafeMaximum(n.Exp2, active, maximum)
		if !ok {
			return nil, false
		}
		if right.Cmp(left) > 0 {
			return right, true
		}
		return left, true
	case *ast.BinaryNode:
		if n.Operator != "*" && n.Operator != "/" {
			return nil, false
		}
		scale, ok := supplierTokenAffineNode(n.Right, map[string]bool{})
		if !ok || scale.constant.Sign() <= 0 {
			return nil, false
		}
		left, ok := supplierTokenSafeMaximum(n.Left, active, maximum)
		if !ok {
			return nil, false
		}
		if n.Operator == "/" {
			return left.Quo(left, scale.constant), true
		}
		return left.Mul(left, scale.constant), true
	}
	return nil, false
}

func supplierTokenConditionSafe(node ast.Node, active map[string]bool) bool {
	n, ok := node.(*ast.BinaryNode)
	if !ok {
		return false
	}
	if n.Operator == "&&" || n.Operator == "and" || n.Operator == "||" || n.Operator == "or" {
		return supplierTokenConditionSafe(n.Left, active) && supplierTokenConditionSafe(n.Right, active)
	}
	switch n.Operator {
	case "<", "<=", ">", ">=", "==", "!=":
	default:
		return false
	}
	allowed := map[string]bool{"len": true}
	for name := range active {
		allowed[name] = true
	}
	_, left := supplierTokenAffineNode(n.Left, allowed)
	_, right := supplierTokenAffineNode(n.Right, allowed)
	return left && right
}

func supplierTokenMarginProven(expression string, group float64, d *billingexpr.SupplierLiabilityDomain, policy *billingexpr.SupplierLiabilityPolicy) bool {
	if d == nil || d.Token == nil || group <= 0 || math.IsNaN(group) || math.IsInf(group, 0) {
		return false
	}
	t := d.Token
	if t.CounterRecipe != "" {
		return supplierTokenCounterMarginProven(expression, group, d, policy)
	}
	if t.Units != 1000000 || t.MaximumTokens < 1 || t.MaximumTokens > int64(common.MaxQuota) || t.RateScope != "maximum_reviewed_domain" {
		return false
	}
	if len(expression) > 16384 {
		return false
	}
	_, body := billingexpr.ParseExprVersion(expression)
	tree, err := parser.Parse(body)
	if err != nil || !supplierZeroNode(tree.Node) {
		return false
	}
	counter := &supplierTokenNodeCounter{}
	ast.Walk(&tree.Node, counter)
	if counter.count > 1024 {
		return false
	}
	used := billingexpr.UsedVarsByHash(expression, billingexpr.ExprHashString(expression))
	active := map[string]bool{"p": true}
	outputRate, outputKnown := supplierRat(t.OutputAmount)
	if !outputKnown {
		return false
	}
	if used["c"] || outputRate.Sign() > 0 {
		active["c"] = true
	}
	for _, name := range []string{"cr", "cc", "cc1h"} {
		if used[name] {
			active[name] = true
		}
	}
	for name := range used {
		// UsedVars includes function identifiers, not just metered variables.
		// The closed AST proof below independently validates every call/node.
		if name != "len" && name != "tier" && name != "max" && !active[name] {
			return false
		}
	}
	amounts := map[string]string{"p": t.InputAmount, "c": t.OutputAmount, "cr": t.CacheReadAmount, "cc": t.CacheWriteAmount, "cc1h": t.CacheWrite1HAmount}
	rates := map[string]*big.Rat{}
	for name, text := range amounts {
		applicable := name == "p" || name == "c" || name == "cr" && t.CacheMode != "none" || name == "cc" && (t.CacheMode == "write" || t.CacheMode == "write_ttl") || name == "cc1h" && t.CacheMode == "write_ttl"
		if !applicable {
			if active[name] {
				return false
			}
			rates[name] = new(big.Rat)
			continue
		}
		value, ok := supplierRat(text)
		if !ok {
			return false
		}
		rates[name] = value
	}
	// The existing Claude normalizer merges omitted reads into p, but it
	// does not establish the same invariant for omitted cache-write buckets.
	if t.InputSemantic == "anthropic_excludes_cache" && (rates["cc"].Sign() > 0 && !active["cc"] || rates["cc1h"].Sign() > 0 && !active["cc1h"]) {
		return false
	}
	for _, name := range []string{"cr", "cc", "cc1h"} {
		if !active[name] && rates[name].Cmp(rates["p"]) > 0 {
			rates["p"] = rates[name]
		}
	}
	qpu, ok := supplierRat(policy.QuotaPerUSD)
	if !ok || qpu.Sign() <= 0 {
		return false
	}
	fx, ok := supplierRat(policy.CNYPerUSD)
	if !ok || fx.Sign() <= 0 {
		return false
	}
	costScale := new(big.Rat).Quo(qpu, big.NewRat(t.Units, 1))
	switch d.Currency {
	case "CNY":
		costScale.Quo(costScale, fx)
	case "USD":
	case "CREDIT":
		per, ok := supplierRat(d.PerUSD)
		if !ok || per.Sign() <= 0 {
			return false
		}
		costScale.Quo(costScale, per)
	default:
		return false
	}
	retailScale := new(big.Rat).Mul(qpu, new(big.Rat).SetFloat64(group))
	retailScale.Quo(retailScale, big.NewRat(1000000, 1))
	maximumExpression, safe := supplierTokenSafeMaximum(tree.Node, active, t.MaximumTokens)
	if !safe || new(big.Rat).Mul(maximumExpression, retailScale).Cmp(big.NewRat(int64(common.MaxQuota), 1)) > 0 {
		return false
	}
	var prove func(ast.Node, *big.Rat) bool
	prove = func(node ast.Node, scale *big.Rat) bool {
		if n, ok := node.(*ast.BuiltinNode); ok && n.Name == "max" && len(n.Arguments) == 2 {
			return prove(n.Arguments[0], scale) || prove(n.Arguments[1], scale)
		}
		if n, ok := node.(*ast.CallNode); ok {
			if name, yes := n.Callee.(*ast.IdentifierNode); yes {
				if name.Value == "tier" && len(n.Arguments) == 2 {
					return prove(n.Arguments[1], scale)
				}
				if name.Value == "max" && len(n.Arguments) == 2 {
					return prove(n.Arguments[0], scale) || prove(n.Arguments[1], scale)
				}
			}
		}
		if n, ok := node.(*ast.ConditionalNode); ok {
			if supplierPositiveCondition(n.Cond, active) && supplierZeroNode(n.Exp2) {
				return prove(n.Exp1, scale)
			}
			return prove(n.Exp1, scale) && prove(n.Exp2, scale)
		}
		if n, ok := node.(*ast.BinaryNode); ok && (n.Operator == "/" || n.Operator == "*") {
			constant, yes := supplierTokenAffineNode(n.Right, map[string]bool{})
			if yes && constant.constant.Sign() > 0 {
				next := new(big.Rat).Set(scale)
				if n.Operator == "/" {
					next.Quo(next, constant.constant)
				} else {
					next.Mul(next, constant.constant)
				}
				return prove(n.Left, next)
			}
		}
		f, ok := supplierTokenAffineNode(node, active)
		if !ok {
			return false
		}
		minimum := (*big.Rat)(nil)
		maximum := new(big.Rat).Mul(f.constant, scale)
		for name := range active {
			retail := new(big.Rat).Mul(supplierCoefficient(f, name), scale)
			cost := new(big.Rat).Mul(rates[name], costScale)
			delta := new(big.Rat).Sub(retail, cost)
			if delta.Sign() < 0 {
				return false
			}
			if minimum == nil || delta.Cmp(minimum) < 0 {
				minimum = delta
			}
			maximum.Add(maximum, new(big.Rat).Mul(retail, big.NewRat(t.MaximumTokens, 1)))
		}
		if minimum == nil || maximum.Cmp(big.NewRat(int64(common.MaxQuota), 1)) > 0 {
			return false
		}
		minimum.Add(minimum, new(big.Rat).Mul(f.constant, scale))
		// Nonnegative, normally scaled arithmetic has no cancellation. Reserve
		// a conservative IEEE-754 operation error plus nearest-integer rounding;
		// the already-approved expression must supply this margin itself.
		errorBound := new(big.Rat).Mul(maximum, big.NewRat(int64(counter.count+32), 1<<48))
		errorBound.Add(errorBound, big.NewRat(1, 2))
		return minimum.Cmp(errorBound) > 0
	}
	return prove(tree.Node, retailScale)
}
