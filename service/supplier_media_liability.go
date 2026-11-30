package service

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	builtinplugins "github.com/QuantumNous/new-api/plugins"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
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
	params, err := supplierLiabilityMediaParams(e.Body, task, info.UpstreamModelName)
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
		retained := d.SettlementUsagePolicy == "retained_exact" && task && supplierLiabilityRetainedSource(info, e)
		if d.SettlementUsagePolicy != "retail_invariant" && !retained || !supplierLiabilityRetailInvariant(snap.ExprString, retained, usage, *d) {
			continue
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
	if quota != snap.EstimatedQuotaAfterGroup || AssertSupplierLiabilityQuota(quota, matched.MaximumAmount, matched.Currency, matched.PerUSD, info.SupplierLiabilityPolicy.CNYPerUSD, info.SupplierLiabilityPolicy.QuotaPerUSD) != nil {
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
