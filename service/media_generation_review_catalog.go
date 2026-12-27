package service

import (
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/modelpricebook"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/shopspring/decimal"
)

//go:embed media_generation_thirty_review.json
var mediaGenerationThirtyReviewData []byte

func MediaGenerationCatalogCapabilities(maxUploadBytes int64) map[string]any {
	return map[string]any{"media_generation_v2": true, "quote_required": true, "durable_operation_receipt": true, "all_artifacts": true, "same_operation_configuration_requote": true, "material_conditions_v1": true, "parameter_conditions_v1": true, "native_video_batch_v1": true, "native_media_batch_v2": true, "exact_specification_pricing_v1": true, "specification_pricing_v2": true, "pricing_units_v2": []string{"per_image", "per_call", "per_video", "per_second"}, "explicit_requote_v1": true, "selection_constraints_v1": true, "max_upload_bytes": maxUploadBytes}
}

func mediaGenerationCatalogEntry(def model.ModelConfiguration, contract ycapi.MediaContract, version string, schema map[string]any, fields, intents []map[string]any, pricing map[string]any) map[string]any {
	flat, selection, err := mediaGenerationCatalogSelection(schema)
	if err != nil {
		return nil
	}
	publicPrice := map[string]any{"display": "按所选规格显示费用", "quote_required": true}
	maps.Copy(publicPrice, pricing)
	entry := map[string]any{"id": def.ModelName, "display_name": mediaGenerationDisplayName(def.DisplayName, contract, fields, intents), "kind": contract.Kind, "description": strings.Join(contract.Capabilities, " · "), "enabled": true, "model_version": version, "parameters_schema": flat, "asset_fields": fields, "intents": intents, "pricing": publicPrice}
	if selection != nil {
		entry["selection_constraints"] = selection
	}
	if conditions := ycapi.MediaContractMaterialConditions(contract); conditions != nil {
		entry["conditions"] = conditions
	}
	if conditions := ycapi.MediaContractParameterConditions(contract); conditions != nil {
		entry["parameter_conditions"] = conditions
	}
	return entry
}

type mediaGenerationThirtyReviewRow struct {
	MediaGenerationReviewRow
	Model          string `json:"model"`
	NativeID       string `json:"native_id"`
	RetailTotalCNY string `json:"retail_total_cny"`
	Decision       string `json:"decision"`
}

// MediaGenerationThirtyReviewRows returns detached administrative review inputs,
// never an execution qualification or a production configuration to publish.
func MediaGenerationThirtyReviewRows(modelID string) ([]MediaGenerationReviewRow, error) {
	rows, err := mediaGenerationThirtySourceRows()
	if err != nil {
		return nil, err
	}
	contract, exists := ycapi.LookupMediaContract(modelID)
	if !exists {
		return nil, errors.New("model_not_available")
	}
	result := []MediaGenerationReviewRow{}
	for _, row := range rows {
		if row.Model == contract.ID {
			if row.ContractSHA256 != mediaGenerationContractSHA(contract) {
				return nil, errors.New("reviewed media contract changed")
			}
			result = append(result, row.MediaGenerationReviewRow)
		}
	}
	return result, nil
}

func mediaGenerationThirtySourceRows() ([]mediaGenerationThirtyReviewRow, error) {
	var document struct {
		SchemaVersion int                              `json:"schema_version"`
		ReviewOnly    bool                             `json:"review_only"`
		Rows          []mediaGenerationThirtyReviewRow `json:"rows"`
	}
	if common.Unmarshal(mediaGenerationThirtyReviewData, &document) != nil || document.SchemaVersion != 1 || !document.ReviewOnly || len(document.Rows) != 22 {
		return nil, errors.New("reviewed media specifications unavailable")
	}
	seen := map[string]bool{}
	for _, row := range document.Rows {
		cost, e := decimal.NewFromString(row.CostTotalCNY)
		retail, r := decimal.NewFromString(row.RetailTotalCNY)
		if row.ID == "" || seen[row.ID] || e != nil || r != nil || !cost.IsPositive() || !retail.IsPositive() || !validMediaReviewDigest(row.ContractSHA256) || !validMediaReviewDigest(row.QuoteRequestSHA256) || !validMediaReviewDigest(row.QuoteResponseSHA256) || row.LaneID == "" || !slices.Contains([]string{"per_call", "per_second"}, row.BillingUnit) || row.Parameters["mode"] != "text-to-video" || row.Parameters["duration"] != "30" || row.Parameters["count"] != float64(1) || row.Parameters["aspect_ratio"] != "16:9" {
			return nil, errors.New("invalid reviewed media specification")
		}
		seen[row.ID] = true
		if row.Official == nil {
			if row.Decision != "actual_yc_cost_times_1_2" || !retail.Equal(cost.Mul(decimal.RequireFromString("1.2"))) {
				return nil, errors.New("invalid reviewed media markup")
			}
		} else if row.Decision != "official_exact_cny" || row.Official.NativeModel != row.NativeID || row.Official.TotalCNY != row.RetailTotalCNY {
			return nil, errors.New("invalid reviewed official reference")
		}
	}
	return document.Rows, nil
}

func mediaGenerationReviewedSelection(contract ycapi.MediaContract, parameters map[string]any) (map[string]any, error) {
	input := maps.Clone(parameters)
	if input == nil {
		input = map[string]any{}
	}
	input["prompt"] = "Local specification validation only"
	delete(input, "negative_prompt")
	normalized, err := ycapi.ValidateMediaContractParamsFor(contract, input, nil)
	if err != nil {
		return nil, err
	}
	delete(normalized, "prompt")
	delete(normalized, "negative_prompt")
	return normalized, nil
}

// Controls are checked before opening/probing/uploading any referenced file.
// Only the reviewed text/30s slice is narrowed; older durations and reference
// modes continue through their independently configured controls.
func mediaGenerationNativeControls(def model.ModelConfiguration) map[string]any {
	if def.MediaExecution != nil && def.MediaExecution.ParameterPolicy == "reviewed_contract" {
		if len(def.MediaExecution.GoNativeParameters) == 0 {
			return nil // An explicit full-contract review leaves native controls intact.
		}
		return def.MediaExecution.GoNativeParameters
	}
	return def.Parameters
}

func validateMediaGenerationReviewedSpecification(def model.ModelConfiguration, contract ycapi.MediaContract, parameters map[string]any, bindings map[string][]string) error {
	// An explicit administrative review may cover the complete native contract.
	// Normal parameter/material validation, authoritative quote and dry-run still
	// run before funding. Omitted policies retain the original fixed review.
	if def.MediaExecution != nil && def.MediaExecution.ParameterPolicy == "reviewed_contract" {
		if err := model.ValidateModelMediaExecutionConfiguration(def); err != nil {
			return errors.New("invalid_parameters")
		}
		return nil
	}
	effective := maps.Clone(parameters)
	if effective == nil {
		effective = map[string]any{}
	}
	controls := mediaGenerationNativeControls(def)
	configured, _ := controls["properties"].(map[string]any)
	for _, name := range []string{"mode", "duration"} {
		if _, explicit := effective[name]; explicit {
			continue
		}
		if value := contract.Parameters[name].Default; value != nil {
			effective[name] = value
		}
		for alias, raw := range configured {
			if mediaGenerationControlField(contract, alias) == name {
				if field, ok := raw.(map[string]any); ok {
					if value, exists := field["default"]; exists {
						effective[name] = value
					}
				}
			}
		}
	}
	seconds, err := decimal.NewFromString(fmt.Sprint(effective["duration"]))
	if contract.Kind != "video" || err != nil || !seconds.Equal(decimal.NewFromInt(30)) || effective["mode"] != "text-to-video" {
		return nil
	}
	rows, err := mediaGenerationThirtySourceRows()
	if err != nil {
		return err
	}
	applicable := []mediaGenerationThirtyReviewRow{}
	for _, row := range rows {
		if row.Model == contract.ID {
			applicable = append(applicable, row)
		}
	}
	if len(applicable) == 0 {
		return nil
	}
	for _, ids := range bindings {
		if len(ids) > 0 {
			return errors.New("invalid_parameters")
		}
	}
	// Only this new text/30s slice needs the review's early checks. Older modes
	// retain their original conditional-default handling in native preparation.
	schema, err := mediaGenerationConfiguredSchema(contract, controls)
	if err != nil {
		return errors.New("invalid_parameters")
	}
	properties := schema["properties"].(map[string]any)
	for name, raw := range configured {
		field, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		native := mediaGenerationControlField(contract, name)
		if _, explicit := parameters[native]; explicit || contract.Parameters[native].Type == "upload" {
			continue
		}
		if _, explicitDefault := field["default"]; explicitDefault {
			if projected, ok := properties[native].(map[string]any); ok {
				if value, exists := projected["default"]; exists {
					effective[native] = value
				}
			}
		}
	}
	selection, err := mediaGenerationReviewedSelection(contract, effective)
	if err != nil {
		return errors.New("invalid_parameters")
	}
	if validateMediaGenerationControls(contract, controls, selection) != nil {
		return errors.New("invalid_parameters")
	}
	for _, row := range applicable {
		if row.ContractSHA256 != mediaGenerationContractSHA(contract) || def.MediaExecution == nil || row.LaneID != def.MediaExecution.LaneID {
			continue
		}
		allowed, err := mediaGenerationReviewedSelection(contract, row.Parameters)
		if err == nil && MediaGenerationDigest(selection) == MediaGenerationDigest(allowed) {
			return nil
		}
	}
	return errors.New("invalid_parameters")
}

// This is a view of the current expression, not a second table used to charge.
// Private procurement evidence and supplier lane names never enter its DTO.
func mediaGenerationSpecificationPricing(def model.ModelConfiguration, contract ycapi.MediaContract, expression string, ratio float64, pricingV2 ...bool) (map[string]any, error) {
	if def.MediaExecution != nil && def.MediaExecution.PriceExamples != nil {
		return mediaGenerationConfiguredPriceExamples(def, contract, expression, ratio, len(pricingV2) > 0 && pricingV2[0]), nil
	}
	rows, err := mediaGenerationThirtySourceRows()
	if err != nil {
		return nil, err
	}
	if def.MediaExecution == nil {
		return nil, nil
	}
	items := []map[string]any{}
	versions := []string{}
	for _, row := range rows {
		if row.Model != contract.ID || row.LaneID != def.MediaExecution.LaneID || row.ContractSHA256 != mediaGenerationContractSHA(contract) {
			continue
		}
		selection, err := mediaGenerationReviewedSelection(contract, row.Parameters)
		if err != nil || validateMediaGenerationReviewedSpecification(def, contract, selection, nil) != nil {
			continue
		}
		facts := mediaGenerationUsage(contract, selection, nil, ycapi.MediaIntentText)
		_, total, version, err := mediaGenerationRetail(expression, facts, ratio)
		if err != nil {
			return nil, err
		}
		quantity, unit := int64(1), "per_video"
		if row.BillingUnit == "per_second" {
			quantity, unit = 30, "per_second"
		}
		item, err := MediaGenerationSpecificationPriceRow(contract.Kind, MediaGenerationDigest([]any{contract.ID, selection, row.LaneID}), selection, unit, quantity, total.String(), len(pricingV2) > 0 && pricingV2[0])
		if err != nil {
			return nil, err
		}
		if item == nil {
			continue
		}
		items = append(items, item)
		versions = append(versions, version)
	}
	if len(items) == 0 {
		return nil, nil
	}
	policy := MediaGenerationDigest([]any{fmt.Sprintf("%x", sha256.Sum256(mediaGenerationThirtyReviewData)), def, versions, ratio})
	for _, item := range items {
		item["policy_revision"] = policy
	}
	return map[string]any{"currency": "CNY", "policy_revision": policy, "specification_rows": items}, nil
}

// This is a display projection of an already evaluated complete specification.
// total_cny is authoritative; quantity only explains its unit, never adds a fee.
func MediaGenerationSpecificationPriceRow(kind, id string, parameters map[string]any, unit string, quantity int64, totalCNY string, pricingV2 bool) (map[string]any, error) {
	return mediaGenerationSpecificationPriceRow(kind, id, parameters, unit, decimal.NewFromInt(quantity), totalCNY, pricingV2)
}

func mediaGenerationSpecificationPriceRow(kind, id string, parameters map[string]any, unit string, quantity decimal.Decimal, totalCNY string, pricingV2 bool) (map[string]any, error) {
	total, err := decimal.NewFromString(totalCNY)
	count := unit == "per_image" || unit == "per_video"
	validUnit := kind == "image" && unit == "per_image" || kind == "video" && (unit == "per_video" || unit == "per_second") || (kind == "image" || kind == "video") && unit == "per_call" && quantity.Equal(decimal.NewFromInt(1))
	if err != nil || !total.IsPositive() || id == "" || !quantity.IsPositive() || quantity.GreaterThan(decimal.NewFromInt(math.MaxInt32)) || count && (!quantity.Equal(quantity.Truncate(0)) || quantity.GreaterThan(decimal.NewFromInt(128))) || !validUnit {
		return nil, errors.New("specification price unit unavailable")
	}
	if !pricingV2 && (unit == "per_image" || unit == "per_call") {
		return nil, nil
	}
	return map[string]any{"id": id, "parameters": parameters, "billing_unit": unit, "quantity": quantity.InexactFloat64(), "unit_price_cny": total.Div(quantity).String(), "total_cny": total.String(), "quote_required": true}, nil
}

// The private evidence is bound to both editable native controls and the
// currently selected producer's usage vocabulary. No procurement data is public.
func MediaGenerationPriceExampleMetadataSHA(def model.ModelConfiguration, usageSchema map[string]jsplugin.UsageFieldSchema) string {
	var route any
	if def.MediaExecution != nil {
		route = []string{def.MediaExecution.LanePolicy, def.MediaExecution.LaneID}
	}
	return MediaGenerationDigest([]any{mediaGenerationNativeControls(def), usageSchema, route})
}

func mediaGenerationConfiguredPriceExamples(def model.ModelConfiguration, contract ycapi.MediaContract, expression string, ratio float64, pricingV2 bool) map[string]any {
	p := def.MediaExecution.PriceExamples
	plugin, ok := jsplugin.DefaultRegistry.Get("ycapi")
	if !ok || p == nil || len(p.Rows) == 0 || p.SchemaVersion != 1 || p.ContractSHA256 != mediaGenerationContractSHA(contract) || p.ContractSHA256 != def.MediaExecution.ContractSHA256 || p.QualificationSHA256 != def.MediaExecution.QualificationSHA256 || p.ExpressionSHA256 != billingexpr.ExprHashString(expression) {
		return nil
	}
	if p.CostConversion == nil || model.ValidateModelMediaPriceCostConversion(p.CostConversion) != nil {
		return nil // Old account-credit evidence cannot become a static CNY fee.
	}
	if mediaGenerationUsesScheduler(def) {
		if !strings.HasPrefix(p.LaneID, contract.NativeID+"@") || len(p.LaneID) <= len(contract.NativeID)+1 {
			return nil
		}
	} else if p.LaneID != def.MediaExecution.LaneID {
		return nil
	}
	usageSchema, _ := plugin.Meta.UsageForModels(contract.ID)
	if p.MetadataSHA256 != MediaGenerationPriceExampleMetadataSHA(def, usageSchema) {
		return nil
	}
	items := []map[string]any{}
	versions := []string{}
	for _, row := range p.Rows {
		if !mediaGenerationPriceExampleFacts(row, usageSchema) || !mediaGenerationPriceExampleSelection(contract, row.Parameters) || validateMediaGenerationControls(contract, mediaGenerationNativeControls(def), row.Parameters) != nil {
			continue
		}
		if !pricingV2 && (row.BillingUnit == "per_video" && row.Quantity != 1 || slices.ContainsFunc(slices.Collect(maps.Values(row.MaterialQuantities)), func(quantity float64) bool { return quantity != 0 })) {
			continue // V1 cannot describe reference quantities or multiple videos.
		}
		vendor, err := mediaGenerationPriceExampleVendorCost(p, row)
		if err != nil {
			continue
		}
		policy, _, total, err := buildMediaGenerationStrictMargin(expression, row.UsageFacts, ratio, vendor)
		if err != nil {
			continue
		}
		publicID := MediaGenerationDigest([]any{contract.ID, row.ID, row.QuoteRequestSHA256, row.QuoteResponseSHA256})
		item, err := mediaGenerationSpecificationPriceRow(contract.Kind, publicID, maps.Clone(row.Parameters), row.BillingUnit, decimal.NewFromFloat(row.Quantity), total.String(), pricingV2)
		if err != nil || item == nil {
			continue
		}
		if pricingV2 && len(row.MaterialQuantities) > 0 {
			item["material_quantities"] = maps.Clone(row.MaterialQuantities)
		}
		items = append(items, item)
		staticPolicy := *policy
		staticPolicy.BillingTime = 0
		versions = append(versions, MediaGenerationDigest([]any{staticPolicy, total.String()}))
	}
	if len(items) == 0 {
		return nil
	}
	policy := MediaGenerationDigest([]any{p, versions, ratio})
	for _, item := range items {
		item["policy_revision"] = policy
	}
	return map[string]any{"currency": "CNY", "policy_revision": policy, "specification_rows": items}
}

// Price examples use the same original whole-order credit bound as live quotes.
// Frozen conversion evidence stays private and is never an upload/route grant.
func mediaGenerationPriceExampleVendorCost(p *model.ModelMediaPriceExamples, row model.ModelMediaPriceExample) (*MediaGenerationVendorCost, error) {
	if p == nil || p.CostConversion == nil || model.ValidateModelMediaPriceCostConversion(p.CostConversion) != nil || operation_setting.USDExchangeRate <= 0 || math.IsNaN(operation_setting.USDExchangeRate) || math.IsInf(operation_setting.USDExchangeRate, 0) || p.CostConversion.CNYPerUSD != decimal.NewFromFloat(operation_setting.USDExchangeRate).String() || !validMediaReviewDigest(row.QuoteResponseSHA256) {
		return nil, ErrMediaPricePolicyUnavailable
	}
	credits, err := mediaGenerationCreditAmount(row.UsageFacts["vendor_credits"])
	if err != nil {
		return nil, err
	}
	return &MediaGenerationVendorCost{SchemaVersion: 1, Unit: "CREDIT", PerUSD: p.CostConversion.PerUSD, MaximumCredits: credits.String(), QuoteSHA256: row.QuoteResponseSHA256, BalanceRateSHA256: MediaGenerationDigest([]any{"CREDIT", p.CostConversion.PerUSD})}, nil
}

// MediaGenerationAdminPricebookQuote projects private reviewed free-quote
// evidence for the Root-only pricebook. Retail comes from the same expression
// projection as the public catalog; this never stores or approves another fee.
func MediaGenerationAdminPricebookQuote(record model.PublishedModelConfiguration, expression string) *modelpricebook.Quote {
	def := record.Definition
	contract, err := validateMediaGenerationRecord(def.ModelName, record, true)
	if err != nil {
		return nil
	}
	plugin, ok := jsplugin.DefaultRegistry.Get("ycapi")
	if !ok || !slices.Contains([]string{"1.0.4", "1.0.5", "1.0.6", "1.0.7", "1.0.8", "1.0.9", "1.0.10"}, plugin.Meta.Version) || !slices.Contains(plugin.Meta.Models, contract.ID) {
		return nil
	}
	schema, _ := plugin.Meta.UsageForModels(contract.ID)
	if !billing_setting.TaskExprCompatible(expression, schema) {
		return nil
	}
	projection := mediaGenerationConfiguredPriceExamples(def, contract, expression, 1, true)
	if projection == nil {
		return nil
	}
	byID := map[string]model.ModelMediaPriceExample{}
	for _, row := range def.MediaExecution.PriceExamples.Rows {
		byID[MediaGenerationDigest([]any{contract.ID, row.ID, row.QuoteRequestSHA256, row.QuoteResponseSHA256})] = row
	}
	quote := &modelpricebook.Quote{ModelName: contract.ID, Name: contract.Name, Provider: "YCAPI", Basis: "frozen_credit_to_cny", Currency: "CNY", CheckedAt: def.MediaExecution.PriceExamples.CheckedAt,
		RetailCheckedAt: def.MediaExecution.PriceExamples.CheckedAt, Source: "当前原生基线：已审核的免费整单报价及冻结换算，采购上限折算为人民币，用户价与收费前毛差规则一致；仅对应列出的规格，其他参数须重新免费报价，旧接口原价保留；不代表已付费生成验收。", Prices: []modelpricebook.Price{}}
	for _, item := range projection["specification_rows"].([]map[string]any) {
		row := byID[item["id"].(string)]
		vendor, err := mediaGenerationPriceExampleVendorCost(def.MediaExecution.PriceExamples, row)
		retail, retailErr := decimal.NewFromString(item["unit_price_cny"].(string))
		if err != nil || retailErr != nil {
			continue
		}
		credits, _ := decimal.NewFromString(vendor.MaximumCredits)
		rate, _ := decimal.NewFromString(vendor.PerUSD)
		fx, _ := decimal.NewFromString(def.MediaExecution.PriceExamples.CostConversion.CNYPerUSD)
		unit := map[string]string{"per_call": "CNY / request", "per_image": "CNY / image", "per_video": "CNY / video", "per_second": "CNY / second"}[row.BillingUnit]
		if unit == "" {
			continue
		}
		direction := "output"
		if row.BillingUnit == "per_call" {
			direction = "request"
		}
		value := retail.InexactFloat64()
		quote.Prices = append(quote.Prices, modelpricebook.Price{Params: maps.Clone(row.Parameters), Direction: direction, Unit: unit, ProcurementCNY: credits.Mul(fx).Div(rate).Div(decimal.NewFromFloat(row.Quantity)).InexactFloat64(), RetailCNY: &value, LaneID: def.MediaExecution.PriceExamples.LaneID})
	}
	if len(quote.Prices) == 0 {
		return nil
	}
	return quote
}

func mediaGenerationPriceExampleFacts(row model.ModelMediaPriceExample, schema map[string]jsplugin.UsageFieldSchema) bool {
	if len(row.UsageFacts) != len(schema) {
		return false
	}
	for key, field := range schema {
		value, present := row.UsageFacts[key]
		if !present {
			return false
		}
		switch {
		case len(field.Enum) > 0:
			text, ok := value.(string)
			if !ok || !slices.Contains(field.Enum, text) {
				return false
			}
		case field.Type == "boolean":
			if _, ok := value.(bool); !ok {
				return false
			}
		default:
			number, ok := value.(float64)
			maximum := float64(math.MaxInt32)
			if field.Unit == "count" {
				maximum = 128
			}
			if field.Unit == "second" {
				maximum = 3600
			}
			if !ok || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 || number > maximum || field.Unit == "count" && math.Trunc(number) != number {
				return false
			}
		}
	}
	for material, fact := range map[string]string{"image_count": "input_image_count", "video_seconds": "input_video_seconds", "audio_seconds": "input_audio_seconds"} {
		value, ok := row.UsageFacts[fact].(float64)
		if !ok || value != row.MaterialQuantities[material] {
			return false
		}
	}
	if row.BillingUnit == "per_image" && row.UsageFacts["image_count"] != row.Quantity || row.BillingUnit == "per_video" && row.UsageFacts["output_count"] != row.Quantity {
		return false
	}
	for _, key := range []string{"mode", "quality", "resolution", "aspect_ratio", "generate_audio", "draft"} {
		if value, present := row.Parameters[key]; present && MediaGenerationDigest(value) != MediaGenerationDigest(row.UsageFacts[key]) {
			return false
		}
	}
	if count, present := row.Parameters["count"]; present {
		quantity, ok := count.(float64)
		fact := "image_count"
		if _, video := schema["seconds"]; video {
			fact = "output_count"
		}
		if !ok || row.UsageFacts[fact] != quantity {
			return false
		}
	}
	if duration, present := row.Parameters["duration"]; present {
		seconds, err := mediaGenerationSemanticNumber(duration)
		actual, actualErr := mediaGenerationSemanticNumber(row.UsageFacts["seconds"])
		if err != nil || actualErr != nil || !seconds.Equal(actual) {
			return false
		}
	}
	return (row.MaterialQuantities["video_count"] > 0) == (row.MaterialQuantities["video_seconds"] > 0) && (row.MaterialQuantities["audio_count"] > 0) == (row.MaterialQuantities["audio_seconds"] > 0)
}

func mediaGenerationPriceExampleSelection(contract ycapi.MediaContract, params map[string]any) bool {
	assets, err := ycapi.AssetFields(contract)
	if err != nil {
		return false
	}
	for name, value := range params {
		field, ok := contract.Parameters[name]
		if !ok || name == "prompt" || name == "negative_prompt" || slices.ContainsFunc(assets, func(asset ycapi.MediaAssetField) bool { return asset.Name == name }) {
			return false
		}
		switch field.Type {
		case "enum":
			if !slices.ContainsFunc(field.Enum, func(declared any) bool { return mediaGenerationSemanticParameterEqual(name, field, declared, value) }) {
				return false
			}
		case "bool":
			if _, ok := value.(bool); !ok {
				return false
			}
		case "int":
			number, ok := value.(float64)
			if !ok || math.Trunc(number) != number || field.Minimum != nil && number < *field.Minimum || field.Maximum != nil && number > *field.Maximum {
				return false
			}
		default:
			return false // Free-form content and unknown future structures stay private.
		}
		for dependency, allowed := range field.AvailableWhen {
			if !slices.ContainsFunc(allowed, func(v any) bool { return MediaGenerationDigest(v) == MediaGenerationDigest(params[dependency]) }) {
				return false
			}
		}
		for _, option := range field.Options {
			if MediaGenerationDigest(option.Value) != MediaGenerationDigest(value) {
				continue
			}
			if option.Available != nil && !*option.Available {
				return false
			}
			for dependency, allowed := range option.AvailableWhen {
				if !slices.ContainsFunc(allowed, func(v any) bool { return MediaGenerationDigest(v) == MediaGenerationDigest(params[dependency]) }) {
					return false
				}
			}
		}
	}
	return ycapi.ValidateMediaParameterConditions(contract, params) == nil
}
