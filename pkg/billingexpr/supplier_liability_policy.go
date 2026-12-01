package billingexpr

import (
	"errors"
	"math"
	"net/url"
	"regexp"
	"strings"

	"github.com/shopspring/decimal"
)

// SupplierLiabilityPolicy is private prospective authority, independent of
// reporting cost rules. Amounts describe nominal supplier liability, not cash
// top-up proceeds. The customer tariff remains the ordinary frozen expression.
type SupplierLiabilityPolicy struct {
	SchemaVersion  int                       `json:"schema_version"`
	Policy         string                    `json:"policy"`
	EvidenceSHA256 string                    `json:"evidence_sha256"`
	EffectiveFrom  int64                     `json:"effective_from"`
	EffectiveUntil int64                     `json:"effective_until"`
	CNYPerUSD      string                    `json:"cny_per_usd"`
	QuotaPerUSD    string                    `json:"quota_per_usd"`
	Routes         []SupplierLiabilityRoute  `json:"routes"`
	Domains        []SupplierLiabilityDomain `json:"domains"`
}

type SupplierLiabilityRoute struct {
	ID                  string            `json:"id"`
	ChannelID           int               `json:"channel_id"`
	ChannelConfigSHA256 string            `json:"channel_config_sha256"`
	CredentialSHA256    string            `json:"credential_sha256"`
	UpstreamModel       string            `json:"upstream_model"`
	Protocol            string            `json:"protocol"`
	Method              string            `json:"method"`
	Origin              string            `json:"origin"`
	Path                string            `json:"path"`
	PluginKey           string            `json:"plugin_key,omitempty"`
	PluginVersion       string            `json:"plugin_version,omitempty"`
	PluginSourceSHA256  string            `json:"plugin_source_sha256,omitempty"`
	HeadersExact        map[string]string `json:"headers_exact,omitempty"`
}

type SupplierLiabilityBound struct {
	Min string `json:"min"`
	Max string `json:"max"`
}

type SupplierLiabilityDomain struct {
	ID                     string                            `json:"id"`
	RouteID                string                            `json:"route_id"`
	Kind                   string                            `json:"kind"`
	ParamsExact            map[string]any                    `json:"params_exact,omitempty"`
	UsageExact             map[string]any                    `json:"usage_exact,omitempty"`
	UsageBounds            map[string]SupplierLiabilityBound `json:"usage_bounds,omitempty"`
	MaximumAmount          string                            `json:"maximum_amount,omitempty"`
	Currency               string                            `json:"currency"`
	PerUSD                 string                            `json:"per_usd,omitempty"`
	RetailExpressionSHA256 string                            `json:"retail_expression_sha256"`
	SettlementUsagePolicy  string                            `json:"settlement_usage_policy,omitempty"`
	Token                  *SupplierTokenLiability           `json:"token,omitempty"`
	TaskUsage              *SupplierTaskUsageLiability       `json:"task_usage,omitempty"`
}

// Token rates are reviewed maxima over the declared request domain, in the
// domain currency per Units. Empty rates are unknown, never an implicit zero.
type SupplierTokenLiability struct {
	InputAmount        string `json:"input_amount"`
	OutputAmount       string `json:"output_amount"`
	CacheReadAmount    string `json:"cache_read_amount,omitempty"`
	CacheWriteAmount   string `json:"cache_write_amount,omitempty"`
	CacheWrite1HAmount string `json:"cache_write_1h_amount,omitempty"`
	// CounterRecipe is prospective private cost authority, not a customer
	// normalization switch. Empty retains the original token-domain behavior.
	CounterRecipe       string `json:"counter_recipe,omitempty"`
	CacheWrite12HAmount string `json:"cache_write_12h_amount,omitempty"`
	Units               int64  `json:"units"`
	CacheMode           string `json:"cache_mode"`
	InputSemantic       string `json:"input_semantic"`
	MaximumTokens       int64  `json:"maximum_tokens"`
	RateScope           string `json:"rate_scope"`
}

const SupplierTokenCounterPrefixUpperV1 = "openai_cache_prefix_upper_v1"

// ValidSupplierTokenCounterRecipe admits one closed, conservative contract:
// each read/write prefix is independently bounded by raw prompt length, but
// read+write may exceed it. All write TTL rates must be reviewed maxima; an
// omitted TTL amount is unknown even when the customer expression omits it.
func ValidSupplierTokenCounterRecipe(t *SupplierTokenLiability) bool {
	if t == nil {
		return false
	}
	if t.CounterRecipe == "" {
		return t.CacheWrite12HAmount == ""
	}
	if t.CounterRecipe != SupplierTokenCounterPrefixUpperV1 || t.InputSemantic != "openai_includes_cache" || t.CacheMode != "write" && t.CacheMode != "write_ttl" {
		return false
	}
	for _, value := range []string{t.InputAmount, t.OutputAmount, t.CacheReadAmount, t.CacheWriteAmount, t.CacheWrite1HAmount, t.CacheWrite12HAmount} {
		if _, err := SupplierLiabilityDecimal(value, false); err != nil {
			return false
		}
	}
	return true
}

// SupplierLiabilityPreparedRequest is request-private host evidence. Body and
// headers are never logged or exposed through model/pricing/task projections.
// A task adaptor supplies an owned copy of its already built descriptor.
type SupplierLiabilityPreparedRequest struct {
	Method, URL, Protocol    string
	PluginKey, PluginVersion string
	PluginSourceSHA256       string
	BodyType, BodySHA256     string
	Body                     []byte
	Headers                  map[string]string
	HeaderValues             map[string][]string
	HasCompletionUsage       bool
}

var supplierLiabilityDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)
var supplierLiabilityAmount = regexp.MustCompile(`^[0-9]+(?:\.[0-9]{1,18})?$`)
var supplierLiabilityHeader = regexp.MustCompile("^[a-z0-9!#$%&'*+.^_`|~-]+$")

func SupplierLiabilityDecimal(value string, positive bool) (decimal.Decimal, error) {
	if len(value) == 0 || len(value) > 64 || !supplierLiabilityAmount.MatchString(value) {
		return decimal.Zero, errors.New("supplier liability amount unavailable")
	}
	d, err := decimal.NewFromString(value)
	f, _ := d.Float64()
	if err != nil || d.IsNegative() || positive && !d.IsPositive() || math.IsNaN(f) || math.IsInf(f, 0) {
		return decimal.Zero, errors.New("supplier liability amount unavailable")
	}
	return d, nil
}

func ValidateSupplierLiabilityPolicy(p *SupplierLiabilityPolicy) error {
	bad := func() error { return errors.New("invalid supplier liability policy") }
	if p == nil {
		return nil
	}
	if p.SchemaVersion != 1 {
		return bad()
	}
	if p.Policy == "disabled" {
		if p.EvidenceSHA256 != "" || p.EffectiveFrom != 0 || p.EffectiveUntil != 0 || p.CNYPerUSD != "" || p.QuotaPerUSD != "" || len(p.Routes) != 0 || len(p.Domains) != 0 {
			return bad()
		}
		return nil
	}
	// Unavailable evidence must retain the funding fence. It is an explicit
	// route-bound refusal, never an empty reviewed tariff or a disabled guard.
	if p.Policy != "reviewed_domains" && p.Policy != "cost_unavailable" || !supplierLiabilityDigest.MatchString(p.EvidenceSHA256) || p.EffectiveFrom <= 0 || p.EffectiveUntil <= p.EffectiveFrom || p.EffectiveUntil > 253402300799 || len(p.Routes) < 1 || len(p.Routes) > 32 || len(p.Domains) > 128 || p.Policy == "reviewed_domains" && len(p.Domains) < 1 || p.Policy == "cost_unavailable" && len(p.Domains) != 0 {
		return bad()
	}
	if _, err := SupplierLiabilityDecimal(p.CNYPerUSD, true); err != nil {
		return bad()
	}
	if _, err := SupplierLiabilityDecimal(p.QuotaPerUSD, true); err != nil {
		return bad()
	}
	routes := map[string]bool{}
	for _, r := range p.Routes {
		u, err := url.Parse(r.Origin)
		if r.ID == "" || len(r.ID) > 128 || routes[r.ID] || r.ChannelID <= 0 || !supplierLiabilityDigest.MatchString(r.ChannelConfigSHA256) || !supplierLiabilityDigest.MatchString(r.CredentialSHA256) || r.UpstreamModel == "" || r.Protocol == "" || r.Method != "POST" || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(r.Origin, "?#\\") || !strings.HasPrefix(r.Path, "/") || strings.ContainsAny(r.Path, "?#\\") {
			return bad()
		}
		if r.PluginKey != "" && (r.PluginVersion == "" || !supplierLiabilityDigest.MatchString(r.PluginSourceSHA256)) || r.PluginKey == "" && (r.PluginVersion != "" || r.PluginSourceSHA256 != "") {
			return bad()
		}
		if len(r.HeadersExact) > 32 {
			return bad()
		}
		for key, value := range r.HeadersExact {
			if key != strings.ToLower(key) || !supplierLiabilityHeader.MatchString(key) || len(key) > 128 || len(value) > 512 || strings.Contains(key, "auth") || strings.Contains(key, "api-key") || strings.Contains(key, "apikey") || strings.Contains(key, "cookie") || strings.Contains(key, "secret") || strings.Contains(key, "token") {
				return bad()
			}
			for _, c := range value {
				if c < 32 || c == 127 {
					return bad()
				}
			}
		}
		routes[r.ID] = true
	}
	ids := map[string]bool{}
	for _, d := range p.Domains {
		if d.ID == "" || len(d.ID) > 128 || ids[d.ID] || !routes[d.RouteID] || !supplierLiabilityDigest.MatchString(d.RetailExpressionSHA256) || d.Currency != "CNY" && d.Currency != "USD" && d.Currency != "CREDIT" || len(d.ParamsExact) > 64 || len(d.UsageExact) > 64 || len(d.UsageBounds) > 64 {
			return bad()
		}
		ids[d.ID] = true
		if d.Currency == "CREDIT" {
			if _, err := SupplierLiabilityDecimal(d.PerUSD, true); err != nil {
				return bad()
			}
		} else if d.PerUSD != "" {
			return bad()
		}
		for _, values := range []map[string]any{d.ParamsExact, d.UsageExact} {
			for key, value := range values {
				if key == "" || len(key) > 128 || !supplierLiabilityScalar(value) {
					return bad()
				}
			}
		}
		for key, bound := range d.UsageBounds {
			lo, e1 := SupplierLiabilityDecimal(bound.Min, false)
			hi, e2 := SupplierLiabilityDecimal(bound.Max, false)
			if key == "" || e1 != nil || e2 != nil || lo.GreaterThan(hi) {
				return bad()
			}
		}
		switch d.Kind {
		case "task_fixed", "image_fixed":
			if d.Token != nil || d.TaskUsage != nil || d.SettlementUsagePolicy != "retail_invariant" && d.SettlementUsagePolicy != "retained_exact" && (d.Kind != "task_fixed" || d.SettlementUsagePolicy != "completed_output_floor") {
				return bad()
			}
			if _, err := SupplierLiabilityDecimal(d.MaximumAmount, true); err != nil {
				return bad()
			}
		case "token_affine":
			t := d.Token
			if t == nil || !ValidSupplierTokenCounterRecipe(t) || d.TaskUsage != nil || d.MaximumAmount != "" || d.SettlementUsagePolicy != "" || t.Units != 1000000 || t.MaximumTokens <= 0 || t.MaximumTokens > math.MaxInt32 || t.RateScope != "maximum_reviewed_domain" || t.InputSemantic != "openai_includes_cache" && t.InputSemantic != "anthropic_excludes_cache" || t.CacheMode != "none" && t.CacheMode != "read" && t.CacheMode != "write" && t.CacheMode != "write_ttl" {
				return bad()
			}
			if t.CacheMode != "none" && t.CacheReadAmount == "" || (t.CacheMode == "write" || t.CacheMode == "write_ttl") && t.CacheWriteAmount == "" || t.CacheMode == "write_ttl" && t.CacheWrite1HAmount == "" {
				return bad()
			}
			for _, amount := range []string{t.InputAmount, t.OutputAmount} {
				if _, err := SupplierLiabilityDecimal(amount, false); err != nil {
					return bad()
				}
			}
			for _, amount := range []string{t.CacheReadAmount, t.CacheWriteAmount, t.CacheWrite1HAmount} {
				if amount != "" {
					if _, err := SupplierLiabilityDecimal(amount, false); err != nil {
						return bad()
					}
				}
			}
		case "task_usage":
			if err := ValidateSupplierTaskUsageDomain(d); err != nil {
				return bad()
			}
		default:
			return bad()
		}
	}
	return nil
}

func supplierLiabilityScalar(v any) bool {
	switch n := v.(type) {
	case string:
		return len(n) <= 4096
	case bool, int, int64, uint, uint64:
		return true
	case float64:
		return !math.IsNaN(n) && !math.IsInf(n, 0)
	}
	return false
}
