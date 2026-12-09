package model

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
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

func TestTokenCostLongContextUsesCompletePrompt(t *testing.T) {
	rule := ModelProfitCostRule{ChannelID: 24, ModelName: "synthetic-long-text", EffectiveFrom: 1, Kind: "token", Source: "Verified synthetic short and long tariffs",
		InputCostPerMillionCNY: common.GetPointer(2.0), CacheCostPerMillionCNY: common.GetPointer(.2), OutputCostPerMillionCNY: common.GetPointer(10.0),
		InputThresholdTokens: common.GetPointer(int64(272000)), LongInputCostPerMillionCNY: common.GetPointer(4.0), LongOutputCostPerMillionCNY: common.GetPointer(15.0)}
	for _, tc := range []struct {
		name             string
		prompt           int
		cache, longCache *float64
		cost             float64
		known            bool
	}{
		{"standard below threshold", 271999, common.GetPointer(0.0), nil, .544998, true},
		{"long at threshold", 272000, common.GetPointer(0.0), nil, 1.0895, true},
		{"long above threshold", 272001, common.GetPointer(0.0), nil, 1.089504, true},
		{"cache cannot lower the context band", 272000, common.GetPointer(200000.0), common.GetPointer(.4), .3695, true},
		{"missing long cache does not inherit short", 272000, common.GetPointer(200000.0), nil, 0, false},
		{"explicit zero long cache is known", 272000, common.GetPointer(200000.0), common.GetPointer(0.0), .2895, true},
		{"missing cache usage remains unknown", 272000, nil, common.GetPointer(.4), 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected := rule
			selected.LongCacheCostPerMillionCNY = tc.longCache
			require.NoError(t, ValidateModelProfitCostRules(ModelProfitCostRules{SchemaVersion: 1, Rules: []ModelProfitCostRule{selected}}))
			cost, known := modelProfitCost(selected, Log{PromptTokens: tc.prompt, CompletionTokens: 100}, profitLogFacts{CacheTokens: tc.cache})
			assert.Equal(t, tc.known, known)
			assert.InDelta(t, tc.cost, cost, 1e-12)
		})
	}
	rule.InputThresholdTokens, rule.LongInputCostPerMillionCNY, rule.LongOutputCostPerMillionCNY = nil, nil, nil
	cost, known := modelProfitCost(rule, Log{PromptTokens: 272000, CompletionTokens: 100}, profitLogFacts{CacheTokens: common.GetPointer(200000.0)})
	require.True(t, known)
	assert.InDelta(t, .185, cost, 1e-12, "a legacy flat rule keeps its original cost above the new optional threshold")
}

func TestTokenCostLongContextRuleValidation(t *testing.T) {
	const prefix = `{"schema_version":1,"revision":0,"rules":[{"channel_id":24,"model_name":"synthetic-long-text","effective_from":200,"kind":"token","input_cost_per_million_cny":2,"output_cost_per_million_cny":10,"source":"Verified fixture"`
	const complete = `,"input_threshold_tokens":272000,"long_input_cost_per_million_cny":4,"long_output_cost_per_million_cny":15`
	for _, tc := range []struct {
		name, fields string
		valid        bool
	}{
		{"legacy omission", "", true},
		{"long rates without cache tariff", complete, true},
		{"explicit zero cache", complete + `,"long_cache_cost_per_million_cny":0`, true},
		{"missing threshold", `,"long_input_cost_per_million_cny":4,"long_output_cost_per_million_cny":15`, false},
		{"missing input tariff", `,"input_threshold_tokens":272000,"long_output_cost_per_million_cny":15`, false},
		{"missing output tariff", `,"input_threshold_tokens":272000,"long_input_cost_per_million_cny":4`, false},
		{"cache alone is not a long band", `,"long_cache_cost_per_million_cny":0`, false},
		{"null cache is not omission", complete + `,"long_cache_cost_per_million_cny":null`, false},
		{"unknown long member", complete + `,"long_cache_cost_per_token_cny":1`, false},
		{"negative long input", strings.Replace(complete, `"long_input_cost_per_million_cny":4`, `"long_input_cost_per_million_cny":-1`, 1), false},
		{"unbounded long output", strings.Replace(complete, `"long_output_cost_per_million_cny":15`, `"long_output_cost_per_million_cny":1000001`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseModelProfitCostRules([]byte(prefix + tc.fields + `}]}`))
			if tc.valid {
				require.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, ErrModelProfitParameters)
			}
		})
	}
	for _, threshold := range []string{"0", "-1", "2147483648", "1.5", "null", `"272000"`} {
		_, err := ParseModelProfitCostRules([]byte(prefix + strings.Replace(complete, "272000", threshold, 1) + `}]}`))
		assert.ErrorIs(t, err, ErrModelProfitParameters, "invalid threshold %s", threshold)
	}
	_, err := ParseModelProfitCostRules([]byte(`{"schema_version":1,"revision":0,"rules":[{"channel_id":24,"model_name":"synthetic-request","effective_from":200,"kind":"request","unit_cost_cny":1,"source":"Verified fixture"` + complete + `}]}`))
	assert.ErrorIs(t, err, ErrModelProfitParameters, "only token rules can declare a context band")
	config, err := ParseModelProfitCostRules([]byte(prefix + complete + `}]}`))
	require.NoError(t, err)
	config.Rules[0].LongCacheCostPerMillionCNY = common.GetPointer(math.NaN())
	assert.ErrorIs(t, ValidateModelProfitCostRules(config), ErrModelProfitParameters)
	config.Rules[0].LongCacheCostPerMillionCNY = common.GetPointer(math.Inf(1))
	assert.ErrorIs(t, ValidateModelProfitCostRules(config), ErrModelProfitParameters)
}

// Root supplies fresh explicit TEST_*_DSN values for the external engines.
// This case owns only its prefixed options table and never reads SQL_DSN.
func TestTokenCostLongContextDatabase(t *testing.T) {
	kind := os.Getenv("TEST_MODEL_PROFIT_DIALECT")
	if kind == "" {
		kind = "sqlite"
	}
	var driver gorm.Dialector
	switch kind {
	case "sqlite":
		dsn := os.Getenv("TEST_SQLITE_DSN")
		if dsn == "" {
			dsn = ":memory:"
		}
		driver = sqlite.Open(dsn)
	case "mysql":
		dsn := os.Getenv("TEST_MYSQL_DSN")
		require.NotEmpty(t, dsn, "an explicit disposable MySQL DSN is required")
		driver = mysql.Open(dsn)
	case "postgres":
		dsn := os.Getenv("TEST_POSTGRES_DSN")
		require.NotEmpty(t, dsn, "an explicit disposable PostgreSQL DSN is required")
		driver = postgres.New(postgres.Config{DSN: dsn, PreferSimpleProtocol: true})
	default:
		t.Fatalf("unsupported profit test dialect %q", kind)
	}
	db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: fmt.Sprintf("profit_long_%d_", time.Now().UnixNano())}, Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	previousDB, previousType := DB, common.MainDatabaseType()
	DB = db
	common.SetMainDatabaseType(common.DatabaseType(kind))
	t.Cleanup(func() {
		DB = previousDB
		common.SetMainDatabaseType(previousType)
		assert.NoError(t, db.Migrator().DropTable(&Option{}))
		assert.NoError(t, sqlDB.Close())
	})
	require.NoError(t, db.AutoMigrate(&Option{}))
	const oldRuleJSON = `{"channel_id":24,"model_name":"synthetic-long-text","effective_from":100,"kind":"token","input_cost_per_million_cny":2,"cache_cost_per_million_cny":0.2,"output_cost_per_million_cny":10,"source":"Original verified fixture","failure_refunded":false}`
	legacyJSON := `{"schema_version":1,"revision":7,"rules":[` + oldRuleJSON + `]}`
	require.NoError(t, db.Create(&Option{Key: ModelProfitCostRulesKey, Value: legacyJSON}).Error)
	require.NoError(t, db.AutoMigrate(&Option{}))
	ctx := context.Background()
	config, err := GetModelProfitCostRules(ctx)
	require.NoError(t, err)
	require.Len(t, config.Rules, 1)
	oldWire, err := common.Marshal(config.Rules[0])
	require.NoError(t, err)
	assert.Equal(t, oldRuleJSON, string(oldWire), "new omitted members must not rewrite a released rule's JSON")
	longRule := config.Rules[0]
	longRule.EffectiveFrom, longRule.Source = 200, "New verified context-dependent fixture"
	longRule.InputThresholdTokens = common.GetPointer(int64(272000))
	longRule.LongInputCostPerMillionCNY, longRule.LongOutputCostPerMillionCNY = common.GetPointer(4.0), common.GetPointer(15.0)
	longRule.LongCacheCostPerMillionCNY = common.GetPointer(.4)
	config.Rules = append(config.Rules, longRule)
	saved, err := SaveModelProfitCostRules(ctx, config)
	require.NoError(t, err)
	roundTrip, err := GetModelProfitCostRules(ctx)
	require.NoError(t, err)
	assert.Equal(t, saved, roundTrip)
	oldWire, err = common.Marshal(roundTrip.Rules[0])
	require.NoError(t, err)
	assert.Equal(t, oldRuleJSON, string(oldWire))
	for _, tc := range []struct {
		at   int64
		cost float64
	}{
		{199, .185}, {200, .3695},
	} {
		log := Log{CreatedAt: tc.at, PromptTokens: 272000, CompletionTokens: 100}
		selected := selectProfitCostRule(roundTrip.Rules, 24, longRule.ModelName, log.CreatedAt)
		require.NotNil(t, selected)
		cost, known := modelProfitCost(*selected, log, profitLogFacts{CacheTokens: common.GetPointer(200000.0)})
		require.True(t, known)
		assert.InDelta(t, tc.cost, cost, 1e-12, "cost is selected by the original request timestamp")
	}
	var before Option
	require.NoError(t, db.Where(&Option{Key: ModelProfitCostRulesKey}).Take(&before).Error)
	changed := roundTrip
	changed.Rules = slices.Clone(roundTrip.Rules)
	changed.Rules[0].InputCostPerMillionCNY = common.GetPointer(99.0)
	_, err = SaveModelProfitCostRules(ctx, changed)
	assert.ErrorIs(t, err, ErrModelProfitHistory)
	var after Option
	require.NoError(t, db.Where(&Option{Key: ModelProfitCostRulesKey}).Take(&after).Error)
	assert.Equal(t, before.Value, after.Value, "rejecting an old-rule rewrite must roll back the whole write")
	versionQuery := "SELECT version()"
	if kind == "sqlite" {
		versionQuery = "SELECT sqlite_version()"
	}
	var version string
	require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
	t.Logf("profit long-context database: %s %s", kind, version)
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
