package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

type MediaGenerationRequest struct {
	ClientOperationID string                   `json:"client_operation_id"`
	Model             string                   `json:"model"`
	ModelVersion      string                   `json:"model_version"`
	Intent            ycapi.MediaRuntimeIntent `json:"intent"`
	Parameters        map[string]any           `json:"parameters"`
	Assets            map[string][]string      `json:"assets"`
}

const MediaGenerationRequoteHeader = "X-Yunshu-Media-Requote"

// ErrMediaPricePolicyUnavailable refuses a free quote, never an accepted task.
var ErrMediaPricePolicyUnavailable = errors.New("media price policy unavailable")

type MediaGenerationFrozen struct {
	Request                   MediaGenerationRequest       `json:"request"`
	Parameters                map[string]any               `json:"parameters"`
	Facts                     map[string]any               `json:"facts"`
	CostCNY                   string                       `json:"cost_cny"`
	DryRunSHA256              string                       `json:"dry_run_sha256"`
	RetailPolicySHA256        string                       `json:"retail_policy_sha256,omitempty"`
	NativeSpecificationSHA256 string                       `json:"native_specification_sha256,omitempty"`
	Batch                     *MediaGenerationBatch        `json:"batch,omitempty"`
	VendorCost                *MediaGenerationVendorCost   `json:"vendor_cost,omitempty"`
	LaneSelectionSHA256       string                       `json:"lane_selection_sha256,omitempty"`
	SupplierQuoteCount        int                          `json:"supplier_quote_count,omitempty"`
	QuotedOutputSeconds       string                       `json:"quoted_output_duration_sec,omitempty"`
	StrictMargin              *MediaGenerationStrictMargin `json:"strict_margin,omitempty"`
}

// MediaGenerationStrictMargin is private, immutable pricing evidence. The
// effective expression is installed before funding and remains the sole tariff
// for immediate and asynchronous settlement. An added one-quota margin applies
// only to positive supplier usage; it never makes a zero-cost coordinate paid.
type MediaGenerationStrictMargin struct {
	SchemaVersion           int     `json:"schema_version"`
	Policy                  string  `json:"policy"`
	SourceExpressionSHA     string  `json:"source_expression_sha256"`
	Expression              string  `json:"expression"`
	OriginalGroupRatio      float64 `json:"original_group_ratio"`
	EffectiveGroupRatio     float64 `json:"effective_group_ratio"`
	QuotaPerUSD             string  `json:"quota_per_usd"`
	CNYPerUSD               string  `json:"cny_per_usd"`
	VendorCostSHA           string  `json:"vendor_cost_sha256"`
	MinimumMarginQuota      int     `json:"minimum_margin_quota"`
	MinimumSupplierMicroUSD int64   `json:"minimum_supplier_micro_usd"`
	BillingTime             int64   `json:"billing_time"`
}

// Vendor credits are the supplier's whole-order monetary usage, not an image,
// duration or batch multiplier. The user's expression is still the only tariff.
type MediaGenerationVendorCost struct {
	SchemaVersion     int    `json:"schema_version"`
	Unit              string `json:"unit"`
	PerUSD            string `json:"per_usd"`
	MaximumCredits    string `json:"maximum_credits"`
	QuoteSHA256       string `json:"quote_sha256"`
	BalanceRateSHA256 string `json:"balance_rate_sha256"`
}

type MediaGenerationQuoteReply struct {
	QuoteID           string                   `json:"quote_id"`
	ClientOperationID string                   `json:"client_operation_id"`
	RequestSHA256     string                   `json:"request_sha256"`
	Model             string                   `json:"model"`
	ModelVersion      string                   `json:"model_version"`
	Intent            ycapi.MediaRuntimeIntent `json:"intent"`
	Parameters        map[string]any           `json:"parameters"`
	Assets            map[string][]string      `json:"assets"`
	RetailCNY         string                   `json:"retail_cny"`
	ExpiresAt         int64                    `json:"expires_at"`
	OperationState    string                   `json:"operation_state"`
	Batch             *MediaGenerationBatch    `json:"batch,omitempty"`
}

func MediaGenerationDigest(v any) string {
	raw, _ := common.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Configuration versions authorize execution, not a second user operation.
// Everything that expresses the caller's content/material intent stays hashed.
func MediaGenerationRequestDigest(request MediaGenerationRequest) string {
	request.ModelVersion = ""
	return MediaGenerationDigest(request)
}
func mediaGenerationContractSHA(contract ycapi.MediaContract) string {
	return MediaGenerationDigest(contract)
}

func mediaGenerationRecord(name string) (model.PublishedModelConfiguration, ycapi.MediaContract, error) {
	records, err := model.CurrentPublishedModelConfigurations()
	if err != nil {
		return model.PublishedModelConfiguration{}, ycapi.MediaContract{}, err
	}
	record, ok := records[name]
	contract, err := validateMediaGenerationRecord(name, record, ok)
	return record, contract, err
}

func validateMediaGenerationRecord(name string, record model.PublishedModelConfiguration, exists bool) (ycapi.MediaContract, error) {
	contract, known := model.ModelMediaExecutionContract(record.Definition)
	if !exists || !known || contract.ID != name || !record.Definition.Enabled || record.Definition.MediaExecution == nil || !contract.Available || model.ValidateModelMediaExecutionConfiguration(record.Definition) != nil || record.Definition.MediaExecution.ContractSHA256 != mediaGenerationContractSHA(contract) {
		return contract, errors.New("model_not_available")
	}
	return contract, nil
}

// resolveMediaTaskPrice never treats a shared model's chat price as a task price.
func resolveMediaTaskPrice(name string) (string, bool) {
	plugin, ok := jsplugin.DefaultRegistry.Get("ycapi")
	if !ok {
		return "", false
	}
	expression, overridden, configured := billing_setting.ResolveTaskBillingExpr("ycapi", name, name)
	return expression, configured && billing_setting.TaskPriceExpr(expression, overridden, plugin.Meta.RelaysModel(name))
}

func MediaGenerationModels(c *gin.Context) ([]map[string]any, error) {
	records, err := model.CurrentPublishedModelConfigurations()
	if err != nil {
		return nil, err
	}
	group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	groups := []string{group}
	if group == "auto" {
		groups = GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup))
	}
	return mediaGenerationModelsForRecords(c, records, groups, group)
}

// This advisory legacy marker is derived from the same qualified native
// projection as the authenticated catalog. It grants no new execution rights.
func MediaGenerationPreferredLegacyModels(c *gin.Context, records map[string]model.PublishedModelConfiguration, groups []string, versions map[string]string) (map[string]bool, error) {
	entries, err := mediaGenerationModelsForRecords(c, records, groups, "auto", versions)
	if err != nil {
		return nil, err
	}
	result := make(map[string]bool, len(entries))
	for _, entry := range entries {
		result[entry["id"].(string)] = true
	}
	return result, nil
}

func mediaGenerationModelsForRecords(c *gin.Context, records map[string]model.PublishedModelConfiguration, groups []string, group string, capturedVersions ...map[string]string) ([]map[string]any, error) {
	if len(records) == 0 {
		return []map[string]any{}, nil
	}
	plugin, pluginReady := jsplugin.DefaultRegistry.Get("ycapi")
	if !pluginReady || !slices.Contains([]string{"1.0.4", "1.0.5", "1.0.6", "1.0.7", "1.0.8", "1.0.9", "1.0.10"}, plugin.Meta.Version) {
		return []map[string]any{}, nil
	}
	// A single request-local read replaces one Count per candidate route when
	// the optional in-memory channel cache is disabled. No credentials are read.
	routeEnabled := model.IsChannelEnabledForGroupModel
	if !common.MemoryCacheEnabled {
		abilities, err := model.GetAllEnableAbilityWithChannels()
		if err != nil {
			return nil, err
		}
		type routeKey struct {
			group, model string
			channel      int
		}
		enabled := make(map[routeKey]bool, len(abilities))
		for _, a := range abilities {
			enabled[routeKey{a.Group, a.Model, a.ChannelId}] = true
		}
		routeEnabled = func(g, name string, channel int) bool {
			return enabled[routeKey{g, name, channel}] || enabled[routeKey{g, ratio_setting.RoutingMatchModelName(name), channel}]
		}
	}
	var versions map[string]string
	if len(capturedVersions) == 1 {
		versions = capturedVersions[0]
	} else {
		versions = model.ModelExecutionConfigurationVersions(records)
	}
	models := []map[string]any{}
	for id, record := range records {
		contract, e := validateMediaGenerationRecord(id, record, true)
		if e != nil || versions[id] == "" {
			continue
		}
		expression, priced := resolveMediaTaskPrice(id)
		usageSchema, _ := plugin.Meta.UsageForModels(id)
		if !priced || !billing_setting.TaskExprCompatible(expression, usageSchema) || !mediaGenerationBatchPriceConfigured(record.Definition, contract, expression) {
			continue
		}
		if common.GetContextKeyBool(c, constant.ContextKeyTokenModelLimitEnabled) {
			limits, _ := common.GetContextKeyType[map[string]bool](c, constant.ContextKeyTokenModelLimit)
			if !limits[id] {
				continue
			}
		}
		allowed := false
		for _, r := range record.Definition.Routes {
			if r.Enabled && slices.Contains(groups, r.Group) && routeEnabled(r.Group, id, r.ChannelID) {
				allowed = true
				break
			}
		}
		if !allowed {
			continue
		}
		maximum := mediaGenerationBatchMaximum(record.Definition, contract, expression)
		batchClient := MediaGenerationBatchClientSupported(c)
		if !batchClient {
			maximum = 1
		}
		if contract.Kind == "image" && !mediaGenerationWholeOrderBatch(record.Definition) {
			maximum = 0 // Existing image configurations retain their native range.
		}
		schema, e := mediaGenerationConfiguredSchema(contract, mediaGenerationNativeControls(record.Definition), maximum)
		if e != nil {
			continue
		}
		fields, e := mediaGenerationCatalogAssetFields(contract, schema)
		if e != nil {
			continue
		}
		intents := mediaGenerationCatalogIntents(contract.Kind, record.Definition.MediaExecution.Intents, fields)
		if len(intents) == 0 {
			continue
		}
		var publicPricing map[string]any
		if group != "auto" {
			if pricing, pricingErr := mediaGenerationSpecificationPricing(record.Definition, contract, expression, GetUserGroupRatio(common.GetContextKeyString(c, constant.ContextKeyUserGroup), group), c.GetHeader("X-Yunshu-Media-Pricing-Version") == "2"); pricingErr == nil && pricing != nil {
				publicPricing = pricing
			}
		}
		entry := mediaGenerationCatalogEntry(record.Definition, contract, versions[id], schema, fields, intents, publicPricing)
		if entry == nil {
			continue
		}
		if batchClient {
			if quantity := mediaGenerationClientQuantity(c, record.Definition, contract, expression); quantity != nil {
				entry["quantity"] = quantity
			}
		}
		models = append(models, entry)
	}
	slices.SortFunc(models, func(a, b map[string]any) int { return strings.Compare(a["id"].(string), b["id"].(string)) })
	return models, nil
}

func mediaGenerationDisplayName(name string, contract ycapi.MediaContract, fields, intents []map[string]any) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = map[string]string{"image": "图片模型", "video": "视频模型"}[contract.Kind]
	}
	qualified, material := map[string]bool{}, map[string]bool{}
	for _, intent := range intents {
		if id, ok := intent["id"].(string); ok {
			qualified[id] = true
		}
	}
	for _, field := range fields {
		if kind, ok := field["media_kind"].(string); ok {
			material[kind] = true
		}
	}
	imageGeneration := material["image"] && (qualified["reference"] || qualified["frames"])
	label := ""
	if contract.Kind == "image" {
		switch {
		case qualified["text"] && material["image"] && (qualified["reference"] || qualified["transform"]):
			label = "图生图都可"
		case qualified["text"]:
			label = "只文生图"
		case material["image"] && (qualified["reference"] || qualified["transform"]):
			label = "图片编辑"
		}
	} else if contract.Kind == "video" {
		switch {
		case contract.NativeID == "kling-v3-motion-control" && qualified["transform"] && material["image"] && material["video"]:
			label = "动作复刻"
		case contract.NativeID == "kling-avatar" && qualified["transform"] && material["image"] && material["audio"]:
			label = "数字人视频"
		case slices.Contains([]string{"kling-lip-sync", "minimax-h3-lipsync"}, contract.NativeID) && qualified["transform"] && material["audio"] && (material["image"] || material["video"]):
			label = "口型同步"
		case qualified["text"] && imageGeneration:
			label = "文生／图生视频"
		case imageGeneration:
			label = "图生视频"
		case qualified["text"] && material["video"] && qualified["transform"]:
			label = "文生／视频编辑"
		case material["video"] && qualified["transform"]:
			label = "视频编辑／复刻"
		case qualified["text"] && material["video"] && qualified["reference"]:
			label = "文生／视频参考"
		case qualified["text"]:
			label = "只文生视频"
		}
	}
	if label == "" || strings.Contains(name, label) {
		return name
	}
	return name + "（" + label + "）"
}

func mediaGenerationCatalogAssetFields(contract ycapi.MediaContract, schema map[string]any) ([]map[string]any, error) {
	properties := schema["properties"].(map[string]any)
	rawFields, err := ycapi.AssetFields(contract)
	if err != nil {
		return nil, err
	}
	fields := []map[string]any{}
	for _, f := range rawFields {
		declaration, present := properties[f.Name].(map[string]any)
		if !present {
			continue
		}
		maximum, minimum := 64, f.Minimum
		if f.Maximum != nil {
			maximum = *f.Maximum
		}
		if bound, exists := declaration["maxItems"].(float64); exists {
			maximum = min(maximum, int(bound))
		}
		if bound, exists := declaration["minItems"].(float64); exists {
			minimum = max(minimum, int(bound))
		}
		if slices.Contains(anySlice(schema["required"]), any(f.Name)) {
			minimum = max(minimum, 1)
		}
		if maximum < 1 {
			continue
		}
		if minimum > maximum {
			return nil, errors.New("configured media asset bounds unavailable")
		}
		mimes := f.MIMETypes
		if len(mimes) == 0 {
			mimes = map[string][]string{"image": {"image/png", "image/jpeg", "image/webp", "image/gif"}, "video": {"video/mp4", "video/webm"}, "audio": {"audio/mpeg", "audio/wav", "audio/mp4"}}[f.MediaKind]
		}
		fields = append(fields, map[string]any{"name": f.Name, "media_kind": f.MediaKind, "native_shape": f.Shape, "min_items": minimum, "max_items": maximum, "mime_types": mimes, "constraints": contract.Parameters[f.Name].Native})
	}
	return fields, nil
}

func mediaGenerationCatalogIntents(kind string, configured []string, fields []map[string]any) []map[string]any {
	intents := []map[string]any{}
	for _, intent := range configured {
		if intent != "text" && len(fields) == 0 || intent == "frames" && kind != "video" {
			continue
		}
		intents = append(intents, map[string]any{"id": intent, "label": map[string]string{"text": "文字生成", "reference": "参考素材生成", "frames": "首尾帧／关键帧", "transform": "素材编辑／复刻"}[intent], "requires_assets": intent != "text"})
	}
	return intents
}

// Existing administrator controls restrict the native contract. Native field
// names and wire types stay unchanged; controls cannot grant a new protocol.
func mediaGenerationControlField(contract ycapi.MediaContract, name string) string {
	if _, exists := contract.Parameters[name]; exists {
		return name
	}
	aliases := map[string][]string{
		"seconds": {"duration"}, "duration": {"seconds"},
		"n": {"image_count", "count"}, "count": {"image_count", "n"}, "image_count": {"n", "count"},
		"ratio": {"aspect_ratio"}, "aspect_ratio": {"ratio"},
		"reference_images": {"images"}, "input_images": {"images"},
		"reference_videos": {"videos"}, "reference_audios": {"audios"},
	}
	for _, candidate := range aliases[name] {
		if _, exists := contract.Parameters[candidate]; exists {
			return candidate
		}
	}
	return ""
}

func validateMediaGenerationControls(contract ycapi.MediaContract, controls, params map[string]any) error {
	if controls == nil {
		return nil
	}
	values := map[string]any{}
	fields, _ := controls["properties"].(map[string]any)
	for name := range fields {
		native := mediaGenerationControlField(contract, name)
		if native == "" {
			return errors.New("invalid configured media control")
		}
		if value, exists := params[native]; exists {
			values[name] = value
		}
	}
	// The generic validator consumes JSON number/array shapes, including native
	// numeric enum strings. No reference is removed or shortened by validation.
	raw, err := common.Marshal(values)
	if err != nil || common.Unmarshal(raw, &values) != nil {
		return errors.New("invalid configured media control")
	}
	return model.ModelParameterValues(controls, values)
}

func mediaGenerationConfiguredSchema(contract ycapi.MediaContract, controls map[string]any, qualifiedMaximum ...int) (map[string]any, error) {
	schema, ok := ycapi.MediaContractSchemaFor(contract)
	if !ok {
		return nil, errors.New("model_not_available")
	}
	// Only a separately qualified billing/output/capacity policy may widen the
	// executable range. The supplier's declaration alone never grants execution.
	if contract.Kind == "video" || len(qualifiedMaximum) == 1 && qualifiedMaximum[0] > 0 {
		if count, exists := schema["properties"].(map[string]any)["count"].(map[string]any); exists {
			maximum := 1
			if len(qualifiedMaximum) == 1 && qualifiedMaximum[0] > 1 && qualifiedMaximum[0] <= 50 {
				maximum = qualifiedMaximum[0]
			}
			if native, ok := count["maximum"].(float64); ok {
				maximum = min(maximum, int(native))
			}
			count["maximum"] = float64(maximum)
		}
	}
	if controls == nil {
		return schema, nil
	}
	raw, err := common.Marshal(schema)
	if err != nil || common.Unmarshal(raw, &schema) != nil {
		return nil, errors.New("invalid media schema")
	}
	properties := schema["properties"].(map[string]any)
	configured, _ := controls["properties"].(map[string]any)
	for name, value := range configured {
		native := mediaGenerationControlField(contract, name)
		field, exists := properties[native].(map[string]any)
		if native == "" || !exists {
			return nil, errors.New("invalid configured media control")
		}
		if value == false {
			delete(properties, native)
			continue
		}
		control, valid := value.(map[string]any)
		if !valid {
			return nil, errors.New("invalid configured media control")
		}
		field, err = mediaGenerationNarrowField(field, control)
		if err != nil {
			return nil, err
		}
		if field["maxItems"] == float64(0) {
			delete(properties, native)
		} else {
			properties[native] = field
		}
	}
	// Top-level disabled controls leave no required or asset declaration behind.
	required := []any{}
	for _, list := range []any{schema["required"], controls["required"]} {
		for _, rawName := range anySlice(list) {
			name, _ := rawName.(string)
			if native := mediaGenerationControlField(contract, name); native != "" {
				name = native
			}
			if _, exists := properties[name]; exists && !slices.Contains(required, any(name)) {
				required = append(required, name)
			}
		}
	}
	schema["required"] = required
	assets := []any{}
	for _, rawAsset := range anySlice(schema["x-media-assets"]) {
		asset, _ := rawAsset.(map[string]any)
		field, present := properties[fmt.Sprint(asset["name"])].(map[string]any)
		if !present {
			continue
		}
		for property, key := range map[string]string{"minItems": "min", "maxItems": "max"} {
			if bound, exists := field[property]; exists {
				asset[key] = bound
			}
		}
		if slices.Contains(required, asset["name"]) {
			minimum, _ := asset["min"].(float64)
			asset["min"] = max(minimum, float64(1))
		}
		assets = append(assets, asset)
	}
	schema["x-media-assets"] = assets
	if alternatives, explicit := controls["oneOf"].([]any); explicit {
		branches := []any{}
		for _, rawBranch := range alternatives {
			branch, valid := rawBranch.(map[string]any)
			if !valid {
				return nil, errors.New("invalid configured media combination")
			}
			fields := map[string]any{}
			usable := true
			for name, value := range branch["properties"].(map[string]any) {
				native := mediaGenerationControlField(contract, name)
				if native == "" {
					return nil, errors.New("invalid configured media control")
				}
				field, present := properties[native].(map[string]any)
				if !present {
					continue
				}
				if value == false {
					fields[native] = false
					continue
				}
				control, valid := value.(map[string]any)
				if !valid {
					return nil, errors.New("invalid configured media combination")
				}
				narrowed, err := mediaGenerationNarrowField(field, control)
				if err != nil {
					usable = false
					break
				}
				fields[native] = narrowed
			}
			branchRequired := []any{}
			for _, rawName := range anySlice(branch["required"]) {
				name, _ := rawName.(string)
				name = mediaGenerationControlField(contract, name)
				if _, present := properties[name]; !present || fields[name] == false {
					usable = false
					break
				}
				branchRequired = append(branchRequired, name)
			}
			if usable {
				branches = append(branches, map[string]any{"type": "object", "properties": fields, "required": branchRequired})
			}
		}
		if len(branches) == 0 {
			return nil, errors.New("configured media combinations unavailable")
		}
		schema["oneOf"] = branches
	}
	return schema, nil
}

// A configured field intersects the native menu/range; it never changes the
// provider's value type, and invalid constants cannot manufacture a new option.
func mediaGenerationNarrowField(native, control map[string]any) (map[string]any, error) {
	field := map[string]any{}
	for key, value := range native {
		field[key] = value
	}
	convert := func(value any) any {
		if native["type"] == "string" {
			return fmt.Sprint(value)
		}
		return value
	}
	allowed := func(declaration map[string]any, value any) bool {
		value = convert(value)
		if native["type"] == "integer" {
			number, valid := value.(float64)
			if !valid || math.IsNaN(number) || math.IsInf(number, 0) || math.Trunc(number) != number {
				return false
			}
		}
		if native["type"] == "boolean" {
			if _, valid := value.(bool); !valid {
				return false
			}
		}
		if constant, exists := declaration["const"]; exists && !reflect.DeepEqual(value, convert(constant)) {
			return false
		}
		if menu, exists := declaration["enum"].([]any); exists && !slices.ContainsFunc(menu, func(item any) bool { return reflect.DeepEqual(value, convert(item)) }) {
			return false
		}
		if number, err := strconv.ParseFloat(fmt.Sprint(value), 64); err == nil {
			if minimum, exists := declaration["minimum"].(float64); exists && number < minimum {
				return false
			}
			if maximum, exists := declaration["maximum"].(float64); exists && number > maximum {
				return false
			}
		}
		return true
	}
	for _, bound := range []string{"minimum", "minItems", "maximum", "maxItems"} {
		if native["type"] == "string" && (bound == "minimum" || bound == "maximum") {
			continue
		}
		if number, exists := control[bound].(float64); exists {
			old, bounded := field[bound].(float64)
			if !bounded || strings.HasPrefix(bound, "min") && number > old || strings.HasPrefix(bound, "max") && number < old {
				field[bound] = number
			}
		}
	}
	for _, bounds := range [][2]string{{"minimum", "maximum"}, {"minItems", "maxItems"}} {
		minimum, lower := field[bounds[0]].(float64)
		maximum, upper := field[bounds[1]].(float64)
		if lower && upper && minimum > maximum {
			return nil, errors.New("configured media bounds unavailable")
		}
	}
	if constant, exists := control["const"]; exists {
		constant = convert(constant)
		if !allowed(native, constant) || !allowed(control, constant) {
			return nil, errors.New("configured media constant unavailable")
		}
		field["const"], field["enum"] = constant, []any{constant}
	} else {
		menu, nativeMenu := native["enum"].([]any)
		if !nativeMenu {
			menu, _ = control["enum"].([]any)
		}
		if menu != nil {
			choices := []any{}
			for _, option := range menu {
				if allowed(native, option) && allowed(control, option) {
					choices = append(choices, convert(option))
				}
			}
			if len(choices) == 0 {
				return nil, errors.New("configured media choices unavailable")
			}
			field["enum"] = choices
		}
	}
	if value, exists := control["default"]; exists {
		if !allowed(field, value) || !allowed(control, value) {
			return nil, errors.New("configured media default unavailable")
		}
		field["default"] = convert(value)
	} else if value, exists := field["default"]; exists && (!allowed(field, value) || !allowed(control, value)) {
		delete(field, "default")
	}
	return field, nil
}

func anySlice(value any) []any {
	items, _ := value.([]any)
	return items
}

func LookupMediaGenerationOperation(ctx context.Context, db *gorm.DB, a MediaGenerationActor, opID string) (*model.MediaGenerationQuote, error) {
	key, err := model.MediaGenerationOperationKey(model.MediaGenerationQuoteBinding{UserID: a.UserID, TokenID: a.TokenID, OwnerDigest: a.OwnerDigest, ClientOpID: opID})
	if err != nil {
		return nil, err
	}
	var quote model.MediaGenerationQuote
	if err := db.WithContext(ctx).Where("operation_key = ? AND user_id = ? AND token_id = ? AND owner_digest = ?", key, a.UserID, a.TokenID, a.OwnerDigest).Take(&quote).Error; err != nil {
		return nil, err
	}
	return &quote, nil
}
func MediaGenerationBinding(q *model.MediaGenerationQuote) model.MediaGenerationQuoteBinding {
	return model.MediaGenerationQuoteBinding{QuoteID: q.QuoteID, OperationKey: q.OperationKey, UserID: q.UserID, TokenID: q.TokenID, OwnerDigest: q.OwnerDigest, ClientOpID: q.ClientOpID, RequestSHA256: q.RequestSHA256, MaterialSHA256: q.MaterialSHA256}
}
func MediaGenerationQuoteProjection(q *model.MediaGenerationQuote) (MediaGenerationQuoteReply, error) {
	var frozen MediaGenerationFrozen
	if q == nil || common.UnmarshalJsonStr(string(q.UsageFactsJSON), &frozen) != nil || frozen.Request.Model != q.Model {
		return MediaGenerationQuoteReply{}, errors.New("quote unavailable")
	}
	state := "quoted"
	if q.TaskID != "" {
		state = "accepted"
	}
	publicParams := map[string]any{}
	for key, value := range frozen.Parameters {
		publicParams[key] = value
	}
	// An accepted operation retains its original material roles even if a newer
	// declaration removes them. Only opaque asset IDs belong in the public view.
	for field := range frozen.Request.Assets {
		delete(publicParams, field)
	}
	for _, contract := range ycapi.RegisteredMediaContracts(q.Model) {
		if fields, fieldErr := ycapi.AssetFields(contract); fieldErr == nil {
			for _, field := range fields {
				delete(publicParams, field.Name)
			}
		} else {
			return MediaGenerationQuoteReply{}, fieldErr
		}
	}
	return MediaGenerationQuoteReply{QuoteID: q.QuoteID, ClientOperationID: q.ClientOpID, RequestSHA256: q.RequestSHA256, Model: q.Model, ModelVersion: q.ModelConfigVersion, Intent: frozen.Request.Intent, Parameters: publicParams, Assets: frozen.Request.Assets, RetailCNY: q.RetailCNY, ExpiresAt: q.ExpiresAt, OperationState: state, Batch: frozen.Batch}, nil
}

func MediaGenerationRouteFromContext(c *gin.Context) (MediaNativeRoute, error) {
	route := MediaNativeRoute{ChannelID: common.GetContextKeyInt(c, constant.ContextKeyChannelId), BaseURL: common.GetContextKeyString(c, constant.ContextKeyChannelBaseUrl), Credential: common.GetContextKeyString(c, constant.ContextKeyChannelKey)}
	channel, err := model.GetChannelById(route.ChannelID, true)
	if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled || channel.Type != constant.ChannelTypeTaskPlugin || channel.GetSetting().TaskPluginKey != "ycapi" || channel.GetBaseURL() != route.BaseURL {
		return route, errors.New("model_not_available")
	}
	route.Settings = channel.GetSetting()
	route.CredentialDigest = common.GenerateHMAC("media-v2-key:" + route.Credential)
	route.ConfigHash = MediaGenerationDigest([]any{channel.Type, channel.BaseURL, channel.Group, channel.Models, channel.Setting, channel.OtherSettings, channel.ModelMapping, channel.ParamOverride, channel.HeaderOverride})
	if channel.ParamOverride != nil && *channel.ParamOverride != "" && *channel.ParamOverride != "{}" || channel.HeaderOverride != nil && *channel.HeaderOverride != "" && *channel.HeaderOverride != "{}" {
		return route, errors.New("media route override cannot be quoted")
	}
	if _, err = mediaNativeHTTPClient(route); err != nil {
		return route, err
	}
	return route, nil
}

func QuoteMediaGeneration(c *gin.Context, request MediaGenerationRequest) (*model.MediaGenerationQuote, error) {
	a, err := MediaGenerationActorFromContext(c)
	if err != nil {
		return nil, err
	}
	if request.Parameters == nil {
		request.Parameters = map[string]any{}
	}
	if request.Assets == nil {
		request.Assets = map[string][]string{}
	}
	requestSHA := MediaGenerationRequestDigest(request)
	old, err := LookupMediaGenerationOperation(c.Request.Context(), model.DB, a, request.ClientOperationID)
	if err == nil {
		if old.RequestSHA256 != requestSHA {
			return nil, model.ErrMediaGenerationQuoteConflict
		}
		if old.TaskID != "" {
			return old, nil
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	record, contract, err := mediaGenerationRecord(request.Model)
	if err != nil {
		return nil, err
	}
	version := model.ModelExecutionConfigurationVersion(request.Model, record)
	if request.ModelVersion != version {
		return nil, errors.New("model_version_changed")
	}
	if err = validateMediaGenerationReviewedSpecification(record.Definition, contract, request.Parameters, request.Assets); err != nil {
		return nil, err
	}
	if !slices.Contains(record.Definition.MediaExecution.Intents, string(request.Intent)) {
		return nil, errors.New("invalid_parameters")
	}
	expr, priced := resolveMediaTaskPrice(request.Model)
	if !priced {
		return nil, errors.New("model_price_unavailable")
	}
	// Receipt-first recovery above remains independent of today's qualification.
	// New rules also guard cached quotes that have never been accepted.
	if err = ycapi.ValidateMediaParameterConditions(contract, request.Parameters); err != nil {
		return nil, err
	}
	if err = validateMediaGenerationBatchRequest(record.Definition, contract, request.Parameters, expr); err != nil {
		return nil, err
	}
	batchClient := MediaGenerationBatchClientSupported(c)
	if count, _ := request.Parameters["count"].(float64); (contract.Kind == "video" || mediaGenerationWholeOrderBatch(record.Definition)) && count > 1 && !batchClient {
		return nil, ErrMediaBatchClientUnsupported
	}
	route, err := MediaGenerationRouteFromContext(c)
	if err != nil {
		return nil, err
	}
	explicitRequote := c.GetHeader(MediaGenerationRequoteHeader) == "1"
	if old != nil && !explicitRequote && old.ExpiresAt > time.Now().Unix() && old.ModelConfigVersion == version && old.ChannelConfigHash == route.ConfigHash && old.CredentialDigest == route.CredentialDigest {
		var retained MediaGenerationFrozen
		if common.UnmarshalJsonStr(string(old.UsageFactsJSON), &retained) != nil {
			return nil, errors.New("quote unavailable")
		}
		if err = validateMediaGenerationFrozenSemantics(old, contract, retained); err != nil {
			return nil, err
		}
		if err = validateMediaGenerationStrictQuote(old, retained, expr); err != nil {
			return nil, err
		}
		if retained.StrictMargin.OriginalGroupRatio != GetUserGroupRatio(common.GetContextKeyString(c, constant.ContextKeyUserGroup), old.UsingGroup) {
			return nil, errors.New("quote_changed")
		}
		if err = validateMediaGenerationVendorCost(retained, expr); err != nil {
			return nil, err
		}
		if err = validateMediaGenerationReviewedSpecification(record.Definition, contract, retained.Parameters, retained.Request.Assets); err != nil {
			return nil, err
		}
		if err = ycapi.ValidateMediaParameterConditions(contract, retained.Parameters); err != nil {
			return nil, err
		}
		if err = validateMediaGenerationBatchRequest(record.Definition, contract, retained.Parameters, expr); err != nil {
			return nil, err
		}
		if retained.Batch != nil && !batchClient {
			return nil, ErrMediaBatchClientUnsupported
		}
		return old, nil
	}
	bindings, err := ReadMediaGenerationAssets(c.Request.Context(), model.DB, a, request.Model, request.Assets, contract)
	if err != nil {
		return nil, err
	}
	materialSHA := MediaGenerationDigest(bindings)
	maximum := mediaGenerationBatchMaximum(record.Definition, contract, expr)
	normalized, metadata, err := prepareMediaNativeParameters(c.Request.Context(), model.DB, route, request.Model, request.Parameters, record.Definition, bindings, request.Intent, expr, batchClient)
	if err != nil {
		return nil, err
	}
	scheduler := mediaGenerationUsesScheduler(record.Definition)
	shapeLane := record.Definition.MediaExecution.LaneID
	if scheduler {
		shapeLane = "local-validation-only" // Pure shape projection; never sent as a supplier lane.
	}
	native, err := ycapi.BuildMediaRuntimeRequestFor(contract, normalized, shapeLane, "quote-not-a-generation", request.Intent, maximum)
	if err != nil {
		return nil, err
	}
	facts := mediaGenerationUsage(contract, normalized, metadata, request.Intent)
	quotedOutputDuration := ""
	if contract.Kind == "video" && normalized["duration"] == nil && normalized["seconds"] == nil {
		seconds, err := mediaGenerationVideoOutputSeconds(normalized, facts)
		if err != nil {
			return nil, err
		}
		quotedOutputDuration = seconds.String()
	}
	// The account quote is a free operation. It validates this exact native
	// selection and its real material quantities before any task or wallet exists.
	estimateParams, err := mediaGenerationEstimateParameters(contract, native.Params, bindings, facts)
	if err != nil {
		return nil, err
	}
	estimateRequest := map[string]any{"model": contract.NativeID, "modality": contract.Kind, "params": estimateParams, "include_all_channels": true}
	if !scheduler {
		estimateRequest["pinned_lane_id"] = native.LaneID
	}
	estimate, err := mediaNativeJSON(c.Request.Context(), route, "/v1/pricing-estimate", estimateRequest)
	if err != nil {
		return nil, err
	}
	laneSelectionSHA, supplierQuoteCount := "", 1
	if scheduler {
		native.LaneID, err = mediaGenerationSchedulerLane(contract, estimate)
		if err != nil {
			return nil, err
		}
		if err = validateMediaGenerationQuoteSemantics(contract, native.Params, estimate, facts); err != nil {
			return nil, err
		}
		laneSelectionSHA = MediaGenerationDigest(estimate)
		// The discovery maximum includes expensive alternative lanes. Quote
		// this exact head once more before showing or reserving its real bound.
		estimateRequest["pinned_lane_id"] = native.LaneID
		estimate, err = mediaNativeJSON(c.Request.Context(), route, "/v1/pricing-estimate", estimateRequest)
		if err != nil {
			return nil, err
		}
		supplierQuoteCount = 2
		if err = mediaGenerationVerifyPinnedEstimate(contract, native.LaneID, estimate); err != nil {
			return nil, err
		}
	}
	if err = validateMediaGenerationQuoteSemantics(contract, native.Params, estimate, facts); err != nil {
		return nil, err
	}
	cost, err := mediaGenerationNativeCost(estimate, native.LaneID, true)
	if err != nil {
		return nil, ErrMediaPricePolicyUnavailable
	}
	native.ClientRequestID = "free-validate-" + request.ClientOperationID
	dryRunSHA, err := VerifyMediaNativeDryRun(c.Request.Context(), route, native, metadata, contract)
	if err != nil {
		return nil, err
	}
	// A retail branch need not use the monetary fact, but every new sale
	// requires an independently bounded supplier unit and conversion.
	if err := validateMediaGenerationVendorExpression(expr); err != nil {
		return nil, ErrMediaPricePolicyUnavailable
	}
	rate, err := mediaGenerationVendorCreditRate(c.Request.Context(), route)
	if err != nil {
		return nil, ErrMediaPricePolicyUnavailable
	}
	vendorCost, err := mediaGenerationVendorQuote(estimate, native.LaneID, rate)
	if err != nil {
		return nil, ErrMediaPricePolicyUnavailable
	}
	maximumCredits, _ := decimal.NewFromString(vendorCost.MaximumCredits)
	facts["vendor_credits"] = maximumCredits.InexactFloat64()
	plugin, ok := jsplugin.DefaultRegistry.Get("ycapi")
	if !ok || !slices.Contains([]string{"1.0.4", "1.0.5", "1.0.6", "1.0.7", "1.0.8", "1.0.9", "1.0.10"}, plugin.Meta.Version) || vendorCost != nil && !slices.Contains([]string{"1.0.5", "1.0.6", "1.0.7", "1.0.8", "1.0.9", "1.0.10"}, plugin.Meta.Version) {
		return nil, errors.New("media runtime unavailable")
	}
	schema, _ := plugin.Meta.UsageForModels(request.Model)
	if !billing_setting.TaskExprCompatible(expr, schema) {
		return nil, errors.New("model_price_unavailable")
	}
	batch, err := mediaGenerationBatchUsage(record.Definition, contract, normalized, facts, expr)
	if err != nil {
		return nil, err
	}
	if batch != nil && !batchClient {
		// Single-output callers keep their legacy delivery projection. Any
		// normalized multi-output request was already rejected before uploads.
		if batch.RequestedOutputCount > 1 {
			return nil, ErrMediaBatchClientUnsupported
		}
		batch = nil
	}
	usingGroup := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	ratio := GetUserGroupRatio(common.GetContextKeyString(c, constant.ContextKeyUserGroup), usingGroup)
	policy, quota, retail, err := buildMediaGenerationStrictMargin(expr, facts, ratio, vendorCost)
	if err != nil {
		return nil, ErrMediaPricePolicyUnavailable
	}
	creditRate, _ := decimal.NewFromString(vendorCost.PerUSD)
	fx, _ := decimal.NewFromString(policy.CNYPerUSD)
	cost = maximumCredits.Mul(fx).DivRound(creditRate, 24)
	policySHA := MediaGenerationDigest(policy)
	pricingVersion := mediaGenerationStrictPricingVersion(policy)
	frozen := MediaGenerationFrozen{Request: request, Parameters: normalized, Facts: facts, CostCNY: cost.String(), DryRunSHA256: dryRunSHA, RetailPolicySHA256: policySHA, NativeSpecificationSHA256: mediaGenerationNativeSpecificationSHA(contract, native.LaneID, normalized, facts, cost.String(), quotedOutputDuration, vendorCost), Batch: batch, VendorCost: vendorCost, LaneSelectionSHA256: laneSelectionSHA, SupplierQuoteCount: supplierQuoteCount, QuotedOutputSeconds: quotedOutputDuration, StrictMargin: policy}
	if err = validateMediaGenerationVendorCost(frozen, expr); err != nil {
		return nil, ErrMediaPricePolicyUnavailable
	}
	rawFacts, _ := common.Marshal(frozen)
	rawParams, _ := common.Marshal(normalized)
	candidate := &model.MediaGenerationQuote{QuoteID: "mgq_" + uuid.NewString(), UserID: a.UserID, TokenID: a.TokenID, OwnerDigest: a.OwnerDigest, ClientOpID: request.ClientOperationID, RequestSHA256: requestSHA, MaterialSHA256: materialSHA, Model: request.Model, Kind: contract.Kind, ChannelID: route.ChannelID, UsingGroup: usingGroup, CredentialDigest: route.CredentialDigest, ChannelConfigHash: route.ConfigHash, ModelConfigVersion: version, PricingVersion: pricingVersion, PluginKey: "ycapi", PluginVersion: plugin.Meta.Version, PluginSourceHash: plugin.SourceHash, SupplierLane: native.LaneID, NativeParamsJSON: model.LongText(rawParams), UsageFactsJSON: model.LongText(rawFacts), CostCNY: cost.String(), RetailCNY: retail.String(), ReserveQuota: int64(quota), ExpiresAt: time.Now().Add(2 * time.Minute).Unix()}
	// No price/default version may change while this request was quoted.
	records, err := model.CurrentPublishedModelConfigurations()
	if err != nil || model.ModelExecutionConfigurationVersion(request.Model, records[request.Model]) != version {
		return nil, errors.New("model_version_changed")
	}
	store := model.MediaGenerationQuoteStore{DB: model.DB}
	if old != nil {
		return store.RenewUnboundQuote(c.Request.Context(), MediaGenerationBinding(old), old.ExpiresAt, candidate, explicitRequote)
	}
	return store.SaveQuote(c.Request.Context(), candidate)
}

// mediaGenerationEstimateParameters projects verified material measurements for
// the free pricing API without changing the native generation request.
func mediaGenerationEstimateParameters(contract ycapi.MediaContract, params map[string]any, bindings map[string][]model.MediaGenerationAsset, facts map[string]any) (map[string]any, error) {
	estimate := maps.Clone(params)
	if estimate == nil {
		estimate = map[string]any{}
	}
	var videoSeconds, audioSeconds float64
	var videoCount, audioCount int
	for _, assets := range bindings {
		for _, asset := range assets {
			switch asset.Kind {
			case "video":
				videoCount++
				videoSeconds += asset.DurationSeconds
			case "audio":
				audioCount++
				audioSeconds += asset.DurationSeconds
			}
		}
	}
	if videoSeconds > 0 {
		estimate["video_total_duration_sec"] = videoSeconds
	}
	if contract.Kind == "video" && contract.NativeID == "kling-avatar" && params["mode"] == "avatar" && params["duration"] == nil && params["seconds"] == nil {
		seconds, err := mediaGenerationVideoOutputSeconds(params, facts)
		measured, measuredErr := mediaGenerationSemanticNumber(audioSeconds)
		videoFact, videoErr := mediaGenerationSemanticNumber(facts["input_video_seconds"])
		if err != nil || measuredErr != nil || videoErr != nil || !videoFact.IsZero() || videoCount != 0 || audioCount != 1 || !seconds.Equal(measured) {
			return nil, errors.New("native parameters changed")
		}
		// Avatar output follows the verified audio. The free pricing API otherwise
		// prices its default 5s; this hint must never enter native.Params.
		estimate["duration"] = audioSeconds
	}
	return estimate, nil
}

// The quote must describe the same native selection that was sent. A supplier
// may return HTTP 200 for a different supported duration or material selection;
// that is a rejected quote, never permission to adjust the user's operation.
func validateMediaGenerationQuoteSemantics(contract ycapi.MediaContract, params, response, facts map[string]any) error {
	if data, ok := response["data"].(map[string]any); ok {
		response = data
	}
	if raw, exists := response["param_adjustments"]; exists && raw != nil {
		adjustments, ok := raw.([]any)
		if !ok {
			return errors.New("native parameters changed")
		}
		for _, raw := range adjustments {
			adjustment, ok := raw.(map[string]any)
			if !ok {
				return errors.New("native parameters changed")
			}
			name, ok := adjustment["param"].(string)
			field, declared := mediaGenerationSemanticField(contract, name)
			expected, sent := params[name]
			applied, appliedKnown := adjustment["applied"]
			if !ok || !declared || !sent || !appliedKnown || !mediaGenerationSemanticParameterEqual(name, field, expected, applied) {
				return errors.New("native parameters changed")
			}
			if requested, known := adjustment["requested"]; known && requested != nil && !mediaGenerationSemanticParameterEqual(name, field, expected, requested) {
				return errors.New("native parameters changed")
			}
		}
	}
	if contract.Kind == "video" {
		expected, err := mediaGenerationVideoOutputSeconds(params, facts)
		basis, _ := response["price_basis"].(map[string]any)
		actual, actualErr := mediaGenerationSemanticNumber(basis["output_duration_sec"])
		if err != nil || actualErr != nil || !actual.Equal(expected) {
			return errors.New("native parameters changed")
		}
	}
	for _, name := range []string{"params", "normalized_params", "effective_params", "resolved_params"} {
		raw, present := response[name]
		if !present || raw == nil {
			continue
		}
		resolved, ok := raw.(map[string]any)
		if !ok {
			return errors.New("native parameters changed")
		}
		for name, applied := range resolved {
			field, declared := mediaGenerationSemanticField(contract, name)
			expected, sent := params[name]
			if !declared || !sent || !mediaGenerationSemanticParameterEqual(name, field, expected, applied) {
				return errors.New("native parameters changed")
			}
		}
	}
	return nil
}

// Source-following video cards have no caller-selected duration. Only the
// locally probed source quantities may establish their output length; neither
// a supplier default nor an invented upstream parameter is a substitute.
func mediaGenerationVideoOutputSeconds(params, facts map[string]any) (decimal.Decimal, error) {
	for _, key := range []string{"duration", "seconds"} {
		if value, present := params[key]; present {
			seconds, err := mediaGenerationSemanticNumber(value)
			if err != nil || !seconds.IsPositive() || seconds.GreaterThan(decimal.NewFromInt(common.MaxTaskDurationSeconds)) {
				return decimal.Zero, errors.New("native parameters changed")
			}
			return seconds, nil
		}
	}
	seconds := decimal.Zero
	for _, key := range []string{"input_video_seconds", "input_audio_seconds"} {
		value, err := mediaGenerationSemanticNumber(facts[key])
		if err != nil || value.IsNegative() || value.GreaterThan(decimal.NewFromInt(common.MaxTaskDurationSeconds)) {
			return decimal.Zero, errors.New("native parameters changed")
		}
		if seconds.IsZero() {
			seconds = value
		}
	}
	if !seconds.IsPositive() {
		return decimal.Zero, errors.New("native parameters changed")
	}
	return seconds, nil
}

func mediaGenerationSemanticNumber(value any) (decimal.Decimal, error) {
	switch value.(type) {
	case string, float64, float32, int, int64, int32, uint, uint64, uint32:
		return decimal.NewFromString(fmt.Sprint(value))
	default:
		return decimal.Zero, errors.New("invalid native numeric parameter")
	}
}

func mediaGenerationSemanticField(contract ycapi.MediaContract, name string) (ycapi.MediaParameter, bool) {
	if field, declared := contract.Parameters[name]; declared {
		return field, true
	}
	// Generic prompt is declared by the shared projection for generative cards,
	// although it is not repeated in every supplier param_schema object.
	if name == "prompt" {
		if schema, ok := ycapi.MediaContractSchemaFor(contract); ok {
			if field, ok := schema["properties"].(map[string]any)[name].(map[string]any); ok && field["type"] == "string" {
				return ycapi.MediaParameter{Type: "string"}, true
			}
		}
	}
	return ycapi.MediaParameter{}, false
}

// This proof is created only after the native estimate's semantic check. It
// binds the reviewed request and price evidence without migrating old quotes.
func mediaGenerationNativeSpecificationSHA(contract ycapi.MediaContract, lane string, params, facts map[string]any, cost, quotedOutputDuration string, vendorCost ...*MediaGenerationVendorCost) string {
	values := []any{"native-quote-semantics-v1", mediaGenerationContractSHA(contract), lane, params, facts, cost}
	if len(vendorCost) > 0 && vendorCost[0] != nil {
		values = append(values, vendorCost[0])
	}
	if quotedOutputDuration != "" {
		values = append(values, []any{"quoted_output_duration_sec", quotedOutputDuration})
	}
	return MediaGenerationDigest(values)
}

// Numeric enum strings and JSON numbers may represent the same declared value.
// Strings such as mode/quality and ordered material arrays have no guessed
// aliases, case folding, truncation or reordering rule.
func mediaGenerationSemanticParameterEqual(name string, field ycapi.MediaParameter, expected, actual any) bool {
	if field.Type == "int" {
		a, aErr := mediaGenerationSemanticNumber(expected)
		b, bErr := mediaGenerationSemanticNumber(actual)
		return aErr == nil && bErr == nil && a.Equal(a.Truncate(0)) && b.Equal(b.Truncate(0)) && a.Equal(b)
	}
	if field.Type == "enum" && (name == "duration" || name == "seconds" || name == "count" || name == "n") {
		for _, declared := range field.Enum {
			if literal, literalErr := mediaGenerationSemanticNumber(declared); literalErr == nil {
				a, aErr := mediaGenerationSemanticNumber(expected)
				b, bErr := mediaGenerationSemanticNumber(actual)
				if aErr == nil && literal.Equal(a) {
					return bErr == nil && a.Equal(b)
				}
			}
		}
	}
	return MediaGenerationDigest(expected) == MediaGenerationDigest(actual)
}

// Rechecking an unaccepted quote never asks the provider to reconstruct it.
// The original caller's explicit fields and opaque material counts must still
// describe the frozen native request and the original duration usage fact.
func validateMediaGenerationFrozenSemantics(quote *model.MediaGenerationQuote, contract ycapi.MediaContract, frozen MediaGenerationFrozen) error {
	if frozen.Request.Model != quote.Model || MediaGenerationRequestDigest(frozen.Request) != quote.RequestSHA256 {
		return errors.New("quote unavailable")
	}
	if frozen.CostCNY != quote.CostCNY || frozen.NativeSpecificationSHA256 == "" || frozen.NativeSpecificationSHA256 != mediaGenerationNativeSpecificationSHA(contract, quote.SupplierLane, frozen.Parameters, frozen.Facts, frozen.CostCNY, frozen.QuotedOutputSeconds, frozen.VendorCost) {
		return errors.New("quote_changed")
	}
	for name, expected := range frozen.Request.Parameters {
		field, declared := mediaGenerationSemanticField(contract, name)
		actual, present := frozen.Parameters[name]
		if !declared || !present || !mediaGenerationSemanticParameterEqual(name, field, expected, actual) {
			return errors.New("native parameters changed")
		}
	}
	fields, err := ycapi.AssetFields(contract)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, field := range fields {
		known[field.Name] = true
		expected := len(frozen.Request.Assets[field.Name])
		actual := 0
		if value, present := frozen.Parameters[field.Name]; present {
			switch value := value.(type) {
			case string:
				if value != "" {
					actual = 1
				}
			case []any:
				actual = len(value)
			case []string:
				actual = len(value)
			default:
				return errors.New("native parameters changed")
			}
		}
		if actual != expected {
			return errors.New("native parameters changed")
		}
	}
	for name, refs := range frozen.Request.Assets {
		if !known[name] && len(refs) > 0 {
			return errors.New("native parameters changed")
		}
	}
	if contract.Kind == "video" {
		expected, err := mediaGenerationVideoOutputSeconds(frozen.Parameters, frozen.Facts)
		actual, actualErr := mediaGenerationSemanticNumber(frozen.Facts["seconds"])
		if err != nil || actualErr != nil || !actual.Equal(expected) {
			return errors.New("native parameters changed")
		}
		if frozen.Parameters["duration"] == nil && frozen.Parameters["seconds"] == nil {
			quoted, err := decimal.NewFromString(frozen.QuotedOutputSeconds)
			if err != nil || !quoted.Equal(expected) {
				return errors.New("quote_changed")
			}
		}
	}
	maximum := 1
	if frozen.Batch != nil {
		if !validMediaGenerationBatch(frozen.Batch) {
			return errors.New("quote_changed")
		}
		maximum = frozen.Batch.RequestedOutputCount
	}
	// The native builder owns scalar-versus-array material shapes. Compare its
	// pure projection, not the internal opaque-asset representation directly.
	native, err := ycapi.BuildMediaRuntimeRequestFor(contract, frozen.Parameters, quote.SupplierLane, "frozen-quote-verification", frozen.Request.Intent, maximum)
	if err != nil {
		return err
	}
	var retainedParams map[string]any
	if common.UnmarshalJsonStr(string(quote.NativeParamsJSON), &retainedParams) != nil {
		return errors.New("native parameters changed")
	}
	retainedNative, err := ycapi.BuildMediaRuntimeRequestFor(contract, retainedParams, quote.SupplierLane, "frozen-quote-verification", frozen.Request.Intent, maximum)
	if err != nil || MediaGenerationDigest(retainedNative.Params) != MediaGenerationDigest(native.Params) {
		return errors.New("native parameters changed")
	}
	return nil
}

func mediaGenerationNativeCost(response map[string]any, expectedLane string, allowVariable ...bool) (decimal.Decimal, error) {
	if data, ok := response["data"].(map[string]any); ok {
		response = data
	}
	if mode, _ := response["billing_mode"].(string); mode != "fixed_amount" && !(len(allowVariable) > 0 && allowVariable[0] && mode == "token_metered") {
		return decimal.Zero, errors.New("unsupported variable native meter")
	}
	heads := 0
	if channels, exists := response["channels"].([]any); exists {
		for _, raw := range channels {
			row, valid := raw.(map[string]any)
			if !valid {
				return decimal.Zero, errors.New("native route unavailable")
			}
			if head, _ := row["is_delivery_head"].(bool); head {
				heads++
				if row["lane"] != expectedLane {
					return decimal.Zero, errors.New("native route changed")
				}
			}
		}
	}
	if heads != 1 {
		return decimal.Zero, errors.New("native route unavailable")
	}
	value, ok := response["effective_total_rmb"]
	if !ok {
		return decimal.Zero, errors.New("native cost unavailable")
	}
	cost, err := decimal.NewFromString(fmt.Sprint(value))
	if err != nil || !cost.IsPositive() {
		return decimal.Zero, errors.New("native cost unavailable")
	}
	return cost, nil
}

// Only the existing captured supplier route may supply this conversion. No
// client parameter, example rate, local balance or platform FX is substituted.
func mediaGenerationVendorCreditRate(ctx context.Context, route MediaNativeRoute) (string, error) {
	client, err := mediaNativeHTTPClient(route)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(route.BaseURL, "/")+"/v1/skills/balance", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+route.Credential)
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("native credit conversion unavailable")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (128<<10)+1))
	if err != nil || len(raw) > 128<<10 || resp.StatusCode/100 != 2 {
		return "", errors.New("native credit conversion unavailable")
	}
	var balance map[string]any
	if common.Unmarshal(raw, &balance) != nil {
		return "", errors.New("native credit conversion unavailable")
	}
	return mediaGenerationVendorRate(balance)
}

func mediaGenerationVendorRate(balance map[string]any) (string, error) {
	credits, ok := balance["credits"].(map[string]any)
	if !ok || credits["unit"] != "CREDIT" {
		return "", errors.New("native credit conversion unavailable")
	}
	rate, err := mediaGenerationCreditAmount(credits["per_usd"])
	if err != nil {
		return "", err
	}
	return rate.String(), nil
}

func mediaGenerationCreditAmount(value any) (decimal.Decimal, error) {
	amount, err := mediaGenerationSemanticNumber(value)
	if err != nil || !amount.IsPositive() || amount.GreaterThan(decimal.NewFromInt(math.MaxInt32)) {
		return decimal.Zero, errors.New("native whole-order credit amount unavailable")
	}
	return amount, nil
}

func mediaGenerationVendorQuote(estimate map[string]any, lane, perUSD string) (*MediaGenerationVendorCost, error) {
	if data, ok := estimate["data"].(map[string]any); ok {
		estimate = data
	}
	if _, err := mediaGenerationNativeCost(estimate, lane, true); err != nil {
		return nil, err
	}
	// Only the exact pinned-lane estimate determines the amount displayed or
	// reserved. A scheduler discovery's fallback maximum is not used here.
	channels, ok := estimate["channels"].([]any)
	if !ok || len(channels) != 1 {
		return nil, errors.New("native pinned credit ceiling unavailable")
	}
	channel, ok := channels[0].(map[string]any)
	if !ok || channel["lane"] != lane || channel["is_delivery_head"] != true {
		return nil, errors.New("native pinned credit ceiling unavailable")
	}
	if estimate["billing_mode"] != "fixed_amount" && estimate["billing_mode"] != "token_metered" {
		return nil, errors.New("native credit meter unavailable")
	}
	maximum := decimal.Zero
	for _, key := range []string{"effective_total_rmb", "max_effective_total_rmb", "max_total_rmb", "required_freeze_rmb"} {
		value, present := estimate[key]
		if !present && (key == "max_effective_total_rmb" || key == "max_total_rmb") {
			continue
		}
		amount, err := mediaGenerationCreditAmount(value)
		if err != nil {
			return nil, err
		}
		if amount.GreaterThan(maximum) {
			maximum = amount
		}
	}
	if _, err := mediaGenerationCreditAmount(perUSD); err != nil {
		return nil, err
	}
	return &MediaGenerationVendorCost{SchemaVersion: 1, Unit: "CREDIT", PerUSD: perUSD, MaximumCredits: maximum.String(), QuoteSHA256: MediaGenerationDigest(estimate), BalanceRateSHA256: MediaGenerationDigest([]any{"CREDIT", perUSD})}, nil
}

func validateMediaGenerationVendorCost(frozen MediaGenerationFrozen, expression string) error {
	usesCredits := billingexpr.UsedUsageKeys(expression)["vendor_credits"]
	if !usesCredits && frozen.StrictMargin == nil {
		if frozen.VendorCost != nil {
			return errors.New("quote_changed")
		}
		return nil
	}
	if err := validateMediaGenerationVendorExpression(expression); err != nil {
		return err
	}
	v := frozen.VendorCost
	if v == nil || v.SchemaVersion != 1 || v.Unit != "CREDIT" || !validMediaReviewDigest(v.QuoteSHA256) || v.BalanceRateSHA256 != MediaGenerationDigest([]any{"CREDIT", v.PerUSD}) {
		return errors.New("quote_changed")
	}
	if _, err := mediaGenerationCreditAmount(v.PerUSD); err != nil {
		return errors.New("quote_changed")
	}
	maximum, err := mediaGenerationCreditAmount(v.MaximumCredits)
	fact, factErr := mediaGenerationCreditAmount(frozen.Facts["vendor_credits"])
	if err != nil || factErr != nil || !maximum.Equal(fact) {
		return errors.New("quote_changed")
	}
	if frozen.StrictMargin == nil {
		if frozen.CostCNY != v.MaximumCredits {
			return errors.New("quote_changed")
		}
	} else {
		fx, e := decimal.NewFromString(frozen.StrictMargin.CNYPerUSD)
		rate, _ := decimal.NewFromString(v.PerUSD)
		if e != nil || !fx.IsPositive() || frozen.CostCNY != maximum.Mul(fx).DivRound(rate, 24).String() {
			return errors.New("quote_changed")
		}
	}
	return nil
}

// Only the vendor-credit fact changes at completion. A nondecreasing tariff
// therefore makes its frozen maximum a user-approved ceiling as well. Existing
// expressions without this new fact retain their full previous grammar.
func validateMediaGenerationVendorExpression(expression string) error {
	_, body := billingexpr.ParseExprVersion(expression)
	tree, err := parser.Parse(body)
	if err != nil || !mediaGenerationCreditMonotone(tree.Node) {
		return errors.New("native credit tariff must preserve the approved ceiling")
	}
	return nil
}

func mediaGenerationCreditDependent(node ast.Node) bool {
	return ast.Find(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallNode)
		if !ok || len(call.Arguments) != 1 {
			return false
		}
		name, ok := call.Callee.(*ast.IdentifierNode)
		key, literal := call.Arguments[0].(*ast.StringNode)
		return ok && literal && name.Value == "u" && key.Value == "vendor_credits"
	}) != nil
}

func mediaGenerationCreditMonotone(node ast.Node) bool {
	if !mediaGenerationCreditDependent(node) {
		return true
	}
	switch n := node.(type) {
	case *ast.ConditionalNode:
		if mediaGenerationCreditDependent(n.Cond) {
			return mediaGenerationPositiveCreditStep(n)
		}
		return !mediaGenerationCreditDependent(n.Cond) && mediaGenerationCreditMonotone(n.Exp1) && mediaGenerationCreditMonotone(n.Exp2)
	case *ast.BuiltinNode:
		return n.Name == "max" && len(n.Arguments) == 2 && mediaGenerationCreditMonotone(n.Arguments[0]) && mediaGenerationCreditMonotone(n.Arguments[1])
	case *ast.CallNode:
		name, ok := n.Callee.(*ast.IdentifierNode)
		if !ok {
			return false
		}
		if name.Value == "u" && len(n.Arguments) == 1 {
			key, ok := n.Arguments[0].(*ast.StringNode)
			return ok && key.Value == "vendor_credits"
		}
		return name.Value == "tier" && len(n.Arguments) == 2 && !mediaGenerationCreditDependent(n.Arguments[0]) && mediaGenerationCreditMonotone(n.Arguments[1])
	case *ast.BinaryNode:
		switch n.Operator {
		case "+":
			return mediaGenerationCreditMonotone(n.Left) && mediaGenerationCreditMonotone(n.Right)
		case "-":
			return !mediaGenerationCreditDependent(n.Right) && mediaGenerationCreditMonotone(n.Left)
		case "*", "/":
			factor, literal := mediaGenerationCreditFactor(n.Right)
			if literal && factor >= 0 && (n.Operator != "/" || factor > 0) && mediaGenerationCreditMonotone(n.Left) {
				return true
			}
			factor, literal = mediaGenerationCreditFactor(n.Left)
			return n.Operator == "*" && literal && factor >= 0 && mediaGenerationCreditMonotone(n.Right)
		}
	}
	return false
}

// Only a constant upward step at strictly positive credit is safe without
// proving an arbitrary credit-dependent branch. The false branch must remain
// literal zero, so a newly added rounding margin preserves the original zero.
func mediaGenerationPositiveCreditStep(node *ast.ConditionalNode) bool {
	condition, ok := node.Cond.(*ast.BinaryNode)
	if !ok || condition.Operator != ">" {
		return false
	}
	credit, ok := condition.Left.(*ast.CallNode)
	if !ok || len(credit.Arguments) != 1 {
		return false
	}
	name, named := credit.Callee.(*ast.IdentifierNode)
	key, literal := credit.Arguments[0].(*ast.StringNode)
	if !named || name.Value != "u" || !literal || key.Value != "vendor_credits" {
		return false
	}
	for _, zero := range []ast.Node{condition.Right, node.Exp2} {
		switch n := zero.(type) {
		case *ast.IntegerNode:
			if n.Value != 0 {
				return false
			}
		case *ast.FloatNode:
			if n.Value != 0 {
				return false
			}
		default:
			return false
		}
	}
	step, constant := mediaGenerationCreditFactor(node.Exp1)
	if !constant || step < 0 {
		return false
	}
	// Preserve the conditional's numeric context: compiling only Exp1 can
	// convert integer arithmetic to float and conceal an overflowing branch.
	// String renders float zero as 0; convert only the conditional's result.
	for _, credits := range []float64{0, 1} {
		value, _, err := billingexpr.RunExprWithRequest(`tier("credit_step", 0.0 + (`+node.String()+`))`, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: map[string]any{"vendor_credits": credits}})
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || credits == 0 && value != 0 {
			return false
		}
	}
	return true
}

func mediaGenerationCreditFactor(node ast.Node) (float64, bool) {
	switch n := node.(type) {
	case *ast.IntegerNode:
		return float64(n.Value), true
	case *ast.FloatNode:
		return n.Value, !math.IsNaN(n.Value) && !math.IsInf(n.Value, 0)
	case *ast.BinaryNode:
		a, aOK := mediaGenerationCreditFactor(n.Left)
		b, bOK := mediaGenerationCreditFactor(n.Right)
		if !aOK || !bOK {
			return 0, false
		}
		var value float64
		switch n.Operator {
		case "+":
			value = a + b
		case "-":
			value = a - b
		case "*":
			value = a * b
		case "/":
			value = a / b
		default:
			return 0, false
		}
		return value, !math.IsNaN(value) && !math.IsInf(value, 0)
	}
	return 0, false
}

// mediaGenerationStrictMoney compares quota and whole-order CREDIT by exact
// cross products. Platform CNY FX is display conversion, not a supplier rate.
func mediaGenerationStrictMoney(quota int, credits decimal.Decimal, vendor *MediaGenerationVendorCost, policy *MediaGenerationStrictMargin) bool {
	if quota <= 0 || vendor == nil || policy == nil || credits.IsNegative() {
		return false
	}
	rate, e1 := decimal.NewFromString(vendor.PerUSD)
	unit, e2 := decimal.NewFromString(policy.QuotaPerUSD)
	return e1 == nil && e2 == nil && rate.IsPositive() && unit.IsPositive() && decimal.NewFromInt(int64(quota)).Mul(rate).GreaterThan(credits.Mul(unit))
}

func mediaGenerationStrictPrice(policy *MediaGenerationStrictMargin, facts map[string]any) (int, decimal.Decimal, error) {
	if policy == nil {
		return 0, decimal.Zero, ErrMediaPricePolicyUnavailable
	}
	unit, e1 := decimal.NewFromString(policy.QuotaPerUSD)
	fx, e2 := decimal.NewFromString(policy.CNYPerUSD)
	if e1 != nil || e2 != nil || !unit.IsPositive() || !fx.IsPositive() || policy.BillingTime <= 0 || policy.EffectiveGroupRatio < 0 || math.IsNaN(policy.EffectiveGroupRatio) || math.IsInf(policy.EffectiveGroupRatio, 0) {
		return 0, decimal.Zero, ErrMediaPricePolicyUnavailable
	}
	snapshot := &billingexpr.BillingSnapshot{ExprString: policy.Expression, ExprHash: billingexpr.ExprHashString(policy.Expression), GroupRatio: policy.EffectiveGroupRatio, QuotaPerUnit: unit.InexactFloat64(), TaskUsageBilling: true, BillingTime: policy.BillingTime}
	result, err := billingexpr.ComputeTieredQuotaWithRequest(snapshot, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: facts})
	if err != nil || result.Clamp != nil || result.ActualQuotaAfterGroup <= 0 {
		return 0, decimal.Zero, ErrMediaPricePolicyUnavailable
	}
	retail := decimal.NewFromInt(int64(result.ActualQuotaAfterGroup)).Mul(fx).DivRound(unit, 24)
	if !retail.IsPositive() {
		return 0, decimal.Zero, ErrMediaPricePolicyUnavailable
	}
	return result.ActualQuotaAfterGroup, retail, nil
}

// The existing native-credit grammar is affine after request-only conditions
// are resolved. Rational coefficients retain administrator prices exactly;
// unrecognised pricing forms select the reviewed replacement, never a guess.
func mediaGenerationStrictAffine(node ast.Node, facts map[string]any, at int64, minimum, maximum float64) (*big.Rat, *big.Rat, bool) {
	// Supplier1.0.5 measures integer micro-USD. Positive intermediate values must
	// remain normal and finite over its actual positive domain; exact algebra
	// cannot certify a graph whose floating-point execution underflows.
	finish := func(a, b *big.Rat) (*big.Rat, *big.Rat, bool) {
		if a.Sign() < 0 {
			return nil, nil, false
		}
		if a.Sign() > 0 {
			for _, amount := range []float64{minimum, maximum} {
				usage := maps.Clone(facts)
				usage["vendor_credits"] = amount
				value, _, err := billingexpr.RunExprWithRequest(`tier("margin_intermediate", (`+node.String()+`))`, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: usage, EvaluationTime: time.Unix(at, 0)})
				if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0x1p-1022 {
					return nil, nil, false
				}
			}
		}
		return a, b, true
	}
	if !mediaGenerationCreditDependent(node) {
		// Match the executing engine's floating-point constant folding, rather than
		// inventing an exact algebraic value for a cancelling constant expression.
		value, _, err := billingexpr.RunExprWithRequest(`tier("margin_constant", (`+node.String()+`))`, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: facts, EvaluationTime: time.Unix(at, 0)})
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, nil, false
		}
		return new(big.Rat), new(big.Rat).SetFloat64(value), true
	}
	switch n := node.(type) {
	case *ast.ConditionalNode:
		if mediaGenerationCreditDependent(n.Cond) {
			return nil, nil, false
		}
		value, _, err := billingexpr.RunExprWithRequest(`tier("margin_condition", (`+n.Cond.String()+`) ? 1.0 : 0.0)`, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: facts, EvaluationTime: time.Unix(at, 0)})
		if err != nil {
			return nil, nil, false
		}
		if value == 1 {
			return mediaGenerationStrictAffine(n.Exp1, facts, at, minimum, maximum)
		}
		if value == 0 {
			return mediaGenerationStrictAffine(n.Exp2, facts, at, minimum, maximum)
		}
		return nil, nil, false
	case *ast.CallNode:
		name, ok := n.Callee.(*ast.IdentifierNode)
		if !ok {
			return nil, nil, false
		}
		if name.Value == "tier" && len(n.Arguments) == 2 {
			return mediaGenerationStrictAffine(n.Arguments[1], facts, at, minimum, maximum)
		}
		if name.Value == "u" && len(n.Arguments) == 1 {
			key, ok := n.Arguments[0].(*ast.StringNode)
			if ok && key.Value == "vendor_credits" {
				return finish(big.NewRat(1, 1), new(big.Rat))
			}
		}
	case *ast.BinaryNode:
		a, b, ok := mediaGenerationStrictAffine(n.Left, facts, at, minimum, maximum)
		if !ok {
			return nil, nil, false
		}
		c, d, ok := mediaGenerationStrictAffine(n.Right, facts, at, minimum, maximum)
		if !ok {
			return nil, nil, false
		}
		switch n.Operator {
		case "+":
			if a.Sign() > 0 && d.Sign() < 0 || c.Sign() > 0 && b.Sign() < 0 {
				return nil, nil, false
			}
			return finish(a.Add(a, c), b.Add(b, d))
		case "-":
			// Positive-offset subtraction can erase a small actual charge through
			// floating-point cancellation even when the quoted maximum looks safe.
			if c.Sign() != 0 || d.Sign() > 0 {
				return nil, nil, false
			}
			return finish(a.Sub(a, c), b.Sub(b, d))
		case "*":
			if a.Sign() != 0 && c.Sign() != 0 {
				return nil, nil, false
			}
			return finish(new(big.Rat).Add(new(big.Rat).Mul(a, d), new(big.Rat).Mul(c, b)), b.Mul(b, d))
		case "/":
			if c.Sign() != 0 || d.Sign() <= 0 {
				return nil, nil, false
			}
			return finish(a.Quo(a, d), b.Quo(b, d))
		}
	}
	return nil, nil, false
}

func buildMediaGenerationStrictMargin(expression string, facts map[string]any, ratio float64, vendor *MediaGenerationVendorCost) (*MediaGenerationStrictMargin, int, decimal.Decimal, error) {
	if vendor == nil || vendor.SchemaVersion != 1 || vendor.Unit != "CREDIT" || !validMediaReviewDigest(vendor.QuoteSHA256) || vendor.BalanceRateSHA256 != MediaGenerationDigest([]any{"CREDIT", vendor.PerUSD}) || ratio <= 0 || math.IsNaN(ratio) || math.IsInf(ratio, 0) || common.QuotaPerUnit <= 0 || math.IsNaN(common.QuotaPerUnit) || math.IsInf(common.QuotaPerUnit, 0) || operation_setting.USDExchangeRate <= 0 || math.IsNaN(operation_setting.USDExchangeRate) || math.IsInf(operation_setting.USDExchangeRate, 0) {
		return nil, 0, decimal.Zero, ErrMediaPricePolicyUnavailable
	}
	rate, e1 := mediaGenerationCreditAmount(vendor.PerUSD)
	maximum, e2 := mediaGenerationCreditAmount(vendor.MaximumCredits)
	minimumPositive := rate.InexactFloat64() / 1000000
	maximumFloat := maximum.InexactFloat64()
	if e1 != nil || e2 != nil || minimumPositive < 0x1p-1022 || math.IsInf(minimumPositive, 0) || maximumFloat < 0x1p-1022 || math.IsInf(maximumFloat, 0) || validateMediaGenerationVendorExpression(expression) != nil {
		return nil, 0, decimal.Zero, ErrMediaPricePolicyUnavailable
	}
	policy := &MediaGenerationStrictMargin{SchemaVersion: 2, Policy: "preserve", SourceExpressionSHA: billingexpr.ExprHashString(expression), Expression: expression, OriginalGroupRatio: ratio, EffectiveGroupRatio: ratio, QuotaPerUSD: decimal.NewFromFloat(common.QuotaPerUnit).String(), CNYPerUSD: decimal.NewFromFloat(operation_setting.USDExchangeRate).String(), VendorCostSHA: MediaGenerationDigest(vendor), BillingTime: time.Now().Unix(), MinimumSupplierMicroUSD: 1}
	// A known free entrance is not authority to invent a paid replacement.
	// This also rejects an unrepresentable original quote before any funding.
	if _, _, err := mediaGenerationStrictPrice(policy, facts); err != nil {
		return nil, 0, decimal.Zero, ErrMediaPricePolicyUnavailable
	}
	// A constant or sufficiently large minimum already exceeds every possible
	// bill. It needs no buffer and retains the exact customer amount.
	minimumFacts := maps.Clone(facts)
	minimumFacts["vendor_credits"] = float64(0)
	minimum, _, minimumErr := mediaGenerationStrictPrice(policy, minimumFacts)
	preserve := minimumErr == nil && mediaGenerationStrictMoney(minimum, maximum, vendor, policy)
	if !preserve && ratio > 0 {
		_, body := billingexpr.ParseExprVersion(expression)
		tree, err := parser.Parse(body)
		if err == nil {
			a, b, known := mediaGenerationStrictAffine(tree.Node, facts, policy.BillingTime, math.Min(minimumPositive, maximumFloat), maximumFloat)
			if known {
				group, _ := new(big.Rat).SetString(decimal.NewFromFloat(ratio).String())
				unit, _ := new(big.Rat).SetString(policy.QuotaPerUSD)
				conversion, _ := new(big.Rat).SetString(rate.String())
				ceiling, _ := new(big.Rat).SetString(maximum.String())
				scale := new(big.Rat).Mul(group, unit)
				slope := new(big.Rat).Sub(new(big.Rat).Mul(a, scale), new(big.Rat).Quo(unit, conversion))
				start := new(big.Rat).Mul(b, scale)
				end := new(big.Rat).Add(start, new(big.Rat).Mul(slope, ceiling))
				// Positive tariffs stay intact except the explicit one-quota term needed
				// to cover positive tiny usage and quota rounding. A crossing tariff is replaced
				// before quoting, not conditionally repriced at completion.
				if start.Sign() >= 0 && end.Sign() > 0 && (start.Sign() > 0 || slope.Sign() > 0) {
					preserve = true
					if start.Cmp(big.NewRat(1, 1)) < 0 || end.Cmp(big.NewRat(1, 1)) < 0 {
						policy.Policy = "preserve_with_margin"
						policy.MinimumMarginQuota = 1
						version, body := billingexpr.ParseExprVersion(expression)
						policy.Expression = fmt.Sprintf("v%d:(%s) + (u(\"vendor_credits\") > 0 ? (1.0 / (%s * %s)) : 0.0)", version, body, policy.QuotaPerUSD, decimal.NewFromFloat(ratio).String())
					}
				}
			}
		}
	}
	if !preserve {
		policy.Policy = "cost_plus20_margin"
		policy.MinimumMarginQuota = 1
		policy.EffectiveGroupRatio = 1
		base := "0.0"
		if minimumErr == nil {
			// Keep the original rounded request tariff at zero supplier usage;
			// the replacement cannot turn an existing fee into a newly free call.
			base = fmt.Sprintf("(%d.0 / %s)", minimum, policy.QuotaPerUSD)
		}
		policy.Expression = `tier("strict_margin_v2", max(` + base + `, u("vendor_credits") * (1.2 / ` + rate.String() + `) + (u("vendor_credits") > 0 ? (1.0 / ` + policy.QuotaPerUSD + `) : 0.0)))`
	}
	if validateMediaGenerationVendorExpression(policy.Expression) != nil {
		return nil, 0, decimal.Zero, ErrMediaPricePolicyUnavailable
	}
	if minimumErr == nil {
		zeroQuota, _, err := mediaGenerationStrictPrice(policy, minimumFacts)
		if err != nil || zeroQuota != minimum {
			return nil, 0, decimal.Zero, ErrMediaPricePolicyUnavailable
		}
	}
	quota, retail, err := mediaGenerationStrictPrice(policy, facts)
	if err != nil || !mediaGenerationStrictMoney(quota, maximum, vendor, policy) {
		return nil, 0, decimal.Zero, ErrMediaPricePolicyUnavailable
	}
	return policy, quota, retail, nil
}

func mediaGenerationStrictPricingVersion(p *MediaGenerationStrictMargin) string {
	return MediaGenerationDigest([]any{"strict-margin-v2-zero-preserving", p})
}

func validateMediaGenerationStrictQuote(q *model.MediaGenerationQuote, frozen MediaGenerationFrozen, sourceExpression string) error {
	if common.QuotaPerUnit <= 0 || math.IsNaN(common.QuotaPerUnit) || math.IsInf(common.QuotaPerUnit, 0) || operation_setting.USDExchangeRate <= 0 || math.IsNaN(operation_setting.USDExchangeRate) || math.IsInf(operation_setting.USDExchangeRate, 0) {
		return errors.New("quote_changed")
	}
	p := frozen.StrictMargin
	v := frozen.VendorCost
	if q == nil || p == nil || p.SchemaVersion != 2 || p.OriginalGroupRatio <= 0 || !slices.Contains([]string{"preserve", "preserve_with_margin", "cost_plus20_margin"}, p.Policy) || p.SourceExpressionSHA != billingexpr.ExprHashString(sourceExpression) || frozen.RetailPolicySHA256 != MediaGenerationDigest(p) || q.PricingVersion != mediaGenerationStrictPricingVersion(p) || p.QuotaPerUSD != decimal.NewFromFloat(common.QuotaPerUnit).String() || p.CNYPerUSD != decimal.NewFromFloat(operation_setting.USDExchangeRate).String() || p.VendorCostSHA != MediaGenerationDigest(v) || p.MinimumSupplierMicroUSD != 1 || p.MinimumMarginQuota < 0 || p.MinimumMarginQuota > 1 || validateMediaGenerationVendorExpression(p.Expression) != nil {
		return errors.New("quote_changed")
	}
	if err := validateMediaGenerationVendorCost(frozen, sourceExpression); err != nil {
		return errors.New("quote_changed")
	}
	if q.CostCNY != frozen.CostCNY {
		return errors.New("quote_changed")
	}
	quota, retail, err := mediaGenerationStrictPrice(p, frozen.Facts)
	credits, creditErr := mediaGenerationCreditAmount(frozen.Facts["vendor_credits"])
	if err != nil || creditErr != nil || !mediaGenerationStrictMoney(quota, credits, v, p) || int64(quota) != q.ReserveQuota || retail.String() != q.RetailCNY {
		return errors.New("quote_changed")
	}
	return nil
}

func mediaGenerationRetail(expr string, facts map[string]any, ratio float64) (int, decimal.Decimal, string, error) {
	if ratio < 0 || math.IsNaN(ratio) || math.IsInf(ratio, 0) || common.QuotaPerUnit <= 0 || math.IsNaN(common.QuotaPerUnit) || math.IsInf(common.QuotaPerUnit, 0) || operation_setting.USDExchangeRate <= 0 || math.IsNaN(operation_setting.USDExchangeRate) || math.IsInf(operation_setting.USDExchangeRate, 0) {
		return 0, decimal.Zero, "", errors.New("invalid price conversion")
	}
	snap := &billingexpr.BillingSnapshot{ExprString: expr, ExprHash: billingexpr.ExprHashString(expr), GroupRatio: ratio, QuotaPerUnit: common.QuotaPerUnit, TaskUsageBilling: true, BillingTime: time.Now().Unix()}
	result, err := billingexpr.ComputeTieredQuotaWithRequest(snap, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: facts})
	if err != nil || result.Clamp != nil || result.ActualQuotaAfterGroup <= 0 {
		return 0, decimal.Zero, "", errors.New("model_price_unavailable")
	}
	retail := decimal.NewFromInt(int64(result.ActualQuotaAfterGroup)).Div(decimal.NewFromFloat(common.QuotaPerUnit)).Mul(decimal.NewFromFloat(operation_setting.USDExchangeRate))
	return result.ActualQuotaAfterGroup, retail, MediaGenerationDigest([]any{expr, ratio, common.QuotaPerUnit, operation_setting.USDExchangeRate}), nil
}

// MediaGenerationRetailSpecificationSHA binds audited price evidence to every
// native selection, service-derived quantity and ordered probed measurements,
// without content, asset URLs, file identities or credentials.
func MediaGenerationRetailSpecificationSHA(contract ycapi.MediaContract, params, facts map[string]any, metadata map[string]ycapi.MediaAssetMetadata) string {
	fields, err := ycapi.AssetFields(contract)
	if err != nil {
		return ""
	}
	assets := map[string]bool{}
	measurements := map[string][]map[string]any{}
	for _, field := range fields {
		assets[field.Name] = true
		value, present := params[field.Name]
		if !present {
			continue
		}
		var refs []string
		switch value := value.(type) {
		case string:
			refs = []string{value}
		case []string:
			refs = value
		case []any:
			for _, item := range value {
				ref, ok := item.(string)
				if !ok {
					return ""
				}
				refs = append(refs, ref)
			}
		default:
			return ""
		}
		for _, ref := range refs {
			meta, ok := metadata[ref]
			if !ok || meta.Kind != field.MediaKind || meta.MIMEType == "" || meta.Width < 0 || meta.Height < 0 || meta.DurationSeconds < 0 || math.IsNaN(meta.DurationSeconds) || math.IsInf(meta.DurationSeconds, 0) || meta.FPS < 0 || math.IsNaN(meta.FPS) || math.IsInf(meta.FPS, 0) || meta.Kind != "audio" && (meta.Width == 0 || meta.Height == 0) || meta.Kind != "image" && meta.DurationSeconds == 0 || meta.Kind == "video" && meta.FPS == 0 {
				return ""
			}
			measurements[field.Name] = append(measurements[field.Name], map[string]any{"kind": meta.Kind, "mime_type": meta.MIMEType, "width": meta.Width, "height": meta.Height, "duration_seconds": meta.DurationSeconds, "fps": meta.FPS})
		}
	}
	selection := map[string]any{}
	for name, value := range params {
		if name == "prompt" || name == "negative_prompt" || assets[name] {
			continue
		}
		field, known := contract.Parameters[name]
		// An opaque extra string has no reviewed price vocabulary. Do not hash
		// possible content/credentials or silently treat it as a wildcard.
		if !known || field.Type == "string" && value != "" {
			return ""
		}
		selection[name] = value
	}
	return MediaGenerationDigest([]any{contract.ID, selection, facts, measurements})
}

// The reviewed official tariff describes the user's exact selection, not the
// supplier's changing procurement cost. All other facts and probed material
// measurements remain bound; the expression continues to determine the price.
func MediaGenerationReviewedOfficialSpecificationSHA(contract ycapi.MediaContract, params, facts map[string]any, metadata map[string]ycapi.MediaAssetMetadata) string {
	selectionFacts := maps.Clone(facts)
	delete(selectionFacts, "vendor_credits")
	return MediaGenerationRetailSpecificationSHA(contract, params, selectionFacts, metadata)
}

func validateMediaGenerationRetailCost(_ model.ModelConfiguration, _ ycapi.MediaContract, _, _ map[string]any, _ map[string]ycapi.MediaAssetMetadata, _ string, cost, retail decimal.Decimal, ratio float64) (string, error) {
	if cost.IsNegative() || ratio < 0 || math.IsNaN(ratio) || math.IsInf(ratio, 0) || !retail.GreaterThan(cost) {
		return "", ErrMediaPricePolicyUnavailable
	}
	return "", nil
}

// This verifies an official reference against the tariff; it never sets the
// price charged or replaces independently captured supplier monetary usage.
// Only the explicitly reviewed no-material Wan3 SKU is covered by this policy.
func mediaGenerationOfficialRateTotal(policy *model.ModelMediaRetailPolicy, contract ycapi.MediaContract, params, facts map[string]any, metadata map[string]ycapi.MediaAssetMetadata) (decimal.Decimal, error) {
	unavailable := errors.New("official rate specification unavailable")
	if policy == nil || policy.Policy != "reviewed_official_rate" || contract.NativeID != "wan-3-0" || len(metadata) != 0 || facts["spec"] != "media-v2" {
		return decimal.Zero, unavailable
	}
	for _, key := range []string{"input_image_count", "input_video_seconds", "input_audio_seconds"} {
		value, err := mediaGenerationSemanticNumber(facts[key])
		if err != nil || !value.IsZero() {
			return decimal.Zero, unavailable
		}
	}
	for name, value := range params {
		if slices.Contains([]string{"images", "videos", "audios"}, name) {
			switch refs := value.(type) {
			case []string:
				if len(refs) != 0 {
					return decimal.Zero, unavailable
				}
			case []any:
				if len(refs) != 0 {
					return decimal.Zero, unavailable
				}
			default:
				return decimal.Zero, unavailable
			}
			continue
		}
		if !slices.Contains([]string{"mode", "duration", "count", "resolution", "aspect_ratio", "prompt", "negative_prompt"}, name) {
			return decimal.Zero, unavailable // No unreviewed future quality/price axis.
		}
	}
	duration, dErr := mediaGenerationSemanticNumber(params["duration"])
	seconds, sErr := mediaGenerationSemanticNumber(facts["seconds"])
	count, nErr := mediaGenerationSemanticNumber(facts["output_count"])
	total, tErr := mediaGenerationSemanticNumber(facts["total_output_seconds"])
	selectedCount := decimal.NewFromInt(1)
	if value, present := params["count"]; present {
		var err error
		selectedCount, err = mediaGenerationSemanticNumber(value)
		if err != nil {
			return decimal.Zero, unavailable
		}
	}
	if dErr != nil || sErr != nil || nErr != nil || tErr != nil || !duration.IsPositive() || !seconds.Equal(duration) || !count.IsPositive() || !count.Equal(count.Truncate(0)) || count.GreaterThan(decimal.NewFromInt(50)) || !count.Equal(selectedCount) || !total.Equal(duration.Mul(count)) || total.GreaterThan(decimal.NewFromInt(3600)) {
		return decimal.Zero, unavailable
	}
	declaredDuration := slices.ContainsFunc(contract.Parameters["duration"].Enum, func(value any) bool {
		literal, err := mediaGenerationSemanticNumber(value)
		return err == nil && literal.Equal(duration)
	})
	if !declaredDuration {
		return decimal.Zero, unavailable
	}
	for _, rule := range policy.RateRules {
		if params["resolution"] != rule.Resolution {
			continue
		}
		rate, err := decimal.NewFromString(rule.CNYPerSecond)
		if err != nil || !rate.IsPositive() || rule.OfficialModel != contract.NativeID || rule.Meter != "total_output_seconds" || rule.AssetPolicy != "none" {
			return decimal.Zero, unavailable
		}
		return total.Mul(rate), nil
	}
	return decimal.Zero, unavailable
}

func mediaGenerationUsage(contract ycapi.MediaContract, params map[string]any, assets map[string]ycapi.MediaAssetMetadata, intent ycapi.MediaRuntimeIntent) map[string]any {
	facts := map[string]any{"input_video_seconds": float64(0), "input_audio_seconds": float64(0), "input_image_count": float64(0), "intent": string(intent), "resolution": "", "quality": "", "mode": "", "aspect_ratio": "", "spec": "media-v2", "generate_audio": false, "draft": false}
	fields, _ := ycapi.AssetFields(contract)
	for _, field := range fields {
		var refs []string
		if values, ok := params[field.Name].([]string); ok {
			refs = values
		} else if values, ok := params[field.Name].([]any); ok {
			for _, value := range values {
				if ref, valid := value.(string); valid {
					refs = append(refs, ref)
				}
			}
		}
		for _, ref := range refs {
			meta := assets[ref]
			switch meta.Kind {
			case "image":
				facts["input_image_count"] = facts["input_image_count"].(float64) + 1
			case "video":
				facts["input_video_seconds"] = facts["input_video_seconds"].(float64) + meta.DurationSeconds
			case "audio":
				facts["input_audio_seconds"] = facts["input_audio_seconds"].(float64) + meta.DurationSeconds
			}
		}
	}

	for _, key := range []string{"generate_audio", "draft"} {
		if value, ok := params[key].(bool); ok {
			facts[key] = value
		}
	}
	for _, k := range []string{"resolution", "quality", "mode", "aspect_ratio"} {
		if v, ok := params[k].(string); ok {
			facts[k] = v
		}
	}
	if contract.Kind == "image" {
		n := float64(1)
		for _, k := range []string{"n", "count", "image_count"} {
			if value, ok := params[k].(float64); ok {
				n = value
			}
		}
		facts["image_count"] = n
	} else {
		seconds := float64(0)
		for _, key := range []string{"duration", "seconds"} {
			if raw, ok := params[key]; ok {
				d, _ := decimal.NewFromString(fmt.Sprint(raw))
				seconds = d.InexactFloat64()
				break
			}
		}
		if seconds <= 0 {
			seconds = facts["input_video_seconds"].(float64)
			if seconds <= 0 {
				seconds = facts["input_audio_seconds"].(float64)
			}
		}
		facts["seconds"] = seconds
	}
	return facts
}
