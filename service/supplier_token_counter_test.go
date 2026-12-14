package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	hosttypes "github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const supplierCounterRetail = `tier("synthetic",p+c+cr+cc+cc1h>0 ? (p+c+cr+cc+cc1h)*6+2 : 0.0)`

func supplierCounterFixture() (*billingexpr.SupplierLiabilityPolicy, *billingexpr.SupplierLiabilityDomain) {
	token := &billingexpr.SupplierTokenLiability{InputAmount: "1", OutputAmount: "1", CacheReadAmount: "1", CacheWriteAmount: "1", CacheWrite1HAmount: "2", CacheWrite12HAmount: "3", CounterRecipe: billingexpr.SupplierTokenCounterPrefixUpperV1, Units: 1000000, CacheMode: "write_ttl", InputSemantic: "openai_includes_cache", MaximumTokens: 100, RateScope: "maximum_reviewed_domain"}
	policy := &billingexpr.SupplierLiabilityPolicy{SchemaVersion: 1, Policy: "reviewed_domains", EvidenceSHA256: strings.Repeat("e", 64), EffectiveFrom: 1, EffectiveUntil: 253402300799, CNYPerUSD: "7.3", QuotaPerUSD: "500000", Routes: []billingexpr.SupplierLiabilityRoute{{ID: "synthetic-route", ChannelID: 1, ChannelConfigSHA256: strings.Repeat("a", 64), CredentialSHA256: strings.Repeat("b", 64), UpstreamModel: "synthetic", Protocol: "openai", Method: "POST", Origin: "https://synthetic.invalid", Path: "/v1/chat/completions"}}, Domains: []billingexpr.SupplierLiabilityDomain{{ID: "synthetic-domain", RouteID: "synthetic-route", Kind: "token_affine", Currency: "USD", RetailExpressionSHA256: billingexpr.ExprHashString(supplierCounterRetail), Token: token}}}
	return policy, &policy.Domains[0]
}

func supplierCounterUsage(t *testing.T, details string) *dto.Usage {
	t.Helper()
	var usage dto.Usage
	require.NoError(t, common.Unmarshal([]byte(`{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":`+details+`}`), &usage))
	usage.BillingUsage = dto.NewOpenAIChatBillingUsage(&usage)
	return &usage
}

func TestSupplierTokenCounterRecipeAdmission(t *testing.T) {
	var token billingexpr.SupplierTokenLiability
	require.NoError(t, common.Unmarshal([]byte(`{"input_amount":"1","output_amount":"1","cache_read_amount":"1","cache_write_amount":"1","cache_write_1h_amount":"2","cache_write_12h_amount":"3","units":1000000,"cache_mode":"write_ttl","input_semantic":"openai_includes_cache","maximum_tokens":100,"rate_scope":"maximum_reviewed_domain","counter_recipe":"openai_cache_prefix_upper_v1"}`), &token))
	require.True(t, supplierOrdinaryTokenBody(map[string]any{"model": "synthetic", "messages": []any{map[string]any{"role": "user", "content": "text"}}}, "openai", &token))
	policy, domain := supplierCounterFixture()
	require.NoError(t, billingexpr.ValidateSupplierLiabilityPolicy(policy))
	for _, change := range []func(*billingexpr.SupplierTokenLiability){
		func(t *billingexpr.SupplierTokenLiability) { t.CacheWrite12HAmount = "" },
		func(t *billingexpr.SupplierTokenLiability) { t.CacheWrite1HAmount = "" },
		func(t *billingexpr.SupplierTokenLiability) { t.CounterRecipe = "unreviewed" },
		func(t *billingexpr.SupplierTokenLiability) { t.InputSemantic = "anthropic_excludes_cache" },
	} {
		copy := *domain.Token
		change(&copy)
		assert.False(t, billingexpr.ValidSupplierTokenCounterRecipe(&copy))
	}
	legacy := *domain.Token
	legacy.CounterRecipe, legacy.CacheWrite12HAmount = "", ""
	assert.True(t, billingexpr.ValidSupplierTokenCounterRecipe(&legacy))
	assert.False(t, supplierOrdinaryTokenBody(map[string]any{"messages": []any{"text"}}, "openai", &legacy), "missing recipe retains the old write fence")
	assert.False(t, supplierOrdinaryTokenBody(map[string]any{"messages": []any{"text"}}, "anthropic", domain.Token))
}

func TestSupplierTokenCounterTypedCountersWithoutWireEvidence(t *testing.T) {
	details := dto.InputTokenDetails{
		CacheCreationInputTokens: 7, CacheWriteTokens: 4,
		CacheWriteTokensDetails: &dto.CacheWriteTokenDetails{TTL30mTokens: 5, TTL12hTokens: 2},
	}
	view, ok := supplierTokenPrefixCounters(details, 10)
	require.True(t, ok)
	assert.False(t, view.WriteUnreported)
	assert.Equal(t, 7, view.Write)
	require.NotNil(t, view.Write12h)
	assert.Equal(t, 2, *view.Write12h)
	details.CacheWriteTokensDetails.TTL12hTokens++
	_, ok = supplierTokenPrefixCounters(details, 10)
	assert.False(t, ok, "typed TTL buckets cannot exceed the write count")
	details.CacheWriteTokensDetails = nil
	details.CacheCreationInputTokens = -1
	_, ok = supplierTokenPrefixCounters(details, 10)
	assert.False(t, ok, "a negative alias cannot be hidden by a positive count")
}

func TestSupplierTokenCounterAliasesAndTTL(t *testing.T) {
	for _, details := range []string{
		`{"cached_tokens":10,"cache_write_tokens":10}`,
		`{"cached_tokens":10,"cached_creation_tokens":10}`,
		`{"cached_tokens":10,"cache_creation_input_tokens":10}`,
		`{"cached_tokens":10,"cache_write_tokens":10,"cached_creation_tokens":10,"cache_creation_input_tokens":10,"cache_write_tokens_details":{"ttl_30m_tokens":4,"ttl_12h_tokens":6}}`,
	} {
		view, ok := supplierTokenCounters(supplierCounterUsage(t, details), 100)
		require.True(t, ok)
		assert.Equal(t, 10, view.Write, "aliases never sum duplicate totals")
		assert.Equal(t, 10, view.Read)
		assert.False(t, view.WriteUnreported)
	}
	usage := supplierCounterUsage(t, `{"cache_creation_input_tokens":0,"cache_write_tokens_details":{"ttl_30m_tokens":0,"ttl_12h_tokens":0}}`)
	clone := dto.CloneBillingUsage(usage.BillingUsage)
	usage.BillingUsage.OpenAIUsage.PromptTokensDetails.PrivateCacheCreationInputTokens[0] = '9'
	usage.BillingUsage.OpenAIUsage.PromptTokensDetails.PrivateCacheWriteTokensDetails[0] = '['
	assert.Equal(t, "0", string(clone.OpenAIUsage.PromptTokensDetails.PrivateCacheCreationInputTokens))
	assert.JSONEq(t, `{"ttl_30m_tokens":0,"ttl_12h_tokens":0}`, string(clone.OpenAIUsage.PromptTokensDetails.PrivateCacheWriteTokensDetails))
	usage.BillingUsage = clone
	view, ok := supplierTokenCounters(usage, 100)
	require.True(t, ok)
	assert.Zero(t, view.Write)
	assert.False(t, view.WriteUnreported)
	view, ok = supplierTokenCounters(supplierCounterUsage(t, `{}`), 100)
	require.True(t, ok)
	assert.Equal(t, 10, view.Write, "absence is a reviewed upper bound, not free write")
	assert.True(t, view.WriteUnreported)
	var responses dto.Usage
	require.NoError(t, common.Unmarshal([]byte(`{"input_tokens":10,"output_tokens":2,"input_tokens_details":{"cached_tokens":10,"cache_creation_input_tokens":10,"cache_write_tokens_details":{"ttl_12h_tokens":10}}}`), &responses))
	responses.BillingUsage = dto.NewOpenAIResponsesBillingUsage(&responses)
	view, ok = supplierTokenCounters(&responses, 100)
	require.True(t, ok)
	assert.Equal(t, 10, view.Write)
	require.NotNil(t, view.Write12h)
	assert.Equal(t, 10, *view.Write12h)
	var mixed dto.Usage
	require.NoError(t, common.Unmarshal([]byte(`{"prompt_tokens":10,"input_tokens":10,"completion_tokens":2,"prompt_tokens_details":{"cache_creation_input_tokens":0},"input_tokens_details":{"cache_creation_input_tokens":10}}`), &mixed))
	mixed.BillingUsage = dto.NewOpenAIChatBillingUsage(&mixed)
	view, ok = supplierTokenCounters(&mixed, 100)
	require.True(t, ok)
	assert.Equal(t, 10, view.Write, "private cost must not lose an input-details count through the legacy canonical prompt precedence")
	var first, last dto.Usage
	require.NoError(t, common.Unmarshal([]byte(`{"input_tokens":10,"output_tokens":2,"input_tokens_details":{"cache_creation_input_tokens":1}}`), &first))
	require.NoError(t, common.Unmarshal([]byte(`{"input_tokens":10,"output_tokens":2,"input_tokens_details":{"cache_creation_input_tokens":10}}`), &last))
	first.BillingUsage = dto.NewOpenAIResponsesBillingUsage(&first)
	last.BillingUsage = dto.NewOpenAIResponsesBillingUsage(&last)
	merged := &dto.Usage{BillingUsage: dto.MergeBillingUsageNonZero(first.BillingUsage, last.BillingUsage)}
	view, ok = supplierTokenCounters(merged, 100)
	require.True(t, ok)
	assert.Equal(t, 10, view.Write, "a later Responses sidecar with only the new counter must replace its earlier value")
	last.InputTokensDetails.PrivateCacheWriteTokensDetails = []byte(`{"ttl_future_tokens":1}`)
	last.BillingUsage = dto.NewOpenAIResponsesBillingUsage(&last)
	merged.BillingUsage = dto.MergeBillingUsageNonZero(first.BillingUsage, last.BillingUsage)
	_, ok = supplierTokenCounters(merged, 100)
	assert.False(t, ok, "a later unreviewed TTL cannot disappear at the sidecar merge gate")
	for _, later := range []string{
		`{"cache_creation_input_tokens":0,"cache_write_tokens_details":{"ttl_12h_tokens":0}}`,
		`{"cache_creation_input_tokens":1,"cache_write_tokens_details":{"ttl_12h_tokens":1}}`,
	} {
		var early, correction dto.Usage
		require.NoError(t, common.Unmarshal([]byte(`{"input_tokens":20,"output_tokens":2,"input_tokens_details":{"cache_creation_input_tokens":20,"cache_write_tokens_details":{"ttl_12h_tokens":20}}}`), &early))
		require.NoError(t, common.Unmarshal([]byte(`{"input_tokens":20,"output_tokens":2,"input_tokens_details":`+later+`}`), &correction))
		early.BillingUsage = dto.NewOpenAIResponsesBillingUsage(&early)
		correction.BillingUsage = dto.NewOpenAIResponsesBillingUsage(&correction)
		actualMerge := dto.MergeUsageNonZero(&early, &correction)
		_, valid := supplierTokenCounters(actualMerge, 100)
		assert.False(t, valid, "an unexplained downward stream correction must not erase earlier supplier cost evidence")
	}
}

func TestSupplierTokenCounterRejectsInvalidEvidence(t *testing.T) {
	for _, details := range []string{
		`{"cached_tokens":11}`,
		`{"cache_write_tokens":11}`,
		`{"cache_creation_input_tokens":-1}`,
		`{"cache_write_tokens":10,"cache_write_tokens_details":{"ttl_30m_tokens":6,"ttl_12h_tokens":5}}`,
		`{"cache_write_tokens":10,"cache_write_tokens_details":{"ttl_12h_tokens":-1}}`,
		`{"cache_write_tokens":10,"cache_write_tokens_details":{"ttl_future_tokens":10}}`,
		`{"cache_creation_input_tokens":"unknown"}`,
		`{"cache_write_tokens_details":"unknown"}`,
		`{"cached_tokens":1,"cached_tokens_details":{"image_tokens":1}}`,
		`{"cached_tokens":1,"cached_tokens_details":{"audio_tokens":1}}`,
	} {
		_, ok := supplierTokenCounters(supplierCounterUsage(t, details), 100)
		assert.False(t, ok)
	}
	usage := supplierCounterUsage(t, `{}`)
	usage.BillingUsage.Estimated = true
	_, ok := supplierTokenCounters(usage, 100)
	assert.False(t, ok)
	usage.BillingUsage.Estimated = false
	usage.BillingUsage.OpenAIUsage.InputTokens = 11
	_, ok = supplierTokenCounters(usage, 100)
	assert.False(t, ok, "contradictory totals do not become exact costs")
	_, ok = supplierTokenCounters(&dto.Usage{PromptTokens: 10}, 100)
	assert.False(t, ok, "a reconstructed estimate is not producer evidence")
	usage = supplierCounterUsage(t, `{}`)
	usage.BillingUsage.OpenAIUsage.TotalTokens = 30
	_, ok = supplierTokenCounters(usage, 100)
	assert.False(t, ok, "unattributed total tokens cannot be labeled as a proven upper bound")
	usage.BillingUsage.OpenAIUsage.PromptTokens, usage.BillingUsage.OpenAIUsage.CompletionTokens = 0, 0
	_, ok = supplierTokenCounters(usage, 100)
	assert.False(t, ok, "a total-only payload is UNKNOWN, not zero usage")
	usage = supplierCounterUsage(t, `{"image_tokens":1}`)
	_, ok = supplierTokenCounters(usage, 100)
	assert.False(t, ok, "unexpected priced modalities do not inherit ordinary text evidence")
}

func TestSupplierTokenCounterOverlapAndCurrency(t *testing.T) {
	_, domain := supplierCounterFixture()
	view, ok := supplierTokenCounters(supplierCounterUsage(t, `{"cached_tokens":10,"cache_write_tokens":10,"cache_write_tokens_details":{"ttl_12h_tokens":10}}`), 100)
	require.True(t, ok, "read+write may exceed prompt")
	frozen := &supplierTokenCounterSnapshot{Token: *domain.Token, Currency: "USD", CNYPerUSD: "7.3", QuotaPerUSD: "500000"}
	cost, ok := supplierTokenCounterCostCNY(frozen, view)
	require.True(t, ok)
	assert.Zero(t, cost.Cmp(big.NewRat(949, 2500000)), "all input+read+max-TTL liability remains in the upper bound")
	frozen.Currency = "CNY"
	cost, ok = supplierTokenCounterCostCNY(frozen, view)
	require.True(t, ok)
	assert.Zero(t, cost.Cmp(big.NewRat(52, 1000000)))
	frozen.Currency, frozen.PerUSD = "CREDIT", "7.3"
	cost, ok = supplierTokenCounterCostCNY(frozen, view)
	require.True(t, ok)
	assert.Zero(t, cost.Cmp(big.NewRat(52, 1000000)), "credit conversion is applied exactly once")
}

func TestSupplierTokenCounterStrictMargin(t *testing.T) {
	policy, domain := supplierCounterFixture()
	assert.True(t, supplierTokenMarginProven(supplierCounterRetail, 1, domain, policy))
	assert.False(t, supplierTokenMarginProven(`tier("low",p+c>0 ? (p+c)*1.2+2 : 0.0)`, 1, domain, policy), "omitted write buckets cannot be treated as zero")
	assert.False(t, supplierTokenMarginProven(`tier("rounding",(p+c+cr+cc+cc1h)*6)`, 1, domain, policy), "strict coefficient margin alone does not cover one-token rounding")
	assert.False(t, supplierTokenMarginProven(supplierCounterRetail, 0, domain, policy))
	assert.False(t, supplierTokenMarginProven(supplierCounterRetail, .1, domain, policy), "discounted user price is not proven by ratio1 evidence")
	qwen := *domain.Token
	qwen.InputAmount, qwen.OutputAmount, qwen.CacheReadAmount = "6", "18", "7.5"
	qwen.CacheWriteAmount, qwen.CacheWrite1HAmount, qwen.CacheWrite12HAmount = "7.5", "7.5", "7.5"
	copy := *domain
	copy.Token, copy.Currency = &qwen, "CNY"
	assert.False(t, supplierTokenMarginProven(`tier("original",p*(8.4/7.3)+c*(25.2/7.3))`, 1, &copy, policy), "the retained Qwen overlap counterexample stays rejected")
}

func TestSupplierTokenCounterPreservesOnlyBoundRetailSemantics(t *testing.T) {
	_, domain := supplierCounterFixture()
	hash := billingexpr.ExprHashString(supplierCounterRetail)
	usage := supplierCounterUsage(t, `{"cache_write_tokens":2,"cache_creation_input_tokens":6,"cache_write_tokens_details":{"ttl_12h_tokens":6}}`)
	canonical := effectiveBillingUsage(usage)
	info := &relaycommon.RelayInfo{TieredBillingSnapshot: &billingexpr.BillingSnapshot{ExprHash: hash}}
	used := billingexpr.UsedVars(supplierCounterRetail)
	standard := BuildTieredTokenParams(supplierCounterRetailUsage(info, canonical), false, used)
	assert.Equal(t, 12.0, standard.CC, "ordinary rc.52 bills the larger alias at the long-write price")
	assert.Equal(t, 4.0, standard.P)
	info.SupplierLiabilitySnapshot = &supplierTextLiabilitySnapshot{CounterCost: &supplierTokenCounterSnapshot{
		Token: *domain.Token, RetailExpressionSHA256: hash,
	}}
	retail := BuildTieredTokenParams(supplierCounterRetailUsage(info, canonical), false, used)
	assert.Equal(t, 2.0, retail.CC, "the review priced only the original write count")
	assert.Equal(t, 8.0, retail.P)
	assert.Equal(t, 6, canonical.PromptTokensDetails.CacheWrite12hTokens())
	cost, ok := supplierTokenCounters(usage, 100)
	require.True(t, ok)
	assert.Equal(t, 6, cost.Write)
	require.NotNil(t, cost.Write12h)
	assert.Equal(t, 6, *cost.Write12h)
	info.TieredBillingSnapshot.ExprHash = "unrelated-price"
	assert.Same(t, canonical, supplierCounterRetailUsage(info, canonical))
}

func TestSupplierTokenCounterTierAndLegacyBilling(t *testing.T) {
	policy, domain := supplierCounterFixture()
	expression := `len<272000 ? (` + supplierCounterRetail + `) : (` + supplierCounterRetail + `)*2`
	domain.Token.MaximumTokens = 1048576
	assert.True(t, supplierTokenMarginProven(expression, 1, domain, policy))
	for _, prompt := range []float64{271999, 272000, 272001} {
		snapshot := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprVersion: 1, ExprString: expression, ExprHash: billingexpr.ExprHashString(expression), GroupRatio: 1, QuotaPerUnit: 500000}
		before, err := billingexpr.ComputeTieredQuota(snapshot, billingexpr.TokenParams{P: prompt, Len: prompt})
		require.NoError(t, err)
		usage := &dto.Usage{PromptTokens: int(prompt), PromptTokensDetails: dto.InputTokenDetails{PrivateCacheCreationInputTokens: []byte(`100`), PrivateCacheWriteTokensDetails: []byte(`{"ttl_12h_tokens":100}`)}}
		params := BuildTieredTokenParams(usage, false, billingexpr.UsedVarsByHash(expression, snapshot.ExprHash))
		assert.Zero(t, params.CC, "new cost-only aliases never reprice an old accepted snapshot")
		after, err := billingexpr.ComputeTieredQuota(snapshot, params)
		require.NoError(t, err)
		assert.Equal(t, before, after)
	}
}

func TestSupplierTokenCounterBeforeFundingBinding(t *testing.T) {
	// Normal startup initializes dialect quoting. TestMain only opens the
	// isolated SQLite DB; initialize its existing log binding without migration.
	t.Setenv("LOG_SQL_DSN", "")
	oldMaster, oldLogDB := common.IsMasterNode, model.LOG_DB
	common.IsMasterNode = false
	require.NoError(t, model.InitLogDB())
	t.Cleanup(func() { common.IsMasterNode, model.LOG_DB = oldMaster, oldLogDB })
	oldMemory, oldFX, oldQuota := common.MemoryCacheEnabled, operation_setting.USDExchangeRate, common.QuotaPerUnit
	common.MemoryCacheEnabled, operation_setting.USDExchangeRate, common.QuotaPerUnit = false, 7.3, 500000
	t.Cleanup(func() {
		common.MemoryCacheEnabled, operation_setting.USDExchangeRate, common.QuotaPerUnit = oldMemory, oldFX, oldQuota
	})
	require.NoError(t, model.DB.AutoMigrate(&model.Option{}, &model.Ability{}))
	name := "synthetic-counter-only"
	channel := &model.Channel{Name: name, Key: "synthetic-not-an-account", Status: common.ChannelStatusEnabled, Group: "default", Models: name}
	require.NoError(t, model.DB.Create(channel).Error)
	ability := &model.Ability{Group: "default", Model: name, ChannelId: channel.Id, Enabled: true}
	require.NoError(t, model.DB.Create(ability).Error)
	t.Cleanup(func() {
		require.NoError(t, model.DB.Delete(ability).Error)
		require.NoError(t, model.DB.Delete(channel).Error)
	})
	common.OptionMapRWMutex.Lock()
	oldOptions := common.OptionMap
	common.OptionMap = maps.Clone(oldOptions)
	if common.OptionMap == nil {
		common.OptionMap = map[string]string{}
	}
	common.OptionMap[model.ModelCapacityOptionKey] = "synthetic"
	common.OptionMapRWMutex.Unlock()
	var oldOption model.Option
	found := model.DB.Where(&model.Option{Key: model.ModelCapacityOptionKey}).Find(&oldOption).RowsAffected > 0
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = oldOptions
		common.OptionMapRWMutex.Unlock()
		require.NoError(t, model.DB.Where(&model.Option{Key: model.ModelCapacityOptionKey}).Delete(&model.Option{}).Error)
		if found {
			require.NoError(t, model.DB.Create(&oldOption).Error)
		}
	})
	capacity, err := common.Marshal(model.ModelCapacityConfig{Schema: 1, Routes: []model.CapacityRoute{{Model: name, Group: "default", ChannelID: channel.Id, RouteModel: name, ContextWindow: common.GetPointer(100), MaxOutputTokens: common.GetPointer(100), BudgetField: "max_tokens", Source: "synthetic-only", VerifiedAt: "2026-12-01", ChannelConfigHash: model.CapacityChannelConfigHash(channel)}}})
	require.NoError(t, err)
	require.NoError(t, model.DB.Save(&model.Option{Key: model.ModelCapacityOptionKey, Value: string(capacity)}).Error)
	policy, domain := supplierCounterFixture()
	policy.Routes[0].ChannelID, policy.Routes[0].UpstreamModel = channel.Id, name
	policy.Routes[0].ChannelConfigSHA256 = model.CapacityChannelConfigHash(channel)
	policy.Routes[0].CredentialSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(channel.Key)))
	raw := []byte(`{"model":"` + name + `","messages":[{"role":"user","content":"Synthetic only"}],"max_tokens":50,"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]}`)
	req, err := http.NewRequest(http.MethodPost, "https://synthetic.invalid/v1/chat/completions", bytes.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+channel.Key)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	snapshot := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprVersion: 1, BillingTime: 1, ExprString: supplierCounterRetail, ExprHash: domain.RetailExpressionSHA256, GroupRatio: 1, QuotaPerUnit: 500000, EstimatedQuotaAfterGroup: 31}
	info := &relaycommon.RelayInfo{OriginModelName: name, ChannelMeta: &relaycommon.ChannelMeta{ChannelId: channel.Id, ApiKey: channel.Key, UpstreamModelName: name}, UsingGroup: "default", UserGroup: "default", PriceData: hosttypes.PriceData{GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}}, TieredBillingSnapshot: snapshot, SupplierLiabilityPolicy: policy}
	require.NoError(t, PrepareSupplierTextLiability(c, req, info))
	assert.Nil(t, info.Billing, "the free final price proof itself creates no funding")
	user := &model.User{Username: name, Quota: 10000, Status: common.UserStatusEnabled}
	require.NoError(t, model.DB.Create(user).Error)
	key := &model.Token{UserId: user.Id, Key: "synthetic-counter-wallet", Name: name, Status: common.TokenStatusEnabled, RemainQuota: 10000}
	require.NoError(t, model.DB.Create(key).Error)
	t.Cleanup(func() {
		require.NoError(t, model.LOG_DB.Where(&model.Log{UserId: user.Id}).Delete(&model.Log{}).Error)
		require.NoError(t, model.DB.Unscoped().Delete(key).Error)
		require.NoError(t, model.DB.Unscoped().Delete(user).Error)
	})
	info.UserId, info.TokenId, info.TokenKey = user.Id, key.Id, key.Key
	info.UserSetting = dto.UserSetting{BillingPreference: "wallet_only"}
	info.ForcePreConsume, info.StartTime, info.RelayFormat = true, time.Now(), types.RelayFormatOpenAI
	info.RequestId = "synthetic-counter-single-funding"
	c.Set(common.RequestIdKey, info.RequestId)
	require.NoError(t, PrepareSupplierLiabilityFunding(c, req, info))
	require.NotNil(t, info.Billing)
	assert.Equal(t, 31, info.Billing.GetPreConsumedQuota(), "the existing expression alone reserves once")
	held, err := model.GetUserQuota(user.Id, true)
	require.NoError(t, err)
	assert.Equal(t, 9969, held)
	frozen, ok := info.SupplierLiabilitySnapshot.(*supplierTextLiabilitySnapshot)
	require.True(t, ok)
	require.NotNil(t, frozen.CounterCost)
	assert.Equal(t, fmt.Sprintf("%x", sha256.Sum256(raw)), frozen.BodySHA256)
	assert.Equal(t, snapshot.ExprHash, frozen.CounterCost.RetailExpressionSHA256)
	domain.Token.CacheWrite12HAmount = "999"
	assert.Equal(t, "3", frozen.CounterCost.Token.CacheWrite12HAmount, "future config cannot reprice this accepted cost evidence")
	bad := *info
	bad.SupplierLiabilitySnapshot = nil
	bad.Billing = nil
	assert.Error(t, PrepareSupplierLiabilityFunding(c, req, &bad))
	assert.Nil(t, bad.Billing, "unproven cached-but-unaccepted price must fail before the first reserve")
	assert.False(t, bad.SupplierLiabilityProviderAttempted)
	reader, err := req.GetBody()
	require.NoError(t, err)
	var unchanged bytes.Buffer
	_, err = unchanged.ReadFrom(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	assert.Equal(t, raw, unchanged.Bytes(), "tools, parameters and original request bytes stay intact")
	usage := supplierCounterUsage(t, `{"cached_tokens":10,"cache_write_tokens":10,"cache_write_tokens_details":{"ttl_12h_tokens":10}}`)
	PostTextConsumeQuota(c, info, usage, nil)
	require.NoError(t, info.Billing.Settle(67))
	held, err = model.GetUserQuota(user.Id, true)
	require.NoError(t, err)
	assert.Equal(t, 9933, held, "private cost bound does not replace or add to the original67quota retail")
	var logs []model.Log
	require.NoError(t, model.LOG_DB.Where(&model.Log{UserId: user.Id, Type: model.LogTypeConsume}).Find(&logs).Error)
	require.Len(t, logs, 1)
	assert.Equal(t, 67, logs[0].Quota)
	var logged map[string]any
	require.NoError(t, common.Unmarshal([]byte(logs[0].Other), &logged))
	assert.NotContains(t, logged, "supplier_token_cost_bound", "private cost evidence is never a public tariff field")
	admin, ok := logged["admin_info"].(map[string]any)
	require.True(t, ok)
	bound, ok := admin["supplier_token_cost_bound"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "REVIEWED_USAGE_COST_UPPER_BOUND", bound["status"])
}

func TestSupplierTokenCounterSettlementIsAuditOnly(t *testing.T) {
	_, domain := supplierCounterFixture()
	billing := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprVersion: 1, ExprString: supplierCounterRetail, ExprHash: billingexpr.ExprHashString(supplierCounterRetail), BillingTime: 123, GroupRatio: 1, QuotaPerUnit: 500000}
	info := &relaycommon.RelayInfo{TieredBillingSnapshot: billing, SupplierLiabilitySnapshot: &supplierTextLiabilitySnapshot{DomainID: "same-original-domain", BodySHA256: strings.Repeat("c", 64), GroupRatio: 1, BillingTime: 123, CounterCost: &supplierTokenCounterSnapshot{Token: *domain.Token, Currency: "USD", CNYPerUSD: "7.3", QuotaPerUSD: "500000", RetailExpressionSHA256: billing.ExprHash}}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	usage := supplierCounterUsage(t, `{"cached_tokens":10,"cache_write_tokens":10,"cache_write_tokens_details":{"ttl_12h_tokens":10}}`)
	before, err := common.Marshal(info.TieredBillingSnapshot)
	require.NoError(t, err)
	result := auditSupplierTokenCounterMargin(c, info, usage, 1000)
	assert.Equal(t, "REVIEWED_USAGE_COST_UPPER_BOUND", result["status"])
	assert.Equal(t, 10, result["observed_write_12h_tokens"])
	assert.Equal(t, true, result["cost_is_upper_bound"])
	assert.Equal(t, "INVARIANT_NOT_PROVEN", auditSupplierTokenCounterMargin(c, info, usage, 0)["status"])
	assert.Equal(t, "UNKNOWN", auditSupplierTokenCounterMargin(c, info, nil, 1000)["status"])
	usage.BillingUsage.Estimated = true
	assert.Equal(t, "UNKNOWN", auditSupplierTokenCounterMargin(c, info, usage, 1000)["status"])
	usage.BillingUsage.Estimated = false
	c.Set(string(constant.ContextKeyLocalCountTokens), true)
	assert.Equal(t, "UNKNOWN", auditSupplierTokenCounterMargin(c, info, usage, 1000)["status"])
	c.Set(string(constant.ContextKeyLocalCountTokens), false)
	ctx, cancel := context.WithCancel(c.Request.Context())
	cancel()
	c.Request = c.Request.WithContext(ctx)
	assert.Equal(t, "UNKNOWN", auditSupplierTokenCounterMargin(c, info, usage, 1000)["status"])
	after, err := common.Marshal(info.TieredBillingSnapshot)
	require.NoError(t, err)
	assert.Equal(t, before, after, "audit cannot change frozen customer facts")
	assert.Nil(t, info.Billing, "audit cannot create a charge/refund")
}

func TestSupplierTokenCounterZeroFreeAndOldSnapshots(t *testing.T) {
	_, domain := supplierCounterFixture()
	for _, tc := range []struct {
		expression string
		group      float64
	}{{`tier("zero",p*0+c*0)`, 1}, {supplierCounterRetail, 0}} {
		snapshot := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprVersion: 1, ExprString: tc.expression, ExprHash: billingexpr.ExprHashString(tc.expression), GroupRatio: tc.group, QuotaPerUnit: 500000}
		before, err := common.Marshal(snapshot)
		require.NoError(t, err)
		result, err := billingexpr.ComputeTieredQuota(snapshot, billingexpr.TokenParams{})
		require.NoError(t, err)
		assert.Zero(t, result.ActualQuotaAfterGroup)
		info := &relaycommon.RelayInfo{TieredBillingSnapshot: snapshot}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		assert.Nil(t, auditSupplierTokenCounterMargin(c, info, nil, 0), "old accepted snapshots require no new private recipe")
		after, err := common.Marshal(snapshot)
		require.NoError(t, err)
		assert.Equal(t, before, after)
	}
	zero := &dto.Usage{}
	zero.BillingUsage = &dto.BillingUsage{Source: dto.BillingUsageSourceOAIChat, Semantic: dto.BillingUsageSemanticOpenAI, OpenAIUsage: &dto.Usage{}}
	_, ok := supplierTokenCounters(zero, domain.Token.MaximumTokens)
	assert.False(t, ok, "all-zero unconfirmed producer evidence remains UNKNOWN; no new fee is invented")
}
