package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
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
			require.ErrorIs(t, err, ErrMediaPricePolicyUnavailable, "official reference arithmetic cannot authorize a below-cost charge")
			assert.Empty(t, proof)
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
	proof, err := validateMediaGenerationRetailCost(def, contract, params, facts, nil, expression, decimal.NewFromInt(2), retail, 1)
	require.ErrorIs(t, err, ErrMediaPricePolicyUnavailable, "a scheduler does not grant an official below-cost exception")
	assert.Empty(t, proof)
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
	reviewedSHA := policy.Rules[0].SpecificationSHA256
	for _, cost := range []string{"0.3", "1", "9"} {
		facts["vendor_credits"] = decimal.RequireFromString(cost).InexactFloat64()
		assert.Equal(t, reviewedSHA, MediaGenerationReviewedOfficialSpecificationSHA(contract, params, facts, metadata), "procurement changes do not alter the public selection reference")
	}
	proof, err := validateMediaGenerationRetailCost(def, contract, params, facts, metadata, expression, decimal.RequireFromString("9"), retail, 1)
	require.ErrorIs(t, err, ErrMediaPricePolicyUnavailable, "a stable official reference cannot authorize a loss")
	assert.Empty(t, proof)
	changed := maps.Clone(facts)
	changed["input_image_count"] = float64(2)
	assert.NotEqual(t, reviewedSHA, MediaGenerationReviewedOfficialSpecificationSHA(contract, params, changed, metadata), "reference quantities remain part of the public selection reference")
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
	assert.Equal(t, "0.5", plan.Candidates[0].Rows[0].RetailTotalCNY, "reviewed official reference remains a review-only proposal, not authority to charge below cost")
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

func TestMediaGenerationRetailPolicyCannotOverrideStrictCostGuard(t *testing.T) {
	def, contract, params, facts, metadata, expr := mediaRetailPolicyFixture(t)
	before := MediaGenerationDigest([]any{def, params, facts, metadata})
	_, retail, _, err := mediaGenerationRetail(expr, facts, 1)
	require.NoError(t, err)
	proof, err := validateMediaGenerationRetailCost(def, contract, params, facts, metadata, expr, decimal.RequireFromString("0.3"), retail, 1)
	require.ErrorIs(t, err, ErrMediaPricePolicyUnavailable, "exact official evidence cannot authorize a loss")
	assert.Empty(t, proof)
	_, err = validateMediaGenerationRetailCost(def, contract, params, facts, metadata, expr, retail, retail, 1)
	require.ErrorIs(t, err, ErrMediaPricePolicyUnavailable, "equality is not a positive margin")
	proof, err = validateMediaGenerationRetailCost(def, contract, params, facts, metadata, expr, decimal.RequireFromString("0.1"), retail, 1)
	require.NoError(t, err)
	assert.Empty(t, proof, "a profitable tariff requires no official exception")
	_, markup, _, err := mediaGenerationRetail(expr, facts, 2)
	require.NoError(t, err)
	proof, err = validateMediaGenerationRetailCost(def, contract, params, facts, metadata, expr, decimal.RequireFromString("0.3"), markup, 2)
	require.NoError(t, err, "a profitable group markup retains its original expression and rounding")
	assert.Empty(t, proof)
	assert.Equal(t, before, MediaGenerationDigest([]any{def, params, facts, metadata}), "admission never rewrites prices, cost evidence, execution configuration or measured assets")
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
	t.Run("reference measurements and order remain part of the specification", func(t *testing.T) {
		_, contract, params, facts, metadata, _ := mediaRetailPolicyFixture(t)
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

func TestMediaGenerationRetailSpecificationKeepsLegacyAndAggregateFactsDistinct(t *testing.T) {
	contract, ok := ycapi.LookupMediaContract("ycapi-seedance-2-5")
	require.True(t, ok)
	metadata := map[string]ycapi.MediaAssetMetadata{"asset:synthetic-image": {Kind: "image", MIMEType: "image/png", Width: 512, Height: 512, Bytes: 1234}}
	params, err := ycapi.ValidateMediaContractParams(contract.ID, map[string]any{"mode": "first-frame", "prompt": "Synthetic blue cup", "duration": "5", "images": []string{"asset:synthetic-image"}}, metadata)
	require.NoError(t, err)
	legacyFacts := mediaGenerationUsage(contract, params, metadata, ycapi.MediaIntentFrames)
	require.NotContains(t, legacyFacts, "output_count")
	require.NotContains(t, legacyFacts, "total_output_seconds")
	legacySHA := MediaGenerationRetailSpecificationSHA(contract, params, legacyFacts, metadata)
	require.NotEmpty(t, legacySHA)
	facts := maps.Clone(legacyFacts)
	facts["output_count"], facts["total_output_seconds"] = float64(1), float64(0)
	assert.NotEqual(t, legacySHA, MediaGenerationRetailSpecificationSHA(contract, params, facts, metadata), "public specification hashing keeps all current facts")
	delete(facts, "output_count")
	delete(facts, "total_output_seconds")
	assert.Equal(t, legacySHA, MediaGenerationRetailSpecificationSHA(contract, params, facts, metadata), "unchanged legacy facts keep their original specification identity")
}

func TestMediaGenerationStrictMarginFrozenWholeOrderPolicy(t *testing.T) {
	oldFX, oldQuota := operation_setting.USDExchangeRate, common.QuotaPerUnit
	operation_setting.USDExchangeRate, common.QuotaPerUnit = 7.3, 500000
	t.Cleanup(func() { operation_setting.USDExchangeRate, common.QuotaPerUnit = oldFX, oldQuota })
	vendor := &MediaGenerationVendorCost{SchemaVersion: 1, Unit: "CREDIT", PerUSD: "7.2", MaximumCredits: "2", QuoteSHA256: strings.Repeat("a", 64), BalanceRateSHA256: MediaGenerationDigest([]any{"CREDIT", "7.2"})}
	for _, tc := range []struct {
		name, expr, policy string
		ratio              float64
		zeroQuota          int
	}{
		{"profitable fixed price unchanged", `tier("fixed", 0.5)`, "preserve", 1, 250000},
		{"low fixed request tariff retained", `tier("fixed", 0.1)`, "cost_plus20_margin", 1, 50000},
		{"low mixed request tariff retained", `tier("fixed", u("vendor_credits") * 0.5 / 7.2 + 0.1)`, "cost_plus20_margin", 1, 50000},
		{"profitable 1.5 coefficient preserved", `tier("profit", u("vendor_credits") * 1.5 / 7.2)`, "preserve_with_margin", 1, 0},
		{"existing mixed request tariff retained", `tier("profit", u("vendor_credits") * 1.5 / 7.2 + 0.0000012)`, "preserve_with_margin", 1, 1},
		{"discounted loss replaced", `tier("discount", u("vendor_credits") * 1.5 / 7.2)`, "cost_plus20_margin", .5, 0},
		{"equality replaced", `tier("equal", u("vendor_credits") / 7.2)`, "cost_plus20_margin", 1, 0},
		{"crossing price selected before quote", `tier("cross", u("vendor_credits") * 2 / 7.2 - 0.1)`, "cost_plus20_margin", 1, 0},
		{"floating cancellation cannot prove profitability", `(tier("cancel", u("vendor_credits") * 1.5 / 7.2 + 1000000000000000)) - 1000000000000000`, "cost_plus20_margin", 1, 0},
		{"versioned profitable coefficient preserved", `v1:tier("profit", u("vendor_credits") * 1.5 / 7.2)`, "preserve_with_margin", 1, 0},
		{"negative constant addition cannot prove profitability", `tier("add_cancel", (u("vendor_credits") + 10000000000000000) + (-10000000000000000))`, "cost_plus20_margin", 1, 0},
		{"subnormal intermediate cannot prove profitability", `tier("underflow", u("vendor_credits") * 2 * 1e-323 / 1e-323)`, "cost_plus20_margin", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := map[string]any{"spec": "media-v2", "vendor_credits": float64(2), "seconds": float64(30), "output_count": float64(50)}
			policy, quota, retail, err := buildMediaGenerationStrictMargin(tc.expr, facts, tc.ratio, vendor)
			require.NoError(t, err)
			assert.Equal(t, tc.policy, policy.Policy)
			assert.True(t, mediaGenerationStrictMoney(quota, decimal.NewFromInt(2), vendor, policy))
			if tc.policy == "preserve" {
				assert.Equal(t, 250000, quota)
				assert.Equal(t, tc.expr, policy.Expression)
				assert.Equal(t, 0, policy.MinimumMarginQuota)
			}
			if tc.policy == "preserve_with_margin" {
				_, body := billingexpr.ParseExprVersion(tc.expr)
				assert.Contains(t, policy.Expression, body)
				assert.Equal(t, tc.ratio, policy.EffectiveGroupRatio)
			}
			if tc.policy == "cost_plus20_margin" {
				assert.Equal(t, float64(1), policy.EffectiveGroupRatio)
				assert.Equal(t, 166668, quota, "replacement maximum is cost times 1.2 plus rounding margin, without adding an old fixed fee")
			}
			frozen := MediaGenerationFrozen{Facts: facts, StrictMargin: policy, VendorCost: vendor, RetailPolicySHA256: MediaGenerationDigest(policy), CostCNY: decimal.NewFromInt(2).Mul(decimal.RequireFromString("7.3")).DivRound(decimal.RequireFromString("7.2"), 24).String()}
			q := model.MediaGenerationQuote{QuoteID: "mgq_06fc-zero-preserving", ClientOpID: "3d5651b4-509a-43bb-8f52-41bc5fc55632", CostCNY: frozen.CostCNY, Model: "ycapi-muse-video", ChannelID: 42, CredentialDigest: common.GenerateHMAC("media-v2-key:synthetic-key"), ReserveQuota: int64(quota), RetailCNY: retail.String(), PricingVersion: mediaGenerationStrictPricingVersion(policy)}
			require.NoError(t, validateMediaGenerationStrictQuote(&q, frozen, tc.expr))
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Set(mediaGenerationPrivateContextKey, mediaGenerationContext{Quote: q, Frozen: frozen})
			info := &relaycommon.RelayInfo{OriginModelName: q.Model, ChannelMeta: &relaycommon.ChannelMeta{ChannelId: q.ChannelID, ApiKey: "synthetic-key"}, TieredBillingSnapshot: &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: tc.expr, ExprHash: billingexpr.ExprHashString(tc.expr), GroupRatio: tc.ratio, QuotaPerUnit: common.QuotaPerUnit, TaskUsageBilling: true, UsageFacts: facts}}
			require.NoError(t, ValidateMediaGenerationQuotedPrice(c, info))
			assert.Equal(t, quota, info.PriceData.Quota)
			for _, actual := range []float64{0, .00000001, 7.2 / 1000000, 2 * 7.2 / 1000000, .01, .49, .5, 1, 2} {
				result, usage, err := EvaluateTaskCompletionUsage(info.TieredBillingSnapshot, map[string]any{"vendor_credits": actual})
				require.NoError(t, err)
				if actual == 0 {
					assert.Equal(t, tc.zeroQuota, result.ActualQuotaAfterGroup, "zero supplier usage retains the original rounded request tariff")
				} else {
					assert.True(t, mediaGenerationStrictMoney(result.ActualQuotaAfterGroup, decimal.NewFromFloat(actual), vendor, policy), "actual credits %g", actual)
				}
				assert.LessOrEqual(t, result.ActualQuotaAfterGroup, quota, "completion never exceeds the original quote")
				assert.Equal(t, float64(50), usage["output_count"])
				assert.Equal(t, float64(30), usage["seconds"])
			}
			assert.Equal(t, "3d5651b4-509a-43bb-8f52-41bc5fc55632", q.ClientOpID, "settlement retains the original operation")
			changed := maps.Clone(facts)
			changed["seconds"], changed["output_count"] = float64(900), float64(1)
			if tc.policy == "cost_plus20_margin" {
				other, _, err := mediaGenerationStrictPrice(policy, changed)
				require.NoError(t, err)
				assert.Equal(t, quota, other, "whole order money is never multiplied by seconds/count")
			}
		})
	}
}

func TestMediaGenerationStrictMarginDoesNotInventPaidFreeOffers(t *testing.T) {
	oldFX, oldQuota := operation_setting.USDExchangeRate, common.QuotaPerUnit
	operation_setting.USDExchangeRate, common.QuotaPerUnit = 7.3, 500000
	t.Cleanup(func() { operation_setting.USDExchangeRate, common.QuotaPerUnit = oldFX, oldQuota })
	vendor := &MediaGenerationVendorCost{SchemaVersion: 1, Unit: "CREDIT", PerUSD: "7.2", MaximumCredits: "2", QuoteSHA256: strings.Repeat("a", 64), BalanceRateSHA256: MediaGenerationDigest([]any{"CREDIT", "7.2"})}
	facts := map[string]any{"spec": "media-v2", "vendor_credits": float64(2)}
	for _, tc := range []struct {
		name, expression string
		ratio            float64
	}{
		{"zero group", `tier("retail", u("vendor_credits") * 1.5 / 7.2)`, 0},
		{"explicit free constant", `tier("free", 0)`, 1},
		{"zero credit tariff", `tier("free", u("vendor_credits") * 0)`, 1},
		{"cancelled original charge is not a paid offer", `tier("cancel", (u("vendor_credits") + 100000000000000000) + (-100000000000000000))`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, quota, retail, err := buildMediaGenerationStrictMargin(tc.expression, facts, tc.ratio, vendor)
			require.ErrorIs(t, err, ErrMediaPricePolicyUnavailable)
			assert.Zero(t, quota, "free entrance is refused, never replaced by a positive quote")
			assert.True(t, retail.IsZero())
		})
	}
}

func TestSupplierLiabilityWholeOrderGuard(t *testing.T) {
	for _, tc := range []struct {
		name, amount, currency, perUSD string
		quota                          int
		valid                          bool
	}{
		{"CNY strictly above", "1.459", "CNY", "", 100000, true},
		{"CNY equality", "1.46", "CNY", "", 100000, false},
		{"USD strictly above", "0.199999", "USD", "", 100000, true},
		{"USD equality", "0.2", "USD", "", 100000, false},
		{"CREDIT strictly above", "1.439999", "CREDIT", "7.2", 100000, true},
		{"CREDIT equality", "1.44", "CREDIT", "7.2", 100000, false},
		{"zero charge is not a strict sale", "1", "CNY", "", 0, false},
		{"unknown amount is not zero", "", "CNY", "", 100000, false},
		{"unknown currency", "1", "POINT", "", 100000, false},
		{"exponent cannot allocate an unbounded decimal", "1e999999999", "CNY", "", 100000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := AssertSupplierLiabilityQuota(tc.quota, tc.amount, tc.currency, tc.perUSD, "7.3", "500000")
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
	t.Run("actual model and all scalar price coordinates remain bound", func(t *testing.T) {
		params, err := supplierLiabilityMediaParams([]byte(`{"model":"cheap","prompt":"p","n":1}`), false, "cheap")
		require.NoError(t, err)
		assert.Equal(t, "cheap", params["model"])
		_, err = supplierLiabilityMediaParams([]byte(`{"model":"expensive","prompt":"p","n":1}`), false, "cheap")
		require.Error(t, err, "context metadata cannot approve a different actual upstream model")
		_, err = supplierLiabilityMediaParams([]byte(`{"model":"cheap","prompt":{"image":"unreviewed"},"n":1}`), false, "cheap")
		require.Error(t, err)
		body := `{"model_id":"cheap-native","modality":"image","operation":"generate","lane_id":"lane-1","client_request_id":"task-original","params":{"prompt":"p","count":1}}`
		original, err := supplierLiabilityMediaParams([]byte(body), true, "alias")
		require.NoError(t, err)
		assert.Equal(t, "cheap-native", original["model_id"])
		assert.Equal(t, "image", original["modality"])
		d := billingexpr.SupplierLiabilityDomain{ParamsExact: original}
		changed, err := supplierLiabilityMediaParams([]byte(strings.Replace(body, "cheap-native", "expensive-native", 1)), true, "alias")
		require.NoError(t, err)
		assert.False(t, supplierLiabilityDomainMatches(d, changed, nil), "an expensive native override cannot borrow the cheap domain")
		_, err = supplierLiabilityMediaParams([]byte(strings.Replace(body, `"count":1`, `"count":1,"images":["https://synthetic.invalid/a"]`, 1)), true, "alias")
		require.Error(t, err, "unmeasured reference arrays are not silently omitted")
	})
	t.Run("settlement must actually be invariant", func(t *testing.T) {
		facts := map[string]any{"image_count": float64(1)}
		d := billingexpr.SupplierLiabilityDomain{UsageExact: maps.Clone(facts)}
		assert.True(t, supplierLiabilityRetailInvariant(`tier("fixed", 0.1)`, false, nil, d))
		assert.False(t, supplierLiabilityRetailInvariant(`tier("image", u("image_count") * 0.1)`, false, facts, d))
		assert.True(t, supplierLiabilityRetailInvariant(`tier("image", u("image_count") * 0.1)`, true, facts, d), "exact usage is usable only after independent host source capability verification")
		assert.False(t, supplierLiabilityRetailInvariant(`tier("time", deepseek_peak() ? 0.2 : 0.1)`, true, facts, d))
		assert.False(t, supplierLiabilityRetailInvariant(`tier("time", now().Unix())`, true, facts, d))
		assert.False(t, supplierLiabilityRetailInvariant(`tier("mutable", u("seconds") * 0.1)`, true, map[string]any{"seconds": float64(4)}, d))
		assert.False(t, supplierLiabilityRetailInvariant(`tier("dynamic", u("image_" + "count") * 0.1)`, true, facts, d))
	})
	t.Run("disabled policy cannot hide active data", func(t *testing.T) {
		p := &billingexpr.SupplierLiabilityPolicy{SchemaVersion: 1, Policy: "disabled"}
		require.NoError(t, billingexpr.ValidateSupplierLiabilityPolicy(p))
		p.CNYPerUSD = "7.3"
		require.Error(t, billingexpr.ValidateSupplierLiabilityPolicy(p))
	})
	t.Run("unavailable cost retains the funding fence without fabricated domains", func(t *testing.T) {
		p := &billingexpr.SupplierLiabilityPolicy{SchemaVersion: 1, Policy: "cost_unavailable", EvidenceSHA256: strings.Repeat("a", 64), EffectiveFrom: 1, EffectiveUntil: 253402300799, CNYPerUSD: "7.3", QuotaPerUSD: "500000",
			Routes: []billingexpr.SupplierLiabilityRoute{{ID: "actual-unavailable-route", ChannelID: 1, ChannelConfigSHA256: strings.Repeat("b", 64), CredentialSHA256: strings.Repeat("c", 64), UpstreamModel: "synthetic", Protocol: "task_plugin", Method: "POST", Origin: "https://synthetic.invalid", Path: "/generation"}}}
		require.NoError(t, billingexpr.ValidateSupplierLiabilityPolicy(p))
		info := &relaycommon.RelayInfo{SupplierLiabilityPolicy: p}
		assert.True(t, DeferSupplierLiabilityFunding(info))
		assert.ErrorIs(t, supplierLiabilityPolicyCurrent(info), ErrSupplierLiabilityUnavailable)
		p.Domains = []billingexpr.SupplierLiabilityDomain{{ID: "not-a-reviewed-tariff"}}
		require.Error(t, billingexpr.ValidateSupplierLiabilityPolicy(p))
		p.Domains = nil
		p.Policy = "reviewed_domains"
		require.Error(t, billingexpr.ValidateSupplierLiabilityPolicy(p))
	})
	t.Run("account and priced headers require exact reviewed metadata", func(t *testing.T) {
		e := &billingexpr.SupplierLiabilityPreparedRequest{Headers: map[string]string{"Authorization": "Bearer synthetic"}, HeaderValues: map[string][]string{"Authorization": {"Bearer synthetic"}, "Content-Type": {"application/json"}}}
		assert.True(t, supplierLiabilityHeadersMatch(nil, e))
		assert.True(t, supplierLiabilityBearer(e, "synthetic"))
		e.HeaderValues["Anthropic-Beta"] = []string{"fast-mode"}
		assert.False(t, supplierLiabilityHeadersMatch(nil, e))
		exact := map[string]string{"anthropic-beta": "fast-mode"}
		assert.True(t, supplierLiabilityHeadersMatch(exact, e))
		e.HeaderValues["Anthropic-Beta"] = []string{"fast-mode", "other-tier"}
		assert.False(t, supplierLiabilityHeadersMatch(exact, e), "Get must not hide a second charged header value")
		delete(e.HeaderValues, "Anthropic-Beta")
		assert.False(t, supplierLiabilityHeadersMatch(exact, e), "an explicitly reviewed field must be present")
		e.HeaderValues["OpenAI-Project"] = []string{"other-account"}
		assert.False(t, supplierLiabilityHeadersMatch(nil, e))
		delete(e.HeaderValues, "OpenAI-Project")
		e.HeaderValues["X-API-KEY"] = []string{"other-account-key"}
		assert.False(t, supplierLiabilityBearer(e, "synthetic"), "a second credential header cannot borrow the captured bearer account")
	})
}

func TestMediaGenerationCreditStepPreservesZeroAndRejectsOtherBranches(t *testing.T) {
	for _, tc := range []struct {
		name, expression string
		valid            bool
	}{
		{"constant positive step", `tier("retail", u("vendor_credits") + (u("vendor_credits") > 0 ? (1.0 / 500000) : 0.0))`, true},
		{"zero step is nondecreasing", `tier("retail", u("vendor_credits") + (u("vendor_credits") > 0 ? 0 : 0))`, true},
		{"two monotone max branches", `tier("retail", max(0.1, u("vendor_credits") + (u("vendor_credits") > 0 ? 0.000002 : 0)))`, true},
		{"decreasing max branch", `tier("retail", max(0.1, 1 - u("vendor_credits")))`, false},
		{"max does not admit third branch", `tier("retail", max(0, 1, u("vendor_credits")))`, false},
		{"nonzero threshold", `tier("retail", u("vendor_credits") > 1 ? 2 : 0)`, false},
		{"inclusive zero charges zero", `tier("retail", u("vendor_credits") >= 0 ? 1 : 0)`, false},
		{"negative step", `tier("retail", u("vendor_credits") > 0 ? -1 : 0)`, false},
		{"negative constant arithmetic", `tier("retail", u("vendor_credits") > 0 ? (1 - 2) : 0)`, false},
		{"overflowing constant arithmetic", `tier("retail", u("vendor_credits") > 0 ? (9223372036854775807 + 1) : 0)`, false},
		{"nonzero false branch", `tier("retail", u("vendor_credits") > 0 ? 1 : 1)`, false},
		{"credit dependent true branch", `tier("retail", u("vendor_credits") > 0 ? u("vendor_credits") : 0)`, false},
		{"reversed condition is not canonical", `tier("retail", 0 < u("vendor_credits") ? 1 : 0)`, false},
		{"nonliteral zero threshold", `tier("retail", u("vendor_credits") > (1 - 1) ? 1 : 0)`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "overflowing constant arithmetic" {
				zero, _, zeroErr := billingexpr.RunExprWithRequest(tc.expression, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: map[string]any{"vendor_credits": float64(0)}})
				positive, _, positiveErr := billingexpr.RunExprWithRequest(tc.expression, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: map[string]any{"vendor_credits": float64(1)}})
				t.Logf("complete original conditional: credit0 value=%v error=%v; credit1 value=%v error=%v", zero, zeroErr, positive, positiveErr)
				if zeroErr == nil {
					assert.Zero(t, zero)
				}
				require.True(t, positiveErr != nil || positive < 0 || math.IsNaN(positive) || math.IsInf(positive, 0), "the original integer branch must actually fail or cease to be a finite nonnegative upward step")
			}
			err := validateMediaGenerationVendorExpression(tc.expression)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestMediaGenerationStrictMarginRejectsUnknownAndStaleQuotes(t *testing.T) {
	oldFX, oldQuota := operation_setting.USDExchangeRate, common.QuotaPerUnit
	operation_setting.USDExchangeRate, common.QuotaPerUnit = 9, 500000
	t.Cleanup(func() { operation_setting.USDExchangeRate, common.QuotaPerUnit = oldFX, oldQuota })
	expression := `tier("retail", u("vendor_credits") * 1.5 / 7.2)`
	vendor := &MediaGenerationVendorCost{SchemaVersion: 1, Unit: "CREDIT", PerUSD: "7.2", MaximumCredits: "2", QuoteSHA256: strings.Repeat("a", 64), BalanceRateSHA256: MediaGenerationDigest([]any{"CREDIT", "7.2"})}
	facts := map[string]any{"spec": "media-v2", "vendor_credits": float64(2)}
	policy, quota, retail, err := buildMediaGenerationStrictMargin(expression, facts, 1, vendor)
	require.NoError(t, err)
	// CREDIT=7.2/USD and platform CNY=9/USD deliberately differ.
	assert.True(t, mediaGenerationStrictMoney(quota, decimal.NewFromInt(2), vendor, policy))
	frozen := MediaGenerationFrozen{Facts: facts, VendorCost: vendor, StrictMargin: policy, RetailPolicySHA256: MediaGenerationDigest(policy), CostCNY: "2.5"}
	q := &model.MediaGenerationQuote{QuoteID: "mgq_original_zero_policy", ClientOpID: "8cba8aef-132f-4da4-918d-4907e72ad9a4", CostCNY: frozen.CostCNY, ReserveQuota: int64(quota), RetailCNY: retail.String(), PricingVersion: mediaGenerationStrictPricingVersion(policy)}
	require.NoError(t, validateMediaGenerationStrictQuote(q, frozen, expression))
	legacyPolicy := *policy
	legacyPolicy.SchemaVersion = 1
	legacyPolicy.Expression = `tier("strict_margin_v1", u("vendor_credits") * (1.2 / 7.2) + (1.0 / 500000))`
	legacyFrozen := frozen
	legacyFrozen.StrictMargin = &legacyPolicy
	legacyFrozen.RetailPolicySHA256 = MediaGenerationDigest(&legacyPolicy)
	legacyQuote := *q
	legacyQuote.PricingVersion = MediaGenerationDigest([]any{"strict-margin-v1", &legacyPolicy})
	before := legacyQuote
	require.EqualError(t, validateMediaGenerationStrictQuote(&legacyQuote, legacyFrozen, expression), "quote_changed", "unaccepted prior minimum-at-zero quote requires confirmation")
	assert.Equal(t, before.QuoteID, legacyQuote.QuoteID)
	assert.Equal(t, before.ClientOpID, legacyQuote.ClientOpID)
	assert.Equal(t, before.ReserveQuota, legacyQuote.ReserveQuota)
	// Already accepted snapshots settle independently of new quote validation;
	// retaining their exact expression is compatibility, not a newly approved fee.
	accepted := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: legacyPolicy.Expression, ExprHash: billingexpr.ExprHashString(legacyPolicy.Expression), GroupRatio: 1, QuotaPerUnit: 500000, TaskUsageBilling: true, UsageFacts: facts}
	acceptedBefore, _, err := EvaluateTaskCompletionUsage(accepted, map[string]any{"vendor_credits": float64(0)})
	require.NoError(t, err)
	require.EqualError(t, validateMediaGenerationStrictQuote(&legacyQuote, legacyFrozen, expression), "quote_changed")
	acceptedAfter, _, err := EvaluateTaskCompletionUsage(accepted, map[string]any{"vendor_credits": float64(0)})
	require.NoError(t, err)
	assert.Equal(t, acceptedBefore.ActualQuotaAfterGroup, acceptedAfter.ActualQuotaAfterGroup)
	without := frozen
	without.StrictMargin = nil
	require.EqualError(t, validateMediaGenerationStrictQuote(q, without, expression), "quote_changed", "unaccepted old quotes require explicit repricing")
	changed := *policy
	changed.EffectiveGroupRatio = .5
	bad := frozen
	bad.StrictMargin = &changed
	require.EqualError(t, validateMediaGenerationStrictQuote(q, bad, expression), "quote_changed", "stored policy cannot be weakened after quote")
	operation_setting.USDExchangeRate = 8
	require.EqualError(t, validateMediaGenerationStrictQuote(q, frozen, expression), "quote_changed", "current conversion changes require a fresh explicit quote")
	operation_setting.USDExchangeRate = math.NaN()
	require.EqualError(t, validateMediaGenerationStrictQuote(q, frozen, expression), "quote_changed", "unknown FX refuses without panic")
	operation_setting.USDExchangeRate = 9
	for _, change := range []func(*MediaGenerationVendorCost){
		func(v *MediaGenerationVendorCost) { v.PerUSD = "" }, func(v *MediaGenerationVendorCost) { v.Unit = "CNY" }, func(v *MediaGenerationVendorCost) { v.MaximumCredits = "NaN" }, func(v *MediaGenerationVendorCost) { v.MaximumCredits = "2147483647" },
	} {
		v := *vendor
		change(&v)
		_, _, _, err := buildMediaGenerationStrictMargin(expression, facts, 1, &v)
		require.ErrorIs(t, err, ErrMediaPricePolicyUnavailable)
	}
	_, _, _, err = buildMediaGenerationStrictMargin(expression, facts, 1, nil)
	require.ErrorIs(t, err, ErrMediaPricePolicyUnavailable)
}

func TestMediaGenerationNativeTariffLogIsAdminOnly(t *testing.T) {
	expression := `tier("strict_margin_v1", u("vendor_credits") * (1.2 / 7.2) + 0.000002)`
	encoded := base64.StdEncoding.EncodeToString([]byte(expression))
	for _, spec := range []string{"media-v2", "legacy-video"} {
		t.Run(spec, func(t *testing.T) {
			snapshot := &billingexpr.BillingSnapshot{ExprString: expression, UsageFacts: map[string]any{"spec": spec, "vendor_credits": float64(.5)}}
			immediate := model.NewLogOther()
			setTaskBillingExpression(immediate, snapshot)
			setTaskUsageFacts(immediate, snapshot.UsageFacts)
			task := &model.Task{PrivateData: model.TaskPrivateData{BillingContext: &model.TaskBillingContext{TieredSnapshot: snapshot}}}
			polling := taskBillingOther(task)
			for _, other := range []*model.LogOther{immediate, polling} {
				var stored map[string]any
				require.NoError(t, common.UnmarshalJsonStr(other.JSONString(), &stored), "exercise actual LogOther serialization")
				if spec == "media-v2" {
					assert.NotContains(t, stored, "expr_b64", "native private literals never enter the owner-visible top level")
					admin, ok := stored["admin_info"].(map[string]any)
					require.True(t, ok)
					assert.Equal(t, encoded, admin["expr_b64"])
					usage, ok := stored["usage_facts"].(map[string]any)
					require.True(t, ok)
					assert.NotContains(t, usage, "vendor_credits")
					logs := []*model.Log{{Type: model.LogTypeConsume, Other: other.JSONString()}}
					model.FormatAdminLogs(logs)
					var projected map[string]any
					require.NoError(t, common.UnmarshalJsonStr(logs[0].Other, &projected))
					admin, ok = projected["admin_info"].(map[string]any)
					require.True(t, ok)
					assert.Equal(t, encoded, admin["expr_b64"], "administrator audit retains the exact applied tariff")
				} else {
					assert.Equal(t, encoded, stored["expr_b64"], "legacy task tariff visibility remains unchanged")
				}
			}
		})
	}
}

// TestCurrentSupplierPolicyOfflineReview reviews private configuration data, not
// an actual supplier request or an HTTP/funding qualification. The ordinary
// service TestMain still owns its existing ephemeral in-memory SQLite harness.
func TestCurrentSupplierPolicyOfflineReview(t *testing.T) {
	inputPath := os.Getenv("SUPPLIER_POLICY_REVIEW_INPUT")
	inputSHA := os.Getenv("SUPPLIER_POLICY_REVIEW_INPUT_SHA256")
	outputPath := os.Getenv("SUPPLIER_POLICY_REVIEW_OUTPUT")
	if inputPath == "" && inputSHA == "" && outputPath == "" {
		t.Skip("private source-bound offline review input not supplied")
	}
	require.True(t, filepath.IsAbs(inputPath) && filepath.IsAbs(outputPath) && inputPath != outputPath, "absolute distinct input/output paths required")
	require.Regexp(t, `^[a-f0-9]{64}$`, inputSHA)
	info, err := os.Lstat(inputPath)
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular() && info.Mode().Perm() == 0600 && info.Size() > 0 && info.Size() <= 8<<20, "bounded regular0600 input required")
	raw, err := os.ReadFile(inputPath)
	require.NoError(t, err)
	require.Equal(t, inputSHA, fmt.Sprintf("%x", sha256.Sum256(raw)), "exact private input bytes must match")
	type reviewDefinition struct {
		Model       string                   `json:"model"`
		Kind        string                   `json:"kind"`
		GroupRatios map[string]string        `json:"group_ratios"`
		Definition  model.ModelConfiguration `json:"definition"`
	}
	var input struct {
		SchemaVersion       int                `json:"schema_version"`
		ExpectedDefinitions int                `json:"expected_definitions"`
		Definitions         []reviewDefinition `json:"definitions"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	require.NoError(t, decoder.Decode(&input))
	require.ErrorIs(t, decoder.Decode(&struct{}{}), io.EOF)
	require.Equal(t, 1, input.SchemaVersion)
	require.True(t, input.ExpectedDefinitions > 0 && input.ExpectedDefinitions <= 512)
	require.Len(t, input.Definitions, input.ExpectedDefinitions, "never silently omit candidate definitions")
	if _, err := os.Lstat(outputPath); !os.IsNotExist(err) {
		t.Fatal("review output must be a new file")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(outputPath))
	require.NoError(t, err)
	require.Equal(t, filepath.Clean(filepath.Dir(outputPath)), parent, "output parent must not resolve through symlinks")

	// Resolve only values present in this complete definition. No global tariff,
	// provider key, cache or database is read and no missing rate defaults to zero.
	expressionFor := func(def model.ModelConfiguration, route billingexpr.SupplierLiabilityRoute) (string, bool) {
		if route.PluginKey != "" {
			if rawOverrides, present := def.Pricing["billing_setting.plugin_billing_expr"]; present {
				overrides, ok := rawOverrides.(map[string]any)
				if !ok {
					return "", false
				}
				// Complete model drafts scope overrides by plugin key. The
				// normal model storage layer flattens plugin::model later.
				if value, present := overrides[route.PluginKey]; present {
					expression, ok := value.(string)
					return expression, ok && expression != ""
				}
			}
		}
		mode, _ := def.Pricing["billing_setting.billing_mode"].(string)
		expression, ok := def.Pricing["billing_setting.billing_expr"].(string)
		return expression, mode == "tiered_expr" && ok && expression != ""
	}
	rows := []map[string]any{}
	definitions := []map[string]any{}
	counts := map[string]int{"static_margin_only": 0, "UNAVAILABLE": 0, "UNSUPPORTED": 0, "INVALID": 0}
	seen := map[string]bool{}
	expectedRows := 0
	reviewUnix := time.Now().Unix()
	for _, item := range input.Definitions {
		def := item.Definition
		require.True(t, item.Model != "" && len(item.Model) <= 256 && !seen[item.Model] && item.Model == def.ModelName && item.Kind == def.Kind, "unique exact definition identity required")
		seen[item.Model] = true
		require.True(t, len(item.GroupRatios) > 0 && len(item.GroupRatios) <= 32, "effective group ratios must be explicit, never assumed1")
		groups := make([]string, 0, len(item.GroupRatios))
		for group, ratio := range item.GroupRatios {
			require.True(t, group != "" && len(group) <= 128)
			_, err := billingexpr.SupplierLiabilityDecimal(ratio, false)
			require.NoError(t, err, "bounded exact group ratio required")
			groups = append(groups, group)
		}
		sort.Strings(groups)
		policy := def.SupplierLiabilityPolicy
		policyErr := billingexpr.ValidateSupplierLiabilityPolicy(policy)
		domains := []billingexpr.SupplierLiabilityDomain{{}}
		if policy != nil && len(policy.Domains) > 0 {
			domains = policy.Domains
		}
		expectedRows += len(domains) * len(groups)
		require.LessOrEqual(t, expectedRows, 32768, "bounded review row count")
		actualDomains := 0
		if policy != nil {
			actualDomains = len(policy.Domains)
		}
		definitionResult := map[string]any{"model": item.Model, "kind": item.Kind, "policy_validation_ok": policyErr == nil, "actual_policy_domain_count": actualDomains, "review_domain_slots": len(domains), "group_count": len(groups), "ready": false}
		if policyErr != nil {
			definitionResult["policy_validation_error"] = policyErr.Error()
		}
		definitions = append(definitions, definitionResult)
		for _, domain := range domains {
			for _, group := range groups {
				row := map[string]any{"model": item.Model, "kind": item.Kind, "domain_id": domain.ID, "domain_kind": domain.Kind, "route_id": domain.RouteID, "group": group, "group_ratio": item.GroupRatios[group], "classification": "UNSUPPORTED", "ready": false, "HTTP_supplier_qualification": false}
				status, reason := "UNSUPPORTED", "no_private_supplier_policy_dedicated_policy_requires_separate_review"
				if policy != nil {
					row["policy"] = policy.Policy
					row["explicit_cost_unavailable_refusal"] = policy.Policy == "cost_unavailable"
				}
				classify := func() {
					if policyErr != nil {
						status, reason = "INVALID", "actual_policy_validation_failed"
						return
					}
					if policy == nil || policy.Policy == "disabled" {
						return
					}
					if reviewUnix < policy.EffectiveFrom || reviewUnix >= policy.EffectiveUntil {
						status, reason = "UNAVAILABLE", "policy_not_effective_at_actual_review_time"
						return
					}
					if policy.Policy == "cost_unavailable" {
						status, reason = "UNAVAILABLE", "explicit_route_bound_refusal_not_profitability"
						return
					}
					groupDecimal, _ := billingexpr.SupplierLiabilityDecimal(item.GroupRatios[group], false)
					groupRatio, _ := groupDecimal.Float64()
					if !def.Enabled || groupRatio <= 0 {
						reason = "disabled_or_nonbillable_group_preserved_not_made_paid"
						return
					}
					var route billingexpr.SupplierLiabilityRoute
					for _, candidate := range policy.Routes {
						if candidate.ID == domain.RouteID {
							route = candidate
						}
					}
					expression, ok := expressionFor(def, route)
					if !ok {
						reason = "complete_definition_has_no_supported_frozen_expression"
						return
					}
					row["expression_sha256"] = billingexpr.ExprHashString(expression)
					if domain.RetailExpressionSHA256 != billingexpr.ExprHashString(expression) {
						status, reason = "INVALID", "domain_expression_hash_mismatch"
						return
					}
					qpuDecimal, err := billingexpr.SupplierLiabilityDecimal(policy.QuotaPerUSD, true)
					if err != nil {
						status, reason = "INVALID", "invalid_locked_quota_conversion"
						return
					}
					qpu, _ := qpuDecimal.Float64()
					version, _ := billingexpr.ParseExprVersion(expression)
					snapshot := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprVersion: version, ExprString: expression, ExprHash: billingexpr.ExprHashString(expression), GroupRatio: groupRatio, QuotaPerUnit: qpu, UsageFacts: maps.Clone(domain.UsageExact)}
					if version != 1 {
						reason = "unreviewed_expression_version"
						return
					}
					switch domain.Kind {
					case "token_affine":
						row["proof_function"] = "supplierTokenMarginProven"
						row["billing_unit_semantics"] = "token_output_divided_by1000000"
						if domain.Token.InputSemantic == "openai_includes_cache" && (domain.Token.CacheMode == "write" || domain.Token.CacheMode == "write_ttl") {
							reason = "current_ordinary_OpenAI_cachewrite_body_semantics_unsupported_even_if_AST_margin_would_pass"
							return
						}
						if !supplierTokenMarginProven(expression, groupRatio, &domain, policy) {
							reason = "token_affine_margin_not_proven"
							return
						}
					case "task_usage":
						row["proof_function"] = "supplierH3UsageMarginProven"
						row["billing_unit_semantics"] = "whole_task_USD_no_token_division"
						snapshot.TaskUsageBilling = true
						if snapshot.UsageFacts == nil {
							snapshot.UsageFacts = map[string]any{}
						}
						if !supplierH3UsageMarginProven(snapshot, domain, policy) {
							reason = "bounded_task_component_margin_not_proven"
							return
						}
					case "task_fixed", "image_fixed":
						row["proof_function"] = "supplierLiabilityRetailInvariant+ComputeTieredQuotaWithRequest+AssertSupplierLiabilityQuota"
						retained := domain.SettlementUsagePolicy == "retained_exact"
						row["declared_retained_fact_assumption"] = retained
						row["actual_retention_capability_verified"] = false
						if !supplierLiabilityRetailInvariant(expression, retained, domain.UsageExact, domain) {
							reason = "retail_not_invariant_over_declared_exact_facts"
							return
						}
						if route.Protocol == "task_plugin" {
							snapshot.TaskUsageBilling = true
							row["billing_unit_semantics"] = "whole_task_USD_no_token_division"
						} else if route.Protocol == "openai_image" {
							row["billing_unit_semantics"] = "HTTP_image_normal_token_engine_conversion"
						} else {
							reason = "unreviewed_fixed_carrier_conversion"
							return
						}
						result, err := billingexpr.ComputeTieredQuotaWithRequest(snapshot, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: domain.UsageExact})
						if err != nil || result.Clamp != nil || AssertSupplierLiabilityQuota(result.ActualQuotaAfterGroup, domain.MaximumAmount, domain.Currency, domain.PerUSD, policy.CNYPerUSD, policy.QuotaPerUSD) != nil {
							reason = "fixed_whole_order_margin_not_proven_by_actual_quota_conversion"
							return
						}
					default:
						reason = "unreviewed_domain_kind"
						return
					}
					status, reason = "static_margin_only", "actual_source_math_over_declared_domain_not_HTTP_vendor_or_route_qualification"
				}
				classify()
				row["classification"], row["reason"] = status, reason
				counts[status]++
				rows = append(rows, row)
			}
		}
	}
	require.Len(t, rows, expectedRows, "every input domain/group or explicit no-domain refusal must be classified")
	for _, row := range rows {
		require.Equal(t, false, row["ready"], "static arithmetic cannot assert executable qualification")
		if row["classification"] == "static_margin_only" {
			require.NotEqual(t, "cost_unavailable", row["policy"], "unknown cost must never become a profitable sale")
		}
	}
	output := map[string]any{"schema_version": 1, "status": "OFFLINE_SOURCE_BOUND_CLASSIFICATION_ONLY", "input_sha256": inputSHA, "review_unix": reviewUnix, "expected_definitions": input.ExpectedDefinitions, "reviewed_definitions": len(definitions), "expected_rows": expectedRows, "reviewed_rows": len(rows), "classification_counts": counts, "definitions": definitions, "rows": rows, "forbidden_unsupported_as_ready": 0, "HTTP_supplier_qualification": false, "network_or_persistent_DB_operations_by_helper": 0, "existing_service_TestMain_ephemeral_SQLite_not_removed": true}
	encoded, err := json.MarshalIndent(output, "", "  ")
	require.NoError(t, err)
	require.LessOrEqual(t, len(encoded), 16<<20)
	file, err := os.OpenFile(outputPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	require.NoError(t, err)
	_, writeErr := file.Write(append(encoded, '\n'))
	syncErr, closeErr := file.Sync(), file.Close()
	require.NoError(t, writeErr)
	require.NoError(t, syncErr)
	require.NoError(t, closeErr)
	t.Logf("offline supplier-policy review classified %d definitions/%d rows; no runtime qualification", len(definitions), len(rows))
}
