package service

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMediaGenerationOfficialRateReferencesExactWanNoMaterialAggregate(t *testing.T) {
	originalFX, originalQuota := operation_setting.USDExchangeRate, common.QuotaPerUnit
	operation_setting.USDExchangeRate, common.QuotaPerUnit = 7.3, 500000
	t.Cleanup(func() { operation_setting.USDExchangeRate, common.QuotaPerUnit = originalFX, originalQuota })
	contract, ok := ycapi.LookupMediaContract("ycapi-wan-3-0")
	require.True(t, ok)
	expression := `u("spec") == "media-v2" && u("input_image_count") == 0 && u("input_video_seconds") == 0 && u("input_audio_seconds") == 0 ? (u("resolution") == "480p" ? tier("official480", u("total_output_seconds") * 0.3 / 7.3) : (u("resolution") == "720p" ? tier("official720", u("total_output_seconds") * 0.6 / 7.3) : tier("official1080", u("total_output_seconds") * 1.2 / 7.3))) : tier("quoted", u("vendor_credits") * 1.2 / 7.3)`
	policy := &model.ModelMediaRetailPolicy{SchemaVersion: 1, Policy: "reviewed_official_rate", ExpressionSHA256: billingexpr.ExprHashString(expression), LaneID: contract.NativeID + "@synthetic-rate:only", ContractSHA256: MediaGenerationDigest(contract), QualificationSHA256: strings.Repeat("a", 64), EvidenceSHA256: strings.Repeat("b", 64), CheckedAt: "2026-11-29"}
	rates := []struct{ resolution, price string }{{"480p", "0.3"}, {"720p", "0.6"}, {"1080p", "1.2"}}
	for _, rate := range rates {
		policy.RateRules = append(policy.RateRules, model.ModelMediaOfficialRateRule{OfficialModel: contract.NativeID, OfficialSKU: "wan3.0-video", OfficialRegion: "cn-beijing", Currency: "CNY", SourceURL: "https://help.aliyun.com/zh/model-studio/wan3-0-video", Resolution: rate.resolution, CNYPerSecond: rate.price, Meter: "total_output_seconds", AssetPolicy: "none"})
	}
	def := model.ModelConfiguration{ModelName: contract.ID, Kind: "video", Pricing: model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expression},
		MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: policy.LaneID, Intents: []string{"text"}, QualificationSHA256: policy.QualificationSHA256, ContractSHA256: policy.ContractSHA256, CheckedAt: policy.CheckedAt, RetailPolicy: policy}}
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
	require.NoError(t, validateMediaGenerationVendorExpression(expression))
	// These are reference arithmetic cases, not count>1 execution qualification.
	// The separate native batch policy must still admit the real operation.
	for _, selection := range []struct{ duration, count float64 }{{4, 1}, {30, 1}, {7, 3}, {30, 50}} {
		for _, rate := range rates {
			params := map[string]any{"mode": "text-to-video", "duration": fmt.Sprint(selection.duration), "count": selection.count, "resolution": rate.resolution, "aspect_ratio": "16:9"}
			facts := mediaGenerationUsage(contract, params, nil, ycapi.MediaIntentText)
			facts["output_count"], facts["total_output_seconds"], facts["vendor_credits"] = selection.count, selection.duration*selection.count, float64(2000)
			official, err := mediaGenerationOfficialRateTotal(policy, contract, params, facts, nil)
			require.NoError(t, err)
			assert.True(t, official.Equal(decimal.RequireFromString(rate.price).Mul(decimal.NewFromFloat(selection.duration*selection.count))))
			_, retail, _, err := mediaGenerationRetail(expression, facts, 1)
			require.NoError(t, err)
			proof, err := validateMediaGenerationRetailCost(def, contract, params, facts, nil, expression, decimal.NewFromInt(2000), retail, 1)
			require.NoError(t, err, "a same-SKU official loss follows the verified aggregate meter for every supported duration/count")
			assert.Equal(t, MediaGenerationDigest(policy), proof)
		}
	}
	params := map[string]any{"mode": "text-to-video", "duration": "5", "count": float64(1), "resolution": "480p", "aspect_ratio": "16:9"}
	facts := mediaGenerationUsage(contract, params, nil, ycapi.MediaIntentText)
	facts["output_count"], facts["total_output_seconds"], facts["vendor_credits"] = float64(1), float64(5), float64(2)
	def.MediaExecution.LanePolicy, def.MediaExecution.ParameterPolicy = "reviewed_model_scheduler", "reviewed_contract"
	def.MediaExecution.LaneID, policy.LaneID = "", ""
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
	_, retail, _, err := mediaGenerationRetail(expression, facts, 1)
	require.NoError(t, err)
	_, err = validateMediaGenerationRetailCost(def, contract, params, facts, nil, expression, decimal.NewFromInt(2), retail, 1)
	require.NoError(t, err, "the new reviewed rate explicitly covers same-model scheduler selection")
	for _, change := range []func(map[string]any, map[string]any){
		func(p, _ map[string]any) { p["quality"] = "unreviewed-premium-SKU" },
		func(p, _ map[string]any) { p["images"] = []string{"asset:original"} },
		func(_, f map[string]any) { f["input_video_seconds"] = float64(3) },
		func(_, f map[string]any) { f["total_output_seconds"] = float64(30) },
		func(_, f map[string]any) { f["output_count"] = float64(2) },
	} {
		p, f := maps.Clone(params), maps.Clone(facts)
		change(p, f)
		_, err := mediaGenerationOfficialRateTotal(policy, contract, p, f, nil)
		require.Error(t, err, "unknown price axes, references and changed count cannot borrow the no-material official rate")
	}
	other, _ := ycapi.LookupMediaContract("ycapi-wan-3-0-special")
	_, err = mediaGenerationOfficialRateTotal(policy, other, params, facts, nil)
	require.Error(t, err, "a special SKU never inherits the ordinary model's official price")
	policy.RateRules[0].OfficialRegion = "unreviewed-region"
	require.Error(t, model.ValidateModelMediaExecutionConfiguration(def))
}

func TestMediaGenerationVendorCreditsKeepOneExpressionAndApprovedCeiling(t *testing.T) {
	expression := `tier("yc_cost_plus20", u("vendor_credits") * 1.2 / 7.3)`
	rate, err := mediaGenerationVendorRate(map[string]any{"credits": map[string]any{"unit": "CREDIT", "per_usd": 7.2}})
	require.NoError(t, err)
	assert.Equal(t, "7.2", rate)
	_, err = mediaGenerationVendorRate(map[string]any{"credits": map[string]any{"unit": "USD", "per_usd": 7.2}})
	require.Error(t, err, "the platform FX or an unlabelled amount cannot replace supplier CREDIT conversion")
	estimate := map[string]any{"billing_mode": "token_metered", "effective_total_rmb": 1.0, "max_effective_total_rmb": 1.5, "max_total_rmb": 2.0, "required_freeze_rmb": 1.8,
		"channels": []any{map[string]any{"lane": "muse-video@synthetic:only", "is_delivery_head": true}}}
	bound, err := mediaGenerationVendorQuote(estimate, "muse-video@synthetic:only", rate)
	require.NoError(t, err)
	assert.Equal(t, "2", bound.MaximumCredits, "reserve the authoritative whole-order maximum, not just the representative estimate")
	frozen := MediaGenerationFrozen{CostCNY: "2", Facts: map[string]any{"vendor_credits": float64(2), "seconds": float64(30), "image_count": float64(50)}, VendorCost: bound}
	require.NoError(t, validateMediaGenerationVendorCost(frozen, expression))
	var stored MediaGenerationFrozen
	raw, err := common.Marshal(frozen)
	require.NoError(t, err)
	require.NoError(t, common.Unmarshal(raw, &stored))
	require.NoError(t, validateMediaGenerationVendorCost(stored, expression), "optional frozen cost metadata survives the existing JSON storage representation")
	price, _, err := billingexpr.RunExprWithRequest(expression, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: frozen.Facts})
	require.NoError(t, err)
	assert.InDelta(t, 2.4/7.3, price, 1e-12, "count50 and duration30 do not multiply a complete supplier quote again")
	for _, mutate := range []func(map[string]any){
		func(e map[string]any) { delete(e, "required_freeze_rmb") },
		func(e map[string]any) { e["max_total_rmb"] = math.Inf(1) },
		func(e map[string]any) { e["required_freeze_rmb"] = -1 },
		func(e map[string]any) { e["billing_mode"] = "unknown" },
		func(e map[string]any) {
			e["channels"] = []any{map[string]any{"lane": "muse-video@another:lane", "is_delivery_head": true}}
		},
	} {
		invalid := maps.Clone(estimate)
		mutate(invalid)
		_, err := mediaGenerationVendorQuote(invalid, "muse-video@synthetic:only", rate)
		require.Error(t, err)
	}
	stored.Facts["vendor_credits"] = float64(1)
	require.Error(t, validateMediaGenerationVendorCost(stored, expression), "mutating the bound whole-order fact cannot preserve quote validity")
	require.NoError(t, validateMediaGenerationVendorCost(MediaGenerationFrozen{}, `tier("legacy", u("seconds") * 0.1)`), "old frozen expressions need no new monetary fact")
	for _, expr := range []string{expression, `u("mode") == "text" ? tier("official", 0.1) : (` + expression + `)`, `tier("x", u("vendor_credits") * (1.2 / 7.3))`} {
		require.NoError(t, validateMediaGenerationVendorExpression(expr))
	}
	for _, expr := range []string{`tier("x", 100 - u("vendor_credits"))`, `tier("x", 1 / u("vendor_credits"))`, `u("vendor_credits") < 1 ? tier("high", 10) : tier("low", 1)`, `tier("x", u("vendor_credits") * u("seconds"))`} {
		require.Error(t, validateMediaGenerationVendorExpression(expr), "a reduced supplier cost cannot authorize a higher or doubly multiplied user charge")
	}
}

func TestMediaGenerationReviewedOfficialSpecificationExcludesOnlyProcurementAmount(t *testing.T) {
	def, contract, params, facts, metadata, expression := mediaRetailPolicyFixture(t)
	policy := def.MediaExecution.RetailPolicy
	policy.Policy = "reviewed_official_specification"
	facts["vendor_credits"] = float64(1)
	policy.Rules[0].SpecificationSHA256 = MediaGenerationReviewedOfficialSpecificationSHA(contract, params, facts, metadata)
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
	_, retail, _, err := mediaGenerationRetail(expression, facts, 1)
	require.NoError(t, err)
	for _, cost := range []string{"0.3", "1", "9"} {
		facts["vendor_credits"] = decimal.RequireFromString(cost).InexactFloat64()
		proof, err := validateMediaGenerationRetailCost(def, contract, params, facts, metadata, expression, decimal.RequireFromString(cost), retail, 1)
		require.NoError(t, err, "the reviewed official user price remains valid even if procurement cost changes")
		assert.Equal(t, MediaGenerationDigest(policy), proof)
	}
	changed := maps.Clone(facts)
	changed["input_image_count"] = float64(2)
	_, err = validateMediaGenerationRetailCost(def, contract, params, changed, metadata, expression, decimal.RequireFromString("9"), retail, 1)
	require.Error(t, err, "reference quantities cannot borrow another official specification")
	_, err = validateMediaGenerationRetailCost(def, contract, params, facts, metadata, expression, decimal.RequireFromString("9"), retail, 0.5)
	require.Error(t, err, "the official exception cannot enable an unapproved discounted/zero-ratio group")
}

func TestMediaGenerationSchedulerCannotBorrowFixedOfficialEvidence(t *testing.T) {
	for _, policy := range []string{"official_cap", "reviewed_official_specification"} {
		def, contract, params, facts, metadata, expression := mediaRetailPolicyFixture(t)
		def.MediaExecution.LanePolicy, def.MediaExecution.ParameterPolicy = "reviewed_model_scheduler", "reviewed_contract"
		def.MediaExecution.RetailPolicy.Policy = policy
		require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
		_, retail, _, err := mediaGenerationRetail(expression, facts, 1)
		require.NoError(t, err)
		_, err = validateMediaGenerationRetailCost(def, contract, params, facts, metadata, expression, decimal.RequireFromString("0.3"), retail, 1)
		require.Error(t, err, "a scheduler's newly selected head cannot inherit a historical single-lane loss grant")
	}
}

func TestMediaGenerationReviewPlanPreservesOldScopesAndSplitsLanes(t *testing.T) {
	contract, ok := ycapi.LookupMediaContract("ycapi-seedance-2-5-promo")
	require.True(t, ok)
	baseline := `tier("existing", u("seconds") * 0.01)`
	var controls map[string]any
	require.NoError(t, common.UnmarshalJsonStr(`{"properties":{"duration":{"type":"integer","enum":[15,30],"default":15},"mode":{"type":"string","enum":["text-to-video","reference"],"default":"reference"},"resolution":{"type":"string","enum":["720p"]},"aspect_ratio":{"type":"string","enum":["16:9","9:16"]},"count":{"type":"integer","maximum":2,"default":2},"reference_images":{"type":"array","items":{"type":"string"},"maxItems":2}}}`, &controls))
	def := model.ModelConfiguration{ModelName: contract.ID, Kind: "video", Parameters: controls, Pricing: model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": baseline, "unrelated.price.option": "keep-exact"}, MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: "previous-lane", QualificationSHA256: strings.Repeat("f", 64)}}
	input := MediaGenerationReviewInput{Existing: def, ExpectedRevision: strings.Repeat("a", 64), BaseVersion: strings.Repeat("b", 64), FXCNYPerUSD: "7.3"}
	for i, spec := range []struct{ resolution, lane, cost, meter string }{{"720p", "PS25", "26.04", "per_second"}, {"4k", "SSKX", "52.08", "per_second"}} {
		input.Rows = append(input.Rows, MediaGenerationReviewRow{ID: fmt.Sprintf("synthetic%d", i), Parameters: map[string]any{"duration": "30", "count": 1, "mode": "text-to-video", "resolution": spec.resolution, "quality": "标准", "aspect_ratio": "16:9"}, LaneID: contract.NativeID + "@" + spec.lane + ":default", ContractSHA256: MediaGenerationDigest(contract), QuoteRequestSHA256: MediaGenerationDigest(spec.resolution), QuoteResponseSHA256: strings.Repeat("d", 64), CostTotalCNY: spec.cost, BillingUnit: spec.meter})
	}
	before, err := common.Marshal(input)
	require.NoError(t, err)
	plan, err := PrepareMediaGenerationReviewPlan(input)
	require.NoError(t, err)
	assert.True(t, plan.ReviewOnly)
	assert.False(t, plan.CanApply)
	require.Len(t, plan.Candidates, 2, "the 4K quote cannot borrow the PS25 lane qualification")
	for _, candidate := range plan.Candidates {
		assert.True(t, candidate.ReviewOnly)
		assert.True(t, candidate.PendingQualification)
		assert.False(t, candidate.CanApply)
		assert.Equal(t, "keep-exact", candidate.Pricing["unrelated.price.option"])
		global := candidate.Parameters["properties"].(map[string]any)
		assert.Equal(t, float64(15), global["duration"].(map[string]any)["default"])
		assert.Equal(t, "reference", global["mode"].(map[string]any)["default"])
		assert.Equal(t, float64(2), global["count"].(map[string]any)["default"], "branch metadata cannot replace the existing top-level default consumed by preparation")
		expression := candidate.Pricing["billing_setting.billing_expr"].(string)
		assert.Contains(t, expression, baseline)
		assert.NotContains(t, expression, "output_count", "single-output pricing cannot opt into the separately qualified batch meters")
		for _, old := range []map[string]any{
			{"duration": "15", "count": 2, "mode": "text-to-video", "resolution": "720p", "aspect_ratio": "9:16"},
			{"duration": "15", "count": 1, "mode": "reference", "resolution": "720p", "aspect_ratio": "16:9", "images": []any{"original-image"}},
			{"duration": "30", "count": 1, "mode": "reference", "resolution": "720p", "aspect_ratio": "9:16", "images": []any{"original-image"}},
		} {
			require.NoError(t, validateMediaGenerationControls(contract, candidate.Parameters, old), "older independent non30/reference controls remain valid")
		}
		row := candidate.Rows[0]
		requested := maps.Clone(row.Parameters)
		require.NoError(t, validateMediaGenerationControls(contract, candidate.Parameters, requested))
		requested["aspect_ratio"] = "9:16"
		require.Error(t, validateMediaGenerationControls(contract, candidate.Parameters, requested), "unobserved30s ratio cannot pass an old broad branch")
		requested = maps.Clone(row.Parameters)
		requested["images"] = []any{"original-image"}
		require.Error(t, validateMediaGenerationControls(contract, candidate.Parameters, requested), "new30s text price cannot take reference materials")
		for _, intent := range []string{"text", "reference"} {
			facts := map[string]any{"seconds": float64(15), "intent": intent, "mode": "reference", "resolution": "720p", "aspect_ratio": "16:9", "quality": "标准", "input_image_count": float64(1), "input_video_seconds": float64(0), "input_audio_seconds": float64(0)}
			price, _, err := billingexpr.RunExprWithRequest(expression, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: facts})
			require.NoError(t, err)
			assert.InDelta(t, 0.15, price, 1e-12, "the original non30 expression remains the fallback")
		}
		facts := map[string]any{"seconds": float64(30), "intent": "text", "mode": "text-to-video", "resolution": row.Parameters["resolution"], "aspect_ratio": "16:9", "quality": "标准", "input_image_count": float64(0), "input_video_seconds": float64(0), "input_audio_seconds": float64(0)}
		price, _, err := billingexpr.RunExprWithRequest(expression, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: facts})
		require.NoError(t, err)
		assert.InDelta(t, decimal.RequireFromString(row.RetailTotalCNY).Div(decimal.RequireFromString("7.3")).InexactFloat64(), price, 1e-12, "aggregate30 price is charged once, not multiplied by30 again")
	}
	after, err := common.Marshal(input)
	require.NoError(t, err)
	assert.Equal(t, before, after, "preparation never changes the existing definition, qualifiers, prices or original rows")
	input.Rows[1].QuoteRequestSHA256 = input.Rows[0].QuoteRequestSHA256
	_, err = PrepareMediaGenerationReviewPlan(input)
	require.Error(t, err, "one original quote body cannot be reused as proof for a different resolution")
}

func TestMediaGenerationReviewPlanPricingEvidenceAndMissingBaseline(t *testing.T) {
	contract, ok := ycapi.LookupMediaContract("ycapi-muse-video")
	require.True(t, ok)
	row := MediaGenerationReviewRow{ID: "synthetic-per-work", Parameters: map[string]any{"duration": "30", "count": 1, "mode": "text-to-video", "resolution": "720p", "aspect_ratio": "16:9"}, LaneID: contract.NativeID + "@synthetic:only", ContractSHA256: MediaGenerationDigest(contract), QuoteRequestSHA256: strings.Repeat("c", 64), QuoteResponseSHA256: strings.Repeat("d", 64), CostTotalCNY: "1.071", BillingUnit: "per_call"}
	input := MediaGenerationReviewInput{Existing: model.ModelConfiguration{ModelName: contract.ID, Kind: "video", Pricing: model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": `tier("old", u("seconds") * 0.1)`}}, ExpectedRevision: strings.Repeat("a", 64), BaseVersion: strings.Repeat("b", 64), FXCNYPerUSD: "7.3", Rows: []MediaGenerationReviewRow{row}}
	plan, err := PrepareMediaGenerationReviewPlan(input)
	require.NoError(t, err)
	assert.Equal(t, "1.2852", plan.Candidates[0].Rows[0].RetailTotalCNY)
	assert.Equal(t, "1.2852", plan.Candidates[0].Rows[0].UnitPriceCNY)
	assert.Equal(t, 1, plan.Candidates[0].Rows[0].Quantity, "per-work prices never become per-second multipliers")
	input.Rows[0].Official = &MediaGenerationReviewOfficial{NativeModel: contract.NativeID, TotalCNY: "0.5", SourceURL: "https://example.com/synthetic-official-tariff", CheckedAt: "2026-11-28", EvidenceSHA256: strings.Repeat("e", 64), SpecificationSHA256: MediaGenerationReviewSpecificationSHA(contract.ID, row.Parameters)}
	plan, err = PrepareMediaGenerationReviewPlan(input)
	require.NoError(t, err)
	assert.Equal(t, "verified_official", plan.Candidates[0].Rows[0].Decision)
	assert.Equal(t, "0.5", plan.Candidates[0].Rows[0].RetailTotalCNY, "reviewed official below-cost total remains a proposal requiring exact execution evidence")
	for _, tc := range []struct {
		name string
		edit func(*MediaGenerationReviewInput)
	}{
		{"missing baseline cannot invent free fallback", func(i *MediaGenerationReviewInput) { i.Existing.Pricing = nil }},
		{"wrong contract", func(i *MediaGenerationReviewInput) { i.Rows[0].ContractSHA256 = strings.Repeat("f", 64) }},
		{"missing original quote evidence", func(i *MediaGenerationReviewInput) { i.Rows[0].QuoteResponseSHA256 = "" }},
		{"wrong native lane", func(i *MediaGenerationReviewInput) { i.Rows[0].LaneID = "another-model@synthetic:only" }},
		{"15s cannot become30 by multiplication", func(i *MediaGenerationReviewInput) { i.Rows[0].Parameters["duration"] = "15" }},
		{"reference material not reviewed", func(i *MediaGenerationReviewInput) { i.Rows[0].Parameters["images"] = []string{"original"} }},
		{"different official model", func(i *MediaGenerationReviewInput) { i.Rows[0].Official.NativeModel = "another-model" }},
		{"different official specification", func(i *MediaGenerationReviewInput) { i.Rows[0].Official.SpecificationSHA256 = strings.Repeat("f", 64) }},
		{"undated official price", func(i *MediaGenerationReviewInput) { i.Rows[0].Official.CheckedAt = "" }},
		{"private official source", func(i *MediaGenerationReviewInput) { i.Rows[0].Official.SourceURL = "https://127.0.0.1/prices" }},
		{"unknown FX", func(i *MediaGenerationReviewInput) { i.FXCNYPerUSD = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := common.Marshal(input)
			require.NoError(t, err)
			var invalid MediaGenerationReviewInput
			require.NoError(t, common.Unmarshal(raw, &invalid))
			tc.edit(&invalid)
			_, err = PrepareMediaGenerationReviewPlan(invalid)
			require.Error(t, err)
		})
	}
}

// Optional source-bound local handoff export. Normal CI still runs the compact
// behavioral cases above without reading machine-specific external data.
func TestMediaGenerationReviewPlanActualGoFixtureExport(t *testing.T) {
	inputPath, outputPath := os.Getenv("YC30_REVIEW_FIXTURE_INPUT"), os.Getenv("YC30_REVIEW_FIXTURE_OUTPUT")
	if inputPath == "" && outputPath == "" {
		t.Skip("local review fixture export is opt-in")
	}
	require.True(t, filepath.IsAbs(inputPath))
	require.True(t, filepath.IsAbs(outputPath))
	raw, err := os.ReadFile(inputPath)
	require.NoError(t, err)
	var inputs []MediaGenerationReviewInput
	require.NoError(t, common.Unmarshal(raw, &inputs))
	var plans []MediaGenerationReviewPlan
	rows := 0
	for _, input := range inputs {
		contract, ok := ycapi.LookupMediaContract(input.Existing.ModelName)
		require.True(t, ok)
		plan, err := PrepareMediaGenerationReviewPlan(input)
		require.NoError(t, err)
		for _, candidate := range plan.Candidates {
			assert.True(t, candidate.ReviewOnly)
			assert.False(t, candidate.CanApply)
			assert.True(t, candidate.PendingQualification)
			for _, row := range candidate.Rows {
				require.NoError(t, validateMediaGenerationControls(contract, candidate.Parameters, row.Parameters))
				rows++
			}
		}
		plans = append(plans, plan)
	}
	require.Len(t, plans, 11)
	require.Equal(t, 22, rows)
	output, err := common.Marshal(map[string]any{"synthetic": true, "fixture_kind": "actual-Go-local-review-plan-not-production-qualification", "models": len(plans), "rows": rows, "plans": plans})
	require.NoError(t, err)
	file, err := os.OpenFile(outputPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	require.NoError(t, err)
	_, err = file.Write(output)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

func mediaRetailPolicyFixture(t *testing.T) (model.ModelConfiguration, ycapi.MediaContract, map[string]any, map[string]any, map[string]ycapi.MediaAssetMetadata, string) {
	t.Helper()
	contract, ok := ycapi.LookupMediaContract("ycapi-gpt-image-2.6-flare")
	require.True(t, ok)
	metadata := map[string]ycapi.MediaAssetMetadata{"asset:synthetic-image": {Kind: "image", MIMEType: "image/png", Width: 512, Height: 512, Bytes: 1234}}
	params, err := ycapi.ValidateMediaContractParams(contract.ID, map[string]any{"mode": "image-edit", "prompt": "Synthetic blue cup", "images": []string{"asset:synthetic-image"}}, metadata)
	require.NoError(t, err)
	facts := mediaGenerationUsage(contract, params, metadata, ycapi.MediaIntentReference)
	expr := fmt.Sprintf(`tier("reviewed", u("image_count") * (0.2 / %g))`, operation_setting.USDExchangeRate)
	execution := &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: contract.NativeID + "@synthetic:only", Intents: []string{"reference"}, QualificationSHA256: strings.Repeat("a", 64), ContractSHA256: MediaGenerationDigest(contract), CheckedAt: "2026-11-26"}
	execution.RetailPolicy = &model.ModelMediaRetailPolicy{SchemaVersion: 1, Policy: "official_cap", ExpressionSHA256: billingexpr.ExprHashString(expr), LaneID: execution.LaneID, ContractSHA256: execution.ContractSHA256, QualificationSHA256: execution.QualificationSHA256, EvidenceSHA256: strings.Repeat("b", 64), CheckedAt: "2026-11-26", Rules: []model.ModelMediaRetailPolicyRule{{SpecificationSHA256: MediaGenerationRetailSpecificationSHA(contract, params, facts, metadata), OfficialTotalCNY: "0.2", OfficialModel: contract.NativeID, SourceURL: "https://example.com/synthetic-official-prices"}}}
	def := model.ModelConfiguration{ModelName: contract.ID, Kind: contract.Kind, MediaExecution: execution, Pricing: model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expr}}
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
	return def, contract, params, facts, metadata, expr
}

func TestMediaGenerationRetailPolicyRequiresExactReviewedOfficialCap(t *testing.T) {
	for _, tc := range []struct {
		name   string
		modify func(*model.ModelConfiguration, map[string]any, map[string]any, *string)
		ratio  float64
		cost   string
		allow  bool
		proof  bool
	}{
		{name: "same specification knowingly capped below procurement", ratio: 1, cost: "0.3", allow: true, proof: true},
		{name: "no policy cannot authorize a loss", ratio: 1, cost: "0.3", modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ *string) { d.MediaExecution.RetailPolicy = nil }},
		{name: "explicit disable restores the default guard", ratio: 1, cost: "0.3", modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ *string) {
			d.MediaExecution.RetailPolicy = &model.ModelMediaRetailPolicy{SchemaVersion: 1, Policy: "disabled"}
		}},
		{name: "different resolution has no wildcard exception", ratio: 1, cost: "0.3", modify: func(_ *model.ModelConfiguration, p, _ map[string]any, _ *string) { p["resolution"] = "2K" }},
		{name: "different count facts have no wildcard exception", ratio: 1, cost: "0.6", modify: func(_ *model.ModelConfiguration, _, f map[string]any, _ *string) { f["image_count"] = float64(2) }},
		{name: "an unmetered native format still belongs to the specification", ratio: 1, cost: "0.3", modify: func(_ *model.ModelConfiguration, p, _ map[string]any, _ *string) { p["output_format"] = "png" }},
		{name: "different actual provider expression cannot borrow evidence", ratio: 1, cost: "0.3", modify: func(_ *model.ModelConfiguration, _, _ map[string]any, e *string) { *e += " + 0" }},
		{name: "changed draft expression invalidates old evidence", ratio: 1, cost: "0.3", modify: func(d *model.ModelConfiguration, _, _ map[string]any, e *string) {
			*e += " + 0"
			d.Pricing["billing_setting.billing_expr"] = *e
		}},
		{name: "changed supplier lane invalidates old evidence", ratio: 1, cost: "0.3", modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ *string) {
			d.MediaExecution.LaneID += ":changed"
		}},
		{name: "changed native contract invalidates old evidence", ratio: 1, cost: "0.3", modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ *string) {
			d.MediaExecution.ContractSHA256 = strings.Repeat("c", 64)
		}},
		{name: "changed execution qualification invalidates old evidence", ratio: 1, cost: "0.3", modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ *string) {
			d.MediaExecution.QualificationSHA256 = strings.Repeat("c", 64)
		}},
		{name: "another official model is not same-model evidence", ratio: 1, cost: "0.3", modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ *string) {
			d.MediaExecution.RetailPolicy.Rules[0].OfficialModel = "another-model"
		}},
		{name: "below official is not the approved official cap", ratio: 1, cost: "0.4", modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ *string) {
			d.MediaExecution.RetailPolicy.Rules[0].OfficialTotalCNY = "0.3"
		}},
		{name: "group discount cannot authorize an extra loss", ratio: 0.5, cost: "0.3"},
		{name: "a nonloss tariff needs no policy exception", ratio: 1, cost: "0.1", allow: true},
		{name: "group markup retains original expression and rounding", ratio: 2, cost: "0.3", allow: true},
		{name: "markup still below procurement uses only reviewed base cap", ratio: 1.1, cost: "0.4", allow: true, proof: true},
		{name: "missing official evidence is not invented", ratio: 1, cost: "0.3", modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ *string) {
			d.MediaExecution.RetailPolicy.Rules[0].OfficialTotalCNY = ""
		}},
		{name: "oversized official amount cannot overflow into acceptance", ratio: 1, cost: "1000000000000000000", modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ *string) {
			d.MediaExecution.RetailPolicy.Rules[0].OfficialTotalCNY = "999999999999999999"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def, contract, params, facts, metadata, expr := mediaRetailPolicyFixture(t)
			if tc.modify != nil {
				tc.modify(&def, params, facts, &expr)
			}
			before, err := common.Marshal(def)
			require.NoError(t, err)
			_, retail, _, err := mediaGenerationRetail(expr, facts, tc.ratio)
			require.NoError(t, err)
			proof, err := validateMediaGenerationRetailCost(def, contract, params, facts, metadata, expr, decimal.RequireFromString(tc.cost), retail, tc.ratio)
			if tc.allow {
				require.NoError(t, err)
				if tc.proof {
					assert.Equal(t, MediaGenerationDigest(def.MediaExecution.RetailPolicy), proof)
				} else {
					assert.Empty(t, proof)
				}
			} else {
				require.EqualError(t, err, "model_price_unavailable")
				assert.Empty(t, proof)
			}
			after, err := common.Marshal(def)
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after), "admission never rewrites prices, cost evidence, or execution configuration")
		})
	}
}

func TestMediaGenerationRetailPolicyEvidenceValidationAndPrivateSpecification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		modify func(*model.ModelMediaRetailPolicy)
	}{
		{"missing provenance", func(p *model.ModelMediaRetailPolicy) { p.EvidenceSHA256 = "" }},
		{"invalid real calendar date", func(p *model.ModelMediaRetailPolicy) { p.CheckedAt = "2026-02-30" }},
		{"future review date", func(p *model.ModelMediaRetailPolicy) { p.CheckedAt = "9999-01-01" }},
		{"credential in source authority", func(p *model.ModelMediaRetailPolicy) { p.Rules[0].SourceURL = "https://secret@example.com/prices" }},
		{"credential in source query", func(p *model.ModelMediaRetailPolicy) {
			p.Rules[0].SourceURL = "https://example.com/prices?api_key=secret"
		}},
		{"private source host", func(p *model.ModelMediaRetailPolicy) { p.Rules[0].SourceURL = "https://127.0.0.1/prices" }},
		{"duplicate exact specification", func(p *model.ModelMediaRetailPolicy) { p.Rules = append(p.Rules, p.Rules[0]) }},
		{"disabled cannot smuggle active evidence", func(p *model.ModelMediaRetailPolicy) { p.Policy = "disabled" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def, _, _, _, _, _ := mediaRetailPolicyFixture(t)
			tc.modify(def.MediaExecution.RetailPolicy)
			require.Error(t, model.ValidateModelMediaExecutionConfiguration(def))
		})
	}
	t.Run("normal provider override is the actual expression binding", func(t *testing.T) {
		def, _, _, _, _, expr := mediaRetailPolicyFixture(t)
		def.Pricing["billing_setting.billing_expr"] = "outdated inherited price"
		def.Pricing[billing_setting.PluginBillingExprOption] = map[string]any{"ycapi": expr}
		require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
		def.Pricing[billing_setting.PluginBillingExprOption] = map[string]any{"ycapi": expr + " + 0"}
		require.Error(t, model.ValidateModelMediaExecutionConfiguration(def))
	})
	t.Run("prompt and authorized asset URLs are absent but quantities remain bound", func(t *testing.T) {
		_, contract, params, facts, metadata, _ := mediaRetailPolicyFixture(t)
		original := MediaGenerationRetailSpecificationSHA(contract, params, facts, metadata)
		changed := maps.Clone(params)
		changed["prompt"] = "A different private request"
		changed["negative_prompt"] = "Private excluded content"
		changed["images"] = []string{"https://example.invalid/other-private-asset?token=secret"}
		changedMetadata := map[string]ycapi.MediaAssetMetadata{"https://example.invalid/other-private-asset?token=secret": metadata["asset:synthetic-image"]}
		assert.Equal(t, original, MediaGenerationRetailSpecificationSHA(contract, changed, facts, changedMetadata))
		newFacts := maps.Clone(facts)
		newFacts["input_image_count"] = float64(2)
		assert.NotEqual(t, original, MediaGenerationRetailSpecificationSHA(contract, changed, newFacts, changedMetadata))
		assert.Empty(t, MediaGenerationRetailSpecificationSHA(contract, params, facts, nil), "an asset URL is not evidence of its probed input specification")
		larger := maps.Clone(metadata)
		measured := larger["asset:synthetic-image"]
		measured.Width = 1024
		larger["asset:synthetic-image"] = measured
		assert.NotEqual(t, original, MediaGenerationRetailSpecificationSHA(contract, params, facts, larger))
		changed["extra"] = "opaque supplier extension"
		assert.Empty(t, MediaGenerationRetailSpecificationSHA(contract, changed, facts, changedMetadata), "unknown opaque controls cannot borrow a reviewed specification")
	})
	t.Run("missing or changed input measurements cannot authorize a loss", func(t *testing.T) {
		def, contract, params, facts, metadata, expr := mediaRetailPolicyFixture(t)
		_, retail, _, err := mediaGenerationRetail(expr, facts, 1)
		require.NoError(t, err)
		for _, measurements := range []map[string]ycapi.MediaAssetMetadata{nil, {"asset:synthetic-image": {Kind: "image", MIMEType: "image/png", Width: 1024, Height: 512}}} {
			proof, err := validateMediaGenerationRetailCost(def, contract, params, facts, measurements, expr, decimal.RequireFromString("0.3"), retail, 1)
			require.EqualError(t, err, "model_price_unavailable")
			assert.Empty(t, proof)
		}
		second := metadata["asset:synthetic-image"]
		second.Width = 1024
		metadata["asset:second-image"] = second
		params["mode"], params["images"] = "multi-reference", []string{"asset:synthetic-image", "asset:second-image"}
		facts["input_image_count"] = float64(2)
		ordered := MediaGenerationRetailSpecificationSHA(contract, params, facts, metadata)
		require.NotEmpty(t, ordered)
		params["images"] = []string{"asset:second-image", "asset:synthetic-image"}
		assert.NotEqual(t, ordered, MediaGenerationRetailSpecificationSHA(contract, params, facts, metadata), "reference role and order must remain part of the approved input specification")
	})
	t.Run("missing official uses the existing explicit cost plus twenty percent tariff", func(t *testing.T) {
		def, contract, params, facts, metadata, _ := mediaRetailPolicyFixture(t)
		def.MediaExecution.RetailPolicy = nil
		expr := fmt.Sprintf(`tier("cost_plus_twenty_percent", u("image_count") * (0.36 / %g))`, operation_setting.USDExchangeRate)
		def.Pricing["billing_setting.billing_expr"] = expr
		quota, retail, _, err := mediaGenerationRetail(expr, facts, 1)
		require.NoError(t, err)
		expected, clamp := common.QuotaFromDecimalChecked(decimal.NewFromFloat(0.36).Div(decimal.NewFromFloat(operation_setting.USDExchangeRate)).Mul(decimal.NewFromFloat(common.QuotaPerUnit)))
		require.Nil(t, clamp)
		assert.Equal(t, expected, quota)
		proof, err := validateMediaGenerationRetailCost(def, contract, params, facts, metadata, expr, decimal.RequireFromString("0.3"), retail, 1)
		require.NoError(t, err)
		assert.Empty(t, proof, "no official source or new monetary rule is fabricated")
	})
	t.Run("invalid conversion cannot produce a quota or panic", func(t *testing.T) {
		_, _, _, facts, _, expr := mediaRetailPolicyFixture(t)
		originalFX, originalUnit := operation_setting.USDExchangeRate, common.QuotaPerUnit
		t.Cleanup(func() { operation_setting.USDExchangeRate, common.QuotaPerUnit = originalFX, originalUnit })
		for _, invalid := range []float64{math.NaN(), math.Inf(1), 0, -1} {
			operation_setting.USDExchangeRate = invalid
			_, _, _, err := mediaGenerationRetail(expr, facts, 1)
			require.Error(t, err)
			operation_setting.USDExchangeRate = originalFX
			common.QuotaPerUnit = invalid
			_, _, _, err = mediaGenerationRetail(expr, facts, 1)
			require.Error(t, err)
			common.QuotaPerUnit = originalUnit
		}
	})
}

func TestMediaGenerationRetailPolicyPreservesExactLegacySingleVideoEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		allow  bool
		modify func(*model.ModelConfiguration, map[string]any, map[string]any, map[string]ycapi.MediaAssetMetadata, *string)
	}{
		{name: "host aggregate defaults retain the original single video rule", allow: true},
		{name: "current exact specification remains valid", allow: true, modify: func(d *model.ModelConfiguration, p, f map[string]any, m map[string]ycapi.MediaAssetMetadata, _ *string) {
			c, _ := ycapi.LookupMediaContract(d.ModelName)
			d.MediaExecution.RetailPolicy.Rules[0].SpecificationSHA256 = MediaGenerationRetailSpecificationSHA(c, p, f, m)
		}},
		{name: "an explicit disabled batch policy remains single", allow: true, modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ map[string]ycapi.MediaAssetMetadata, _ *string) {
			d.MediaExecution.BatchPolicy = &model.ModelMediaBatchPolicy{SchemaVersion: 1, Policy: "disabled"}
		}},
		{name: "changed resolution cannot borrow old evidence", modify: func(_ *model.ModelConfiguration, p, _ map[string]any, _ map[string]ycapi.MediaAssetMetadata, _ *string) {
			p["resolution"] = "720p"
		}},
		{name: "changed measured image cannot borrow old evidence", modify: func(_ *model.ModelConfiguration, _, _ map[string]any, m map[string]ycapi.MediaAssetMetadata, _ *string) {
			image := m["asset:synthetic-image"]
			image.Width = 1024
			m["asset:synthetic-image"] = image
		}},
		{name: "changed reference quantity stays bound", modify: func(_ *model.ModelConfiguration, _, f map[string]any, _ map[string]ycapi.MediaAssetMetadata, _ *string) {
			f["input_image_count"] = float64(2)
		}},
		{name: "all other facts remain bound", modify: func(_ *model.ModelConfiguration, _, f map[string]any, _ map[string]ycapi.MediaAssetMetadata, _ *string) {
			f["generate_audio"] = true
		}},
		{name: "unknown facts are not stripped", modify: func(_ *model.ModelConfiguration, _, f map[string]any, _ map[string]ycapi.MediaAssetMetadata, _ *string) {
			f["new_unreviewed_fact"] = true
		}},
		{name: "output count two cannot inherit a single rule", modify: func(_ *model.ModelConfiguration, _, f map[string]any, _ map[string]ycapi.MediaAssetMetadata, _ *string) {
			f["output_count"] = float64(2)
		}},
		{name: "native count two cannot inherit a single rule", modify: func(_ *model.ModelConfiguration, p, _ map[string]any, _ map[string]ycapi.MediaAssetMetadata, _ *string) {
			p["count"] = float64(2)
		}},
		{name: "a known aggregate duration is not the host zero default", modify: func(_ *model.ModelConfiguration, _, f map[string]any, _ map[string]ycapi.MediaAssetMetadata, _ *string) {
			f["total_output_seconds"] = float64(5)
		}},
		{name: "missing only one aggregate fact is not the host pair", modify: func(_ *model.ModelConfiguration, _, f map[string]any, _ map[string]ycapi.MediaAssetMetadata, _ *string) {
			delete(f, "output_count")
		}},
		{name: "strings are not host numeric defaults", modify: func(_ *model.ModelConfiguration, _, f map[string]any, _ map[string]ycapi.MediaAssetMetadata, _ *string) {
			f["output_count"] = "1"
		}},
		{name: "legacy facts without either new key still match directly", allow: true, modify: func(_ *model.ModelConfiguration, _, f map[string]any, _ map[string]ycapi.MediaAssetMetadata, _ *string) {
			delete(f, "output_count")
			delete(f, "total_output_seconds")
		}},
		{name: "the new aggregate seconds meter cannot inherit old evidence", modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ map[string]ycapi.MediaAssetMetadata, e *string) {
			*e += ` + u("total_output_seconds") * 0.01`
			d.Pricing["billing_setting.billing_expr"] = *e
			d.MediaExecution.RetailPolicy.ExpressionSHA256 = billingexpr.ExprHashString(*e)
		}},
		{name: "a new meter cannot inherit the old facts", modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ map[string]ycapi.MediaAssetMetadata, e *string) {
			*e = fmt.Sprintf(`tier("reviewed", u("output_count") * (0.2 / %g))`, operation_setting.USDExchangeRate)
			d.Pricing["billing_setting.billing_expr"] = *e
			d.MediaExecution.RetailPolicy.ExpressionSHA256 = billingexpr.ExprHashString(*e)
		}},
		{name: "an active qualified batch cannot inherit the old facts", modify: func(d *model.ModelConfiguration, _, _ map[string]any, _ map[string]ycapi.MediaAssetMetadata, e *string) {
			*e = fmt.Sprintf(`tier("reviewed", u("output_count") * (0.2 / %g))`, operation_setting.USDExchangeRate)
			d.Pricing["billing_setting.billing_expr"] = *e
			d.MediaExecution.RetailPolicy.ExpressionSHA256 = billingexpr.ExprHashString(*e)
			v := d.MediaExecution
			v.BatchPolicy = &model.ModelMediaBatchPolicy{SchemaVersion: 1, Policy: "qualified_native_batch", MaxCount: 2, Meter: "output_count", Modes: []string{"first-frame"}, AdmissionUnit: "native_operation", DurationBasis: "unmetered", OutputContract: "ordered_unique_video_payloads_v1", ExpressionSHA256: billingexpr.ExprHashString(*e), LaneID: v.LaneID, ContractSHA256: v.ContractSHA256, QualificationSHA256: v.QualificationSHA256, EvidenceSHA256: strings.Repeat("c", 64), CheckedAt: "2026-11-27"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contract, ok := ycapi.LookupMediaContract("ycapi-seedance-2-5")
			require.True(t, ok)
			metadata := map[string]ycapi.MediaAssetMetadata{"asset:synthetic-image": {Kind: "image", MIMEType: "image/png", Width: 512, Height: 512, Bytes: 1234}}
			params, err := ycapi.ValidateMediaContractParams(contract.ID, map[string]any{"mode": "first-frame", "prompt": "Synthetic blue cup", "duration": "5", "images": []string{"asset:synthetic-image"}}, metadata)
			require.NoError(t, err)
			legacyFacts := mediaGenerationUsage(contract, params, metadata, ycapi.MediaIntentFrames)
			require.NotContains(t, legacyFacts, "output_count")
			require.NotContains(t, legacyFacts, "total_output_seconds")
			expr := fmt.Sprintf(`tier("reviewed", u("seconds") * (0.04 / %g))`, operation_setting.USDExchangeRate)
			execution := &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: contract.NativeID + "@synthetic:legacy", Intents: []string{"frames"}, QualificationSHA256: strings.Repeat("a", 64), ContractSHA256: MediaGenerationDigest(contract), CheckedAt: "2026-11-27"}
			oldSHA := MediaGenerationRetailSpecificationSHA(contract, params, legacyFacts, metadata)
			require.NotEmpty(t, oldSHA)
			execution.RetailPolicy = &model.ModelMediaRetailPolicy{SchemaVersion: 1, Policy: "official_cap", ExpressionSHA256: billingexpr.ExprHashString(expr), LaneID: execution.LaneID, ContractSHA256: execution.ContractSHA256, QualificationSHA256: execution.QualificationSHA256, EvidenceSHA256: strings.Repeat("b", 64), CheckedAt: "2026-11-27", Rules: []model.ModelMediaRetailPolicyRule{{SpecificationSHA256: oldSHA, OfficialTotalCNY: "0.2", OfficialModel: contract.NativeID, SourceURL: "https://example.com/synthetic-official-prices"}}}
			def := model.ModelConfiguration{ModelName: contract.ID, Kind: "video", MediaExecution: execution, Pricing: model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expr}}
			facts := maps.Clone(legacyFacts)
			facts["output_count"], facts["total_output_seconds"] = float64(1), float64(0)
			require.NotEqual(t, oldSHA, MediaGenerationRetailSpecificationSHA(contract, params, facts, metadata), "public specification hashing keeps all current facts")
			if tc.modify != nil {
				tc.modify(&def, params, facts, metadata, &expr)
			}
			require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def), "negative cases must have otherwise valid evidence/configuration")
			before := MediaGenerationDigest([]any{def, params, facts, metadata})
			_, retail, _, err := mediaGenerationRetail(expr, facts, 1)
			require.NoError(t, err)
			proof, err := validateMediaGenerationRetailCost(def, contract, params, facts, metadata, expr, decimal.RequireFromString("0.3"), retail, 1)
			if tc.allow {
				require.NoError(t, err)
				assert.Equal(t, MediaGenerationDigest(def.MediaExecution.RetailPolicy), proof)
			} else {
				require.EqualError(t, err, "model_price_unavailable")
				assert.Empty(t, proof)
			}
			assert.Equal(t, before, MediaGenerationDigest([]any{def, params, facts, metadata}), "admission cannot rewrite old rules, prices, facts or measured assets")
		})
	}
}
