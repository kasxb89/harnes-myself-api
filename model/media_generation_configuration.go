package model

import (
	"errors"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/shopspring/decimal"
)

// ModelMediaExecutionConfiguration adds a qualified native execution binding to
// the existing unified model record. Retail prices remain solely in Pricing.
// This private administrative structure is never a client parameter schema.
type ModelMediaExecutionConfiguration struct {
	SchemaVersion       int                      `json:"schema_version"`
	LaneID              string                   `json:"lane_id"`
	LanePolicy          string                   `json:"lane_policy,omitempty"`
	LegacyPolicy        string                   `json:"legacy_policy,omitempty"`
	Intents             []string                 `json:"intents"`
	QualificationSHA256 string                   `json:"qualification_sha256"`
	ContractSHA256      string                   `json:"contract_sha256"`
	CheckedAt           string                   `json:"checked_at"`
	ParameterPolicy     string                   `json:"parameter_policy,omitempty"`
	GoNativeParameters  map[string]any           `json:"parameters,omitempty"`
	RetailPolicy        *ModelMediaRetailPolicy  `json:"retail_policy,omitempty"`
	BatchPolicy         *ModelMediaBatchPolicy   `json:"batch_policy,omitempty"`
	PriceExamples       *ModelMediaPriceExamples `json:"price_examples,omitempty"`
}

// Price examples retain private free-quote facts, never a second retail amount.
// Catalogs evaluate the current expression and publish only its retail result.
type ModelMediaPriceExamples struct {
	SchemaVersion       int                            `json:"schema_version"`
	LaneID              string                         `json:"lane_id,omitempty"`
	ContractSHA256      string                         `json:"contract_sha256,omitempty"`
	QualificationSHA256 string                         `json:"qualification_sha256,omitempty"`
	ExpressionSHA256    string                         `json:"expression_sha256,omitempty"`
	MetadataSHA256      string                         `json:"metadata_sha256,omitempty"`
	CheckedAt           string                         `json:"checked_at,omitempty"`
	CostConversion      *ModelMediaPriceCostConversion `json:"cost_conversion,omitempty"`
	Rows                []ModelMediaPriceExample       `json:"rows"`
}

// ModelMediaPriceCostConversion is private procurement evidence. Supplier
// CREDIT and platform CNY have independent rates against USD.
type ModelMediaPriceCostConversion struct {
	SchemaVersion         int    `json:"schema_version"`
	Unit                  string `json:"unit"`
	PerUSD                string `json:"per_usd"`
	CNYPerUSD             string `json:"cny_per_usd"`
	BalanceEvidenceSHA256 string `json:"balance_evidence_sha256"`
}

func ValidateModelMediaPriceCostConversion(conversion *ModelMediaPriceCostConversion) error {
	if conversion == nil {
		return nil // Older evidence remains a valid stored document, not CNY proof.
	}
	if conversion.SchemaVersion != 1 || conversion.Unit != "CREDIT" || !mediaGenerationQuoteMoney.MatchString(conversion.PerUSD) || !mediaGenerationQuoteMoney.MatchString(conversion.CNYPerUSD) || !mediaGenerationQuoteDigest.MatchString(conversion.BalanceEvidenceSHA256) {
		return errors.New("Media price examples require a complete frozen supplier-credit and CNY conversion")
	}
	rate, rateErr := decimal.NewFromString(conversion.PerUSD)
	fx, fxErr := decimal.NewFromString(conversion.CNYPerUSD)
	if rateErr != nil || fxErr != nil || !rate.IsPositive() || !fx.IsPositive() || rate.GreaterThan(decimal.NewFromInt(math.MaxInt32)) {
		return errors.New("Media price example conversions must contain positive bounded rates")
	}
	return nil
}

type ModelMediaPriceExample struct {
	ID                  string             `json:"id"`
	Parameters          map[string]any     `json:"parameters"`
	BillingUnit         string             `json:"billing_unit"`
	Quantity            float64            `json:"quantity"`
	UsageFacts          map[string]any     `json:"usage_facts"`
	QuoteRequestSHA256  string             `json:"quote_request_sha256"`
	QuoteResponseSHA256 string             `json:"quote_response_sha256"`
	MaterialQuantities  map[string]float64 `json:"material_quantities,omitempty"`
}

func validateModelMediaPriceExamples(p *ModelMediaPriceExamples) error {
	if p == nil {
		return nil
	}
	raw, err := common.Marshal(p)
	if err != nil || len(raw) > 32<<10 || p.SchemaVersion != 1 || len(p.Rows) > 32 {
		return errors.New("Media price examples require a supported bounded evidence document")
	}
	if err := ValidateModelMediaPriceCostConversion(p.CostConversion); err != nil {
		return err
	}
	if len(p.Rows) == 0 {
		return nil // An explicit empty wrapper clears examples; omission preserves them.
	}
	date, err := time.Parse("2006-01-02", p.CheckedAt)
	if err != nil || date.Format("2006-01-02") != p.CheckedAt || p.CheckedAt > time.Now().In(time.FixedZone("Asia/Shanghai", 8*60*60)).Format("2006-01-02") || p.LaneID == "" || len(p.LaneID) > 512 || strings.TrimSpace(p.LaneID) != p.LaneID || strings.ContainsFunc(p.LaneID, unicode.IsControl) {
		return errors.New("Media price examples require dated route evidence")
	}
	for _, hash := range []string{p.ContractSHA256, p.QualificationSHA256, p.ExpressionSHA256, p.MetadataSHA256} {
		if !mediaGenerationQuoteDigest.MatchString(hash) {
			return errors.New("Media price examples require exact contract, review, tariff and metadata bindings")
		}
	}
	seen := map[string]bool{}
	for _, row := range p.Rows {
		if row.ID == "" || len(row.ID) > 64 || strings.ContainsFunc(row.ID, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' }) || seen[row.ID] || !slices.Contains([]string{"per_image", "per_call", "per_video", "per_second"}, row.BillingUnit) || math.IsNaN(row.Quantity) || math.IsInf(row.Quantity, 0) || row.Quantity <= 0 || row.Quantity > math.MaxInt32 || len(row.Parameters) > 32 || len(row.UsageFacts) == 0 || len(row.UsageFacts) > 64 || !mediaGenerationQuoteDigest.MatchString(row.QuoteRequestSHA256) || !mediaGenerationQuoteDigest.MatchString(row.QuoteResponseSHA256) {
			return errors.New("Media price examples require distinct bounded specifications and original quote evidence")
		}
		seen[row.ID] = true
		for _, values := range []map[string]any{row.Parameters, row.UsageFacts} {
			for key, value := range values {
				if key == "" || len(key) > 64 || strings.ContainsFunc(key, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' }) {
					return errors.New("Media price example field names are invalid")
				}
				switch v := value.(type) {
				case string:
					if len(v) > 256 || strings.ContainsFunc(v, unicode.IsControl) {
						return errors.New("Media price example strings must be bounded")
					}
				case bool:
				case float64:
					if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > math.MaxInt32 {
						return errors.New("Media price example numeric facts must be bounded")
					}
				default:
					return errors.New("Media price examples contain only scalar selection and usage facts")
				}
			}
		}
		for key, quantity := range row.MaterialQuantities {
			count := slices.Contains([]string{"image_count", "video_count", "audio_count"}, key)
			seconds := slices.Contains([]string{"video_seconds", "audio_seconds"}, key)
			if !count && !seconds || math.IsNaN(quantity) || math.IsInf(quantity, 0) || quantity < 0 || count && (quantity > 128 || math.Trunc(quantity) != quantity) || seconds && quantity > 3600 {
				return errors.New("Media price example material quantities must be bounded measurements")
			}
		}
	}
	return nil
}

// ModelMediaBatchPolicy is an explicit qualification of one native operation.
// It never activates by source deployment or by a supplier count declaration.
// A native-operation capacity unit must be reviewed for this exact lane; an
// unproved per-output supplier cannot use the existing one-slot admission.
type ModelMediaBatchPolicy struct {
	SchemaVersion       int      `json:"schema_version"`
	Policy              string   `json:"policy"`
	MaxCount            int      `json:"max_count,omitempty"`
	Meter               string   `json:"meter,omitempty"`
	Modes               []string `json:"modes,omitempty"`
	AdmissionUnit       string   `json:"admission_unit,omitempty"`
	DurationBasis       string   `json:"duration_basis,omitempty"`
	OutputContract      string   `json:"output_contract,omitempty"`
	ExpressionSHA256    string   `json:"expression_sha256,omitempty"`
	LaneID              string   `json:"lane_id,omitempty"`
	ContractSHA256      string   `json:"contract_sha256,omitempty"`
	QualificationSHA256 string   `json:"qualification_sha256,omitempty"`
	EvidenceSHA256      string   `json:"evidence_sha256,omitempty"`
	CheckedAt           string   `json:"checked_at,omitempty"`
}

func validateModelMediaBatchPolicy(def ModelConfiguration, contract ycapi.MediaContract) error {
	p := def.MediaExecution.BatchPolicy
	if p == nil {
		return nil
	}
	if p.SchemaVersion != 1 {
		return errors.New("Select a supported native video batch policy")
	}
	if p.Policy == "disabled" {
		if p.MaxCount != 0 || p.Meter != "" || len(p.Modes) != 0 || p.AdmissionUnit != "" || p.DurationBasis != "" || p.OutputContract != "" || p.ExpressionSHA256 != "" || p.LaneID != "" || p.ContractSHA256 != "" || p.QualificationSHA256 != "" || p.EvidenceSHA256 != "" || p.CheckedAt != "" {
			return errors.New("A disabled native video batch policy cannot retain a qualification")
		}
		return nil
	}
	expression, _ := def.Pricing["billing_setting.billing_expr"].(string)
	if mode, _ := def.Pricing["billing_setting.billing_mode"].(string); mode != billing_setting.BillingModeTieredExpr {
		expression = ""
	}
	if variants, ok := def.Pricing[billing_setting.PluginBillingExprOption].(map[string]any); ok {
		if override, ok := variants["ycapi"].(string); ok {
			expression = override
		}
	}
	if p.Policy == "reviewed_native_whole_order" {
		return validateReviewedNativeWholeOrderBatch(def, contract, expression)
	}
	count, exists := contract.Parameters["count"]
	date, err := time.Parse("2006-01-02", p.CheckedAt)
	today := time.Now().In(time.FixedZone("Asia/Shanghai", 8*60*60)).Format("2006-01-02")
	keys := billingexpr.UsedUsageKeys(expression)
	if p.Policy != "qualified_native_batch" || contract.Kind != "video" || !exists || count.Maximum == nil || count.Default != float64(1) || p.MaxCount < 2 || p.MaxCount > 50 || float64(p.MaxCount) > *count.Maximum || !slices.Contains([]string{"output_count", "total_output_seconds"}, p.Meter) || !keys[p.Meter] || keys["seconds"] || p.AdmissionUnit != "native_operation" || !slices.Contains([]string{"requested_uniform", "unmetered"}, p.DurationBasis) || keys["total_output_seconds"] && p.DurationBasis != "requested_uniform" || p.OutputContract != "ordered_unique_video_payloads_v1" || expression == "" || p.ExpressionSHA256 != billingexpr.ExprHashString(expression) || p.LaneID != def.MediaExecution.LaneID || p.ContractSHA256 != def.MediaExecution.ContractSHA256 || p.QualificationSHA256 != def.MediaExecution.QualificationSHA256 || !mediaGenerationQuoteDigest.MatchString(p.EvidenceSHA256) || err != nil || date.Format("2006-01-02") != p.CheckedAt || p.CheckedAt > today || len(p.Modes) == 0 || len(p.Modes) > 32 {
		return errors.New("Bind native video batch pricing, output completeness, and capacity to the reviewed lane evidence")
	}
	seen := map[string]bool{}
	for _, mode := range p.Modes {
		if mode == "" || !slices.Contains(contract.Parameters["mode"].Enum, any(mode)) || seen[mode] {
			return errors.New("Select distinct reviewed native video batch modes")
		}
		for _, option := range contract.Parameters["mode"].Options {
			if option.Value == mode && option.Available != nil && !*option.Available {
				return errors.New("Select an available reviewed native video batch mode")
			}
		}
		seen[mode] = true
	}
	return nil
}

func validateReviewedNativeWholeOrderBatch(def ModelConfiguration, contract ycapi.MediaContract, expression string) error {
	p, execution := def.MediaExecution.BatchPolicy, def.MediaExecution
	count, exists := contract.Parameters["count"]
	date, err := time.Parse("2006-01-02", p.CheckedAt)
	today := time.Now().In(time.FixedZone("Asia/Shanghai", 8*60*60)).Format("2006-01-02")
	keys := billingexpr.UsedUsageKeys(expression)
	officialRate := execution.RetailPolicy != nil && execution.RetailPolicy.Policy == "reviewed_official_rate" && keys["total_output_seconds"]
	if execution.ParameterPolicy != "reviewed_contract" || !slices.Contains([]string{"image", "video"}, contract.Kind) || !exists || count.Maximum == nil || count.Default != float64(1) || p.MaxCount < 2 || p.MaxCount > 50 || float64(p.MaxCount) > *count.Maximum || p.Meter != "output_count" || !keys["vendor_credits"] && !officialRate || p.AdmissionUnit != "native_operation" || p.DurationBasis != "unmetered" || p.OutputContract != "ordered_unique_media_payloads_v1" || expression == "" || p.ExpressionSHA256 != billingexpr.ExprHashString(expression) || p.LaneID != execution.LaneID || p.ContractSHA256 != execution.ContractSHA256 || p.QualificationSHA256 != execution.QualificationSHA256 || !mediaGenerationQuoteDigest.MatchString(p.EvidenceSHA256) || err != nil || date.Format("2006-01-02") != p.CheckedAt || p.CheckedAt > today || len(p.Modes) > 32 {
		return errors.New("Bind whole-order native quantity, output completeness, and accounting to the reviewed model protocol")
	}
	mode, hasMode := contract.Parameters["mode"]
	if !hasMode && len(p.Modes) != 0 || hasMode && len(p.Modes) == 0 {
		return errors.New("Match whole-order batch modes to the canonical model declaration")
	}
	seen := map[string]bool{}
	for _, value := range p.Modes {
		if value == "" || seen[value] || !slices.Contains(mode.Enum, any(value)) {
			return errors.New("Select distinct declared whole-order batch modes")
		}
		for _, option := range mode.Options {
			if option.Value == value && option.Available != nil && !*option.Available {
				return errors.New("Select available whole-order batch modes")
			}
		}
		seen[value] = true
	}
	return nil
}

// A policy authorizes an audited loss at an official cap, never a second price.
// The existing Pricing expression remains the only amount charged to the user.
type ModelMediaRetailPolicy struct {
	SchemaVersion       int                          `json:"schema_version"`
	Policy              string                       `json:"policy"`
	ExpressionSHA256    string                       `json:"expression_sha256,omitempty"`
	LaneID              string                       `json:"lane_id,omitempty"`
	ContractSHA256      string                       `json:"contract_sha256,omitempty"`
	QualificationSHA256 string                       `json:"qualification_sha256,omitempty"`
	EvidenceSHA256      string                       `json:"evidence_sha256,omitempty"`
	CheckedAt           string                       `json:"checked_at,omitempty"`
	Rules               []ModelMediaRetailPolicyRule `json:"rules,omitempty"`
	RateRules           []ModelMediaOfficialRateRule `json:"rate_rules,omitempty"`
}

type ModelMediaOfficialRateRule struct {
	OfficialModel  string `json:"official_model"`
	OfficialSKU    string `json:"official_sku"`
	OfficialRegion string `json:"official_region"`
	Currency       string `json:"currency"`
	SourceURL      string `json:"source_url"`
	Resolution     string `json:"resolution"`
	CNYPerSecond   string `json:"cny_per_second"`
	Meter          string `json:"meter"`
	AssetPolicy    string `json:"asset_policy"`
}

type ModelMediaRetailPolicyRule struct {
	SpecificationSHA256 string `json:"specification_sha256"`
	OfficialTotalCNY    string `json:"official_total_cny"`
	OfficialModel       string `json:"official_model"`
	SourceURL           string `json:"source_url"`
}

// ModelMediaExecutionContract resolves only an exact published/configured
// protocol binding. Unknown or empty hashes never acquire the latest contract.
func ModelMediaExecutionContract(def ModelConfiguration) (ycapi.MediaContract, bool) {
	if def.MediaExecution == nil {
		return ycapi.MediaContract{}, false
	}
	return ycapi.ResolveMediaContract(def.ModelName, def.MediaExecution.ContractSHA256)
}

func ValidateModelMediaExecutionConfiguration(def ModelConfiguration) error {
	v := def.MediaExecution
	if v == nil {
		return nil
	}
	contract, ok := ModelMediaExecutionContract(def)
	if !ok || contract.Kind != def.Kind || v.SchemaVersion != 1 || v.LaneID == "" && v.LanePolicy != "reviewed_model_scheduler" || len(v.LaneID) > 512 || strings.TrimSpace(v.LaneID) != v.LaneID || strings.ContainsFunc(v.LaneID, unicode.IsControl) || !mediaGenerationQuoteDigest.MatchString(v.QualificationSHA256) || !mediaGenerationQuoteDigest.MatchString(v.ContractSHA256) || len(v.Intents) == 0 || len(v.Intents) > 4 || len(v.CheckedAt) < 10 || len(v.CheckedAt) > 40 {
		return errors.New("完整填写已核实的多模态执行渠道和能力证据")
	}
	if !slices.Contains([]string{"", "fixed_lane", "reviewed_model_scheduler"}, v.LanePolicy) || v.LanePolicy == "reviewed_model_scheduler" && v.ParameterPolicy != "reviewed_contract" {
		return errors.New("Select the fixed lane or an explicitly reviewed native model scheduler")
	}
	if !slices.Contains([]string{"", "preserve", "native_only"}, v.LegacyPolicy) {
		return errors.New("Select a supported legacy media admission policy")
	}
	if v.LegacyPolicy == "preserve" {
		legacy, exists := ycapi.Lookup(def.ModelName)
		if !exists || legacy.ID != contract.ID || legacy.Kind != contract.Kind {
			return errors.New("Preserve legacy admission only for an existing matching legacy adapter")
		}
	}
	if !slices.Contains([]string{"", "legacy_fixed_specifications", "reviewed_contract"}, v.ParameterPolicy) {
		return errors.New("Select a supported media parameter review policy")
	}
	if v.ParameterPolicy == "reviewed_contract" && v.ContractSHA256 != modelConfigurationDigest(contract) {
		return errors.New("Bind the reviewed parameter policy to the current native contract")
	}
	if len(v.GoNativeParameters) > 0 {
		if v.ParameterPolicy != "reviewed_contract" {
			return errors.New("Native parameter controls require the reviewed contract policy")
		}
		if err := ValidateModelMediaNativeParameterSchema(contract, v.GoNativeParameters); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, intent := range v.Intents {
		if !slices.Contains(ycapi.MediaContractIntents(contract), intent) || seen[intent] {
			return errors.New("选择已核实的多模态任务类型")
		}
		seen[intent] = true
	}
	if err := validateModelMediaBatchPolicy(def, contract); err != nil {
		return err
	}
	if err := validateModelMediaPriceExamples(v.PriceExamples); err != nil {
		return err
	}
	policy := v.RetailPolicy
	if policy == nil {
		return nil
	}
	if policy.SchemaVersion != 1 {
		return errors.New("Select a supported media retail policy")
	}
	if policy.Policy == "disabled" {
		if policy.ExpressionSHA256 != "" || policy.LaneID != "" || policy.ContractSHA256 != "" || policy.QualificationSHA256 != "" || policy.EvidenceSHA256 != "" || policy.CheckedAt != "" || len(policy.Rules) != 0 || len(policy.RateRules) != 0 {
			return errors.New("A disabled media retail policy cannot retain an exception")
		}
		return nil
	}
	expression, _ := def.Pricing["billing_setting.billing_expr"].(string)
	if mode, _ := def.Pricing["billing_setting.billing_mode"].(string); mode != billing_setting.BillingModeTieredExpr {
		expression = ""
	}
	if variants, ok := def.Pricing[billing_setting.PluginBillingExprOption].(map[string]any); ok {
		if override, ok := variants["ycapi"].(string); ok {
			expression = override
		}
	}
	date, err := time.Parse("2006-01-02", policy.CheckedAt)
	today := time.Now().In(time.FixedZone("Asia/Shanghai", 8*60*60)).Format("2006-01-02")
	if !slices.Contains([]string{"official_cap", "reviewed_official_specification", "reviewed_official_rate"}, policy.Policy) || def.ModelName != contract.ID || expression == "" || policy.ExpressionSHA256 != billingexpr.ExprHashString(expression) || policy.LaneID != v.LaneID || policy.ContractSHA256 != v.ContractSHA256 || policy.QualificationSHA256 != v.QualificationSHA256 || !mediaGenerationQuoteDigest.MatchString(policy.EvidenceSHA256) || err != nil || date.Format("2006-01-02") != policy.CheckedAt || policy.CheckedAt > today {
		return errors.New("Bind the media retail policy to the current price, route, qualification, and reviewed evidence")
	}
	if policy.Policy == "reviewed_official_rate" {
		if contract.NativeID != "wan-3-0" || contract.Kind != "video" || len(policy.Rules) != 0 || len(policy.RateRules) == 0 || len(policy.RateRules) > 3 {
			return errors.New("Official rate review is limited to the exact reviewed Wan3 video tariff")
		}
		resolutions := map[string]bool{}
		for _, rule := range policy.RateRules {
			if rule.OfficialModel != contract.NativeID || rule.OfficialSKU != "wan3.0-video" || rule.OfficialRegion != "cn-beijing" || rule.Currency != "CNY" || rule.SourceURL != "https://help.aliyun.com/zh/model-studio/wan3-0-video" || !slices.Contains([]string{"480p", "720p", "1080p"}, rule.Resolution) || resolutions[rule.Resolution] || !validReferenceDecimal(rule.CNYPerSecond) || rule.Meter != "total_output_seconds" || rule.AssetPolicy != "none" || !billingexpr.UsedUsageKeys(expression)[rule.Meter] {
				return errors.New("Official rate rules require the same native SKU, region, currency, resolution, meter, and source")
			}
			resolutions[rule.Resolution] = true
		}
		return nil
	}
	if len(policy.Rules) == 0 || len(policy.Rules) > 256 || len(policy.RateRules) != 0 {
		return errors.New("Fixed official references require exact specifications without rate rules")
	}
	specifications := map[string]bool{}
	for _, rule := range policy.Rules {
		if !mediaGenerationQuoteDigest.MatchString(rule.SpecificationSHA256) || specifications[rule.SpecificationSHA256] || !validReferenceDecimal(rule.OfficialTotalCNY) || rule.OfficialModel != contract.NativeID {
			return errors.New("Media retail exceptions require distinct exact specifications and a same-model official total")
		}
		if err := validateOfficialReferenceSourceURL(rule.SourceURL); err != nil {
			return err
		}
		specifications[rule.SpecificationSHA256] = true
	}
	return nil
}
