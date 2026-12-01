package model

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStandardTokenCostDoesNotInventAnUnknownCacheTariff(t *testing.T) {
	rule := ModelProfitCostRule{ChannelID: 24, ModelName: "qualified-standard-text", EffectiveFrom: 1, Kind: "token", InputCostPerMillionCNY: common.GetPointer(2.0), OutputCostPerMillionCNY: common.GetPointer(10.0), Source: "Verified standard non-cache quote"}
	require.NoError(t, ValidateModelProfitCostRules(ModelProfitCostRules{SchemaVersion: 1, Rules: []ModelProfitCostRule{rule}}))
	log := Log{PromptTokens: 1000, CompletionTokens: 100}
	cost, known := modelProfitCost(rule, log, profitLogFacts{CacheTokens: common.GetPointer(0.0)})
	assert.True(t, known)
	assert.InDelta(t, .003, cost, 1e-12)
	_, known = modelProfitCost(rule, log, profitLogFacts{CacheTokens: common.GetPointer(100.0)})
	assert.False(t, known)
	_, known = modelProfitCost(rule, log, profitLogFacts{})
	assert.False(t, known)
	rule.CacheCostPerMillionCNY = common.GetPointer(.2)
	cost, known = modelProfitCost(rule, log, profitLogFacts{CacheTokens: common.GetPointer(100.0)})
	assert.True(t, known)
	assert.InDelta(t, .00282, cost, 1e-12)
}

func TestProfitImageResolutionRuleValidation(t *testing.T) {
	for _, tc := range []struct {
		name, prices string
		valid        bool
	}{
		{"three tariffs", `{"1k":0.1,"2k":0.15,"4k":0.2}`, true},
		{"explicit zero", `{"1k":0,"2k":0.15,"4k":0.2}`, true},
		{"missing tier", `{"1k":0.1,"2k":0.15}`, false},
		{"extra tier", `{"1k":0.1,"2k":0.15,"4k":0.2,"8k":1}`, false},
		{"noncanonical tier", `{"1K":0.1,"2k":0.15,"4k":0.2}`, false},
		{"null price", `{"1k":null,"2k":0.15,"4k":0.2}`, false},
		{"negative price", `{"1k":-0.1,"2k":0.15,"4k":0.2}`, false},
		{"unbounded price", `{"1k":1e300,"2k":0.15,"4k":0.2}`, false},
		{"string price", `{"1k":"0.1","2k":0.15,"4k":0.2}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"schema_version":1,"revision":0,"rules":[{"channel_id":18,"model_name":"image","effective_from":0,"kind":"image_resolution","resolution_costs_cny":%s,"source":"user supplier quote"}]}`, tc.prices)
			_, err := ParseModelProfitCostRules([]byte(body))
			if tc.valid {
				require.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, ErrModelProfitParameters)
			}
		})
	}
	rule := ModelProfitCostRule{ChannelID: 18, ModelName: "image", EffectiveFrom: 0, Kind: "image_resolution", ResolutionCostsCNY: map[string]float64{"1k": .1, "2k": .15, "4k": .2}, Source: "supplier quote"}
	rule.ResolutionCostsCNY["1k"] = math.Inf(1)
	assert.ErrorIs(t, ValidateModelProfitCostRules(ModelProfitCostRules{SchemaVersion: 1, Rules: []ModelProfitCostRule{rule}}), ErrModelProfitParameters)
	rule.ResolutionCostsCNY["1k"] = math.NaN()
	assert.ErrorIs(t, ValidateModelProfitCostRules(ModelProfitCostRules{SchemaVersion: 1, Rules: []ModelProfitCostRule{rule}}), ErrModelProfitParameters)
}

func TestProfitImageResolutionFacts(t *testing.T) {
	rule := ModelProfitCostRule{Kind: "image_resolution", ResolutionCostsCNY: map[string]float64{"1k": .1, "2k": .15, "4k": .2}}
	for _, tc := range []struct {
		name  string
		facts map[string]any
		cost  float64
		known bool
	}{
		{"1K", map[string]any{"image_count": float64(1), "resolution": "1k"}, .1, true},
		{"2K", map[string]any{"image_count": float64(1), "resolution": "2k"}, .15, true},
		{"4K", map[string]any{"image_count": float64(1), "resolution": "4k"}, .2, true},
		{"missing resolution", map[string]any{"image_count": float64(1)}, 0, false},
		{"unsupported resolution", map[string]any{"image_count": float64(1), "resolution": "8k"}, 0, false},
		{"missing quantity", map[string]any{"resolution": "2k"}, 0, false},
		{"fractional quantity", map[string]any{"image_count": 1.5, "resolution": "2k"}, 0, false},
		{"zero quantity", map[string]any{"image_count": float64(0), "resolution": "2k"}, 0, false},
		{"unbounded quantity", map[string]any{"image_count": math.Inf(1), "resolution": "2k"}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cost, known := modelProfitCost(rule, Log{}, profitLogFacts{UsageFacts: tc.facts})
			assert.Equal(t, tc.known, known)
			assert.InDelta(t, tc.cost, cost, 1e-10)
		})
	}
}

func TestProfitImageResolutionRequestCostDoesNotMultiplyReturnedImages(t *testing.T) {
	body := `{"schema_version":1,"revision":0,"rules":[{"channel_id":18,"model_name":"yunshu-internal-gpt-image-2","effective_from":200,"kind":"image_resolution_request","resolution_costs_cny":{"1k":0.1095,"2k":0.146,"4k":0.1825},"source":"Reviewed current account per_request n1 tariffs and frozen FX"}]}`
	config, err := ParseModelProfitCostRules([]byte(body))
	require.NoError(t, err)
	for _, resolution := range []string{"1k", "2k", "4k"} {
		for _, count := range []float64{1, 2, 128} {
			facts := profitLogFacts{UsageFacts: map[string]any{"image_count": count, "resolution": resolution}}
			cost, known := modelProfitCost(config.Rules[0], Log{}, facts)
			assert.True(t, known)
			assert.InDelta(t, config.Rules[0].ResolutionCostsCNY[resolution], cost, 1e-12)
			old := config.Rules[0]
			old.Kind = "image_resolution"
			previousCost, known := modelProfitCost(old, Log{}, facts)
			assert.True(t, known)
			assert.InDelta(t, cost*count, previousCost, 1e-12, "the old accounting rule retains its historical semantics")
		}
	}
	for _, facts := range []map[string]any{{"image_count": 0.0, "resolution": "2k"}, {"image_count": 1.5, "resolution": "2k"}, {"image_count": 129.0, "resolution": "2k"}, {"image_count": 1.0}, {"resolution": "2k"}} {
		_, known := modelProfitCost(config.Rules[0], Log{}, profitLogFacts{UsageFacts: facts})
		assert.False(t, known, "unknown or zero completion usage is not a new confirmed supplier charge")
	}
	old := config.Rules[0]
	old.Kind, old.EffectiveFrom = "image_resolution", 100
	rules := []ModelProfitCostRule{old, config.Rules[0]}
	assert.Equal(t, "image_resolution", selectProfitCostRule(rules, 18, old.ModelName, 199).Kind)
	assert.Equal(t, "image_resolution_request", selectProfitCostRule(rules, 18, old.ModelName, 200).Kind)
}

func TestProfitH3LongVideoRuleAndFacts(t *testing.T) {
	body := `{"schema_version":1,"revision":0,"rules":[{"channel_id":16,"model_name":"MiniMax-H3","effective_from":200,"kind":"h3_video","resolution_costs_cny":{"480P":0.06000236,"768P":0.0897396,"1080P":0.13997618,"2K":0.149566},"extra_image_cost_cny":0.0501486,"free_input_images":5,"long_video_multiplier":2,"source":"Metaso public reference estimate"}]}`
	config, err := ParseModelProfitCostRules([]byte(body))
	require.NoError(t, err)
	for _, value := range []string{"null", "1", "3", "-2", `"2"`} {
		_, err := ParseModelProfitCostRules([]byte(strings.Replace(body, `"long_video_multiplier":2`, `"long_video_multiplier":`+value, 1)))
		assert.ErrorIs(t, err, ErrModelProfitParameters)
	}
	for _, tc := range []struct {
		name, resolution string
		seconds          float64
		long             any
		cost             float64
		known            bool
	}{
		{"long768", "768P", 30, true, 8.1768612, true},
		{"long1080", "1080P", 30, true, 12.6981534, true},
		{"long480", "480P", 30, true, 5.5005096, true},
		{"measured short keeps requested long band", "768P", 14, true, 5.305194, true},
		{"2K cannot be long", "2K", 16, true, 0, false},
		{"missing band is not inferred", "768P", 30, nil, 0, false},
		{"contradictory band", "768P", 30, false, 0, false},
		{"unbounded", "768P", 31, true, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := map[string]any{"resolution": tc.resolution, "seconds": tc.seconds, "input_video_seconds": float64(15), "input_images": float64(6)}
			if tc.long != nil {
				facts["long_video"] = tc.long
			}
			cost, known := modelProfitCost(config.Rules[0], Log{}, profitLogFacts{UsageFacts: facts})
			assert.Equal(t, tc.known, known)
			assert.InDelta(t, tc.cost, cost, 1e-8)
		})
	}
}

func TestNativeSupplierCostUsesOriginalPrivateWholeOrderBill(t *testing.T) {
	original := func() Task {
		state := map[string]any{"mediaGenerationV2": true, "gatewayModel": "ycapi-muse-video", "vendorCost": map[string]any{"schema_version": 1, "unit": "CREDIT", "per_usd": "7.2", "maximum_credits": "2", "quote_sha256": strings.Repeat("a", 64), "balance_rate_sha256": modelConfigurationDigest([]any{"CREDIT", "7.2"})}, "vendorBilling": map[string]any{"status": "measured", "basis": "micro_usd_times_frozen_credits_per_usd", "actual_cost_micro_usd": 250000, "vendor_credits": 1.8}}
		raw, err := common.Marshal(state)
		require.NoError(t, err)
		return Task{Status: TaskStatusSuccess, PrivateData: TaskPrivateData{PluginState: raw, Execution: &TaskExecutionSnapshot{TaskPlugin: &TaskPluginSnapshot{Key: "ycapi", Version: "1.0.5"}}, BillingContext: &TaskBillingContext{TieredSnapshot: &billingexpr.BillingSnapshot{NativeCostCNYPerUSD: "7.3"}}}}
	}
	cost, native, known := modelProfitNativeActualCost(original(), "ycapi-muse-video")
	require.True(t, native)
	require.True(t, known)
	require.InDelta(t, 1.825, cost, 1e-12, "supplier CREDIT rate7.2 is not the frozen platform CNY rate7.3")
	t.Run("approved ceiling remains in supplier credits", func(t *testing.T) {
		task := original()
		var state map[string]any
		require.NoError(t, common.Unmarshal(task.PrivateData.PluginState, &state))
		state["vendorCost"].(map[string]any)["maximum_credits"] = "1.8"
		raw, err := common.Marshal(state)
		require.NoError(t, err)
		task.PrivateData.PluginState = raw
		cost, native, known := modelProfitNativeActualCost(task, "ycapi-muse-video")
		require.True(t, native)
		require.True(t, known, "actual1.8 supplier credits meets the1.8 ceiling even though actual CNY is1.825")
		assert.InDelta(t, 1.825, cost, 1e-12)
	})
	t.Run("current global FX cannot rewrite a frozen bill", func(t *testing.T) {
		previous := operation_setting.USDExchangeRate
		t.Cleanup(func() { operation_setting.USDExchangeRate = previous })
		operation_setting.USDExchangeRate = 99
		cost, native, known := modelProfitNativeActualCost(original(), "ycapi-muse-video")
		require.True(t, native)
		require.True(t, known)
		assert.InDelta(t, 1.825, cost, 1e-12)
	})
	for _, fx := range []string{"", "0", "-7.3", "NaN", "+Inf", "invalid", "1e1000000000"} {
		t.Run("unavailable frozen FX "+fx, func(t *testing.T) {
			task := original()
			task.PrivateData.BillingContext.TieredSnapshot.NativeCostCNYPerUSD = fx
			before, err := common.Marshal(task.PrivateData)
			require.NoError(t, err)
			_, native, known := modelProfitNativeActualCost(task, "ycapi-muse-video")
			require.True(t, native)
			assert.False(t, known, "native tasks without valid frozen CNY conversion cannot use current FX or a flat historical tariff")
			after, err := common.Marshal(task.PrivateData)
			require.NoError(t, err)
			assert.Equal(t, before, after, "a report must not backfill old private state")
			if fx == "" {
				assert.NotContains(t, string(after), "native_cost_cny_per_usd", "old snapshots omit the new optional field")
			}
		})
	}
	for _, tc := range []struct {
		name   string
		change func(*Task)
	}{
		{"missing billing context", func(task *Task) { task.PrivateData.BillingContext = nil }},
		{"missing tiered snapshot", func(task *Task) { task.PrivateData.BillingContext.TieredSnapshot = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := original()
			tc.change(&task)
			_, native, known := modelProfitNativeActualCost(task, "ycapi-muse-video")
			require.True(t, native)
			assert.False(t, known)
		})
	}
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"missing native quote cost", func(s map[string]any) { delete(s, "vendorCost") }},
		{"missing actual bill", func(s map[string]any) { delete(s, "vendorBilling") }},
		{"unconfirmed actual bill", func(s map[string]any) { s["vendorBilling"].(map[string]any)["status"] = "review" }},
		{"above approved ceiling", func(s map[string]any) { s["vendorCost"].(map[string]any)["maximum_credits"] = "1" }},
		{"conversion changed", func(s map[string]any) { s["vendorCost"].(map[string]any)["per_usd"] = "8" }},
		{"wrong native identity", func(s map[string]any) { s["gatewayModel"] = "other-model" }},
		{"negative measurement", func(s map[string]any) { s["vendorBilling"].(map[string]any)["actual_cost_micro_usd"] = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := original()
			var state map[string]any
			require.NoError(t, common.Unmarshal(task.PrivateData.PluginState, &state))
			tc.change(state)
			raw, err := common.Marshal(state)
			require.NoError(t, err)
			task.PrivateData.PluginState = raw
			_, native, known := modelProfitNativeActualCost(task, "ycapi-muse-video")
			require.True(t, native)
			require.False(t, known, "a legacy flat price is not a substitute for an unconfirmed native bill")
		})
	}
	task := original()
	task.Status = TaskStatusFailure
	_, native, known = modelProfitNativeActualCost(task, "ycapi-muse-video")
	require.True(t, native)
	require.False(t, known, "failure is not proof of zero supplier cost")
	_, native, _ = modelProfitNativeActualCost(Task{}, "ycapi-muse-video")
	require.False(t, native, "old tasks without private monetary evidence keep their historical rules")
}
