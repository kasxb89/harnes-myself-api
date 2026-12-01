package service

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	builtinplugins "github.com/QuantumNous/new-api/plugins"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const supplierToAPIsRetailExpression = `u("resolution") == "4k" ? tier("4k",u("image_count")*(0.4/7.3)) : u("resolution") == "2k" ? tier("2k",u("image_count")*(0.3/7.3)) : tier("1k",u("image_count")*(0.2/7.3))`

func supplierToAPIsFixture(t *testing.T, resolution string) (*relaycommon.RelayInfo, *billingexpr.SupplierLiabilityPreparedRequest, billingexpr.SupplierLiabilityDomain) {
	t.Helper()
	source, err := os.ReadFile("../deploy/instance/toapis-image-plugin.js")
	require.NoError(t, err)
	require.Equal(t, supplierToAPIsSourceSHA256, fmt.Sprintf("%x", sha256.Sum256(source)), "the reviewed deployment source is part of the proof")
	raw, err := common.Marshal(map[string]any{"model": "gpt-image-2", "prompt": "Synthetic fixture", "n": 1, "resolution": resolution, "size": "16:9", "reference_images": []string{"https://synthetic.invalid/first.png", "https://synthetic.invalid/second.png"}})
	require.NoError(t, err)
	facts := map[string]any{"image_count": float64(1), "resolution": resolution}
	snap := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprVersion: 1, ExprString: supplierToAPIsRetailExpression, ExprHash: billingexpr.ExprHashString(supplierToAPIsRetailExpression), TaskUsageBilling: true, GroupRatio: 1, QuotaPerUnit: 500000, UsageFacts: facts}
	result, _, err := EvaluateTaskCompletionUsage(snap, nil)
	require.NoError(t, err)
	snap.EstimatedQuotaAfterGroup = result.ActualQuotaAfterGroup
	info := &relaycommon.RelayInfo{OriginModelName: "yunshu-internal-gpt-image-2", ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "yunshu-internal-gpt-image-2", ChannelBaseUrl: "https://synthetic.invalid"}, TieredBillingSnapshot: snap}
	evidence := &billingexpr.SupplierLiabilityPreparedRequest{Method: "POST", URL: "https://synthetic.invalid/v1/images/generations", Protocol: "task_plugin", BodyType: "json", Body: raw, BodySHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), PluginKey: "toapis-image", PluginVersion: "1.2.1", PluginSourceSHA256: supplierToAPIsSourceSHA256, HasCompletionUsage: true}
	domain := billingexpr.SupplierLiabilityDomain{ID: "one-request", RouteID: "original-account", Kind: "task_fixed", ParamsExact: map[string]any{"model": "gpt-image-2", "n": float64(1), "resolution": resolution}, UsageExact: maps.Clone(facts), MaximumAmount: map[string]string{"1k": "0.015", "2k": "0.02", "4k": "0.025"}[resolution], Currency: "USD", RetailExpressionSHA256: snap.ExprHash, SettlementUsagePolicy: "completed_output_floor"}
	return info, evidence, domain
}

func TestSupplierToAPIsPerRequestCompletionFloor(t *testing.T) {
	for _, resolution := range []string{"1k", "2k", "4k"} {
		t.Run(resolution, func(t *testing.T) {
			info, evidence, domain := supplierToAPIsFixture(t, resolution)
			before := string(evidence.Body)
			require.True(t, supplierLiabilityToAPIsSource(info, evidence))
			params, err := supplierLiabilityPreparedMediaParams(info, evidence, true)
			require.NoError(t, err)
			assert.Equal(t, domain.ParamsExact, params)
			assert.Equal(t, before, string(evidence.Body), "ordered reference inputs remain in the exact request")
			assert.Equal(t, map[string]int{"1k": 13699, "2k": 20548, "4k": 27397}[resolution], info.TieredBillingSnapshot.EstimatedQuotaAfterGroup)
			require.True(t, supplierToAPIsCompletionFloor(info.TieredBillingSnapshot, domain))
			for _, count := range []float64{1, 2, 128} {
				result, facts, err := EvaluateTaskCompletionUsage(info.TieredBillingSnapshot, map[string]any{"image_count": count})
				require.NoError(t, err)
				assert.Equal(t, count, facts["image_count"])
				assert.GreaterOrEqual(t, result.ActualQuotaAfterGroup, info.TieredBillingSnapshot.EstimatedQuotaAfterGroup)
				if count == 2 {
					assert.Equal(t, map[string]int{"1k": 27397, "2k": 41096, "4k": 54795}[resolution], result.ActualQuotaAfterGroup, "actual-image retail is rounded once, not by multiplying the rounded one-image reservation")
				}
				assert.NoError(t, AssertSupplierLiabilityQuota(result.ActualQuotaAfterGroup, domain.MaximumAmount, domain.Currency, "", "7.3", "500000"), "liability stays one original request even when more outputs are retained")
			}
		})
	}
	for _, tc := range []struct {
		name string
		edit func(*relaycommon.RelayInfo, *billingexpr.SupplierLiabilityPreparedRequest, *billingexpr.SupplierLiabilityDomain)
	}{
		{"source override", func(_ *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest, _ *billingexpr.SupplierLiabilityDomain) {
			e.PluginSourceSHA256 = strings.Repeat("a", 64)
		}},
		{"version only cannot borrow source", func(_ *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest, _ *billingexpr.SupplierLiabilityDomain) {
			e.PluginVersion = "1.2.2"
		}},
		{"completion capability required", func(_ *relaycommon.RelayInfo, e *billingexpr.SupplierLiabilityPreparedRequest, _ *billingexpr.SupplierLiabilityDomain) {
			e.HasCompletionUsage = false
		}},
		{"retained exact would misstate variable output", func(_ *relaycommon.RelayInfo, _ *billingexpr.SupplierLiabilityPreparedRequest, d *billingexpr.SupplierLiabilityDomain) {
			d.SettlementUsagePolicy = "retained_exact"
		}},
		{"quantity cannot be narrowed to one", func(_ *relaycommon.RelayInfo, _ *billingexpr.SupplierLiabilityPreparedRequest, d *billingexpr.SupplierLiabilityDomain) {
			d.UsageBounds = map[string]billingexpr.SupplierLiabilityBound{"image_count": {Min: "1", Max: "1"}}
		}},
		{"interior count discount cannot evade the floor", func(i *relaycommon.RelayInfo, _ *billingexpr.SupplierLiabilityPreparedRequest, _ *billingexpr.SupplierLiabilityDomain) {
			i.TieredBillingSnapshot.ExprString = `u("image_count")==77 ? tier("unsafe",0.00001) : (` + supplierToAPIsRetailExpression + `)`
		}},
		{"unpriced completion coordinate", func(i *relaycommon.RelayInfo, _ *billingexpr.SupplierLiabilityPreparedRequest, _ *billingexpr.SupplierLiabilityDomain) {
			i.TieredBillingSnapshot.ExprString += ` + u("seconds")`
		}},
		{"saturated expression", func(i *relaycommon.RelayInfo, _ *billingexpr.SupplierLiabilityPreparedRequest, _ *billingexpr.SupplierLiabilityDomain) {
			i.TieredBillingSnapshot.ExprString = `tier("unsafe",u("image_count")*1e20)`
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, evidence, domain := supplierToAPIsFixture(t, "2k")
			tc.edit(info, evidence, &domain)
			info.TieredBillingSnapshot.ExprHash = billingexpr.ExprHashString(info.TieredBillingSnapshot.ExprString)
			domain.RetailExpressionSHA256 = info.TieredBillingSnapshot.ExprHash
			assert.False(t, supplierLiabilityToAPIsSource(info, evidence) && supplierToAPIsCompletionFloor(info.TieredBillingSnapshot, domain))
		})
	}
	for _, replacement := range []string{`"n":2`, `"n":0`, `"resolution":"8k"`, `"size":"1024x1024"`, `"reference_images":["http://synthetic.invalid/no.png"]`, `"priority":true`} {
		t.Run("unreviewed wire "+replacement, func(t *testing.T) {
			info, evidence, _ := supplierToAPIsFixture(t, "2k")
			var body map[string]any
			require.NoError(t, common.Unmarshal(evidence.Body, &body))
			var edit map[string]any
			require.NoError(t, common.Unmarshal([]byte("{"+replacement+"}"), &edit))
			maps.Copy(body, edit)
			raw, err := common.Marshal(body)
			require.NoError(t, err)
			evidence.Body = raw
			_, err = supplierLiabilityPreparedMediaParams(info, evidence, true)
			assert.Error(t, err)
		})
	}
}

func TestSupplierToAPIsBeforeFundingAdmission(t *testing.T) {
	info, evidence, domain := supplierToAPIsFixture(t, "2k")
	oldMemory, oldFX, oldQuota := common.MemoryCacheEnabled, operation_setting.USDExchangeRate, common.QuotaPerUnit
	common.MemoryCacheEnabled, operation_setting.USDExchangeRate, common.QuotaPerUnit = false, 7.3, 500000
	t.Cleanup(func() {
		common.MemoryCacheEnabled, operation_setting.USDExchangeRate, common.QuotaPerUnit = oldMemory, oldFX, oldQuota
	})
	channel := &model.Channel{Name: "synthetic-toapis-one-request", Key: "synthetic-account-only", Status: 1, Group: "default", Models: info.OriginModelName}
	require.NoError(t, model.DB.Create(channel).Error)
	t.Cleanup(func() { require.NoError(t, model.DB.Delete(channel).Error) })
	info.ChannelId, info.ApiKey = channel.Id, channel.Key
	info.UsingGroup, info.UserGroup = "default", "default"
	info.PriceData.GroupRatioInfo.GroupRatio = 1
	info.PriceData.Quota = info.TieredBillingSnapshot.EstimatedQuotaAfterGroup
	evidence.Headers = map[string]string{"Authorization": "Bearer " + channel.Key, "Content-Type": "application/json", "Accept": "application/json"}
	evidence.HeaderValues = map[string][]string{"Authorization": {"Bearer " + channel.Key}, "Content-Type": {"application/json"}, "Accept": {"application/json"}}
	info.SupplierLiabilityPolicy = &billingexpr.SupplierLiabilityPolicy{SchemaVersion: 1, Policy: "reviewed_domains", EvidenceSHA256: strings.Repeat("f", 64), EffectiveFrom: time.Now().Unix() - 1, EffectiveUntil: time.Now().Unix() + 60, CNYPerUSD: "7.3", QuotaPerUSD: "500000", Domains: []billingexpr.SupplierLiabilityDomain{domain}, Routes: []billingexpr.SupplierLiabilityRoute{{ID: domain.RouteID, ChannelID: channel.Id, ChannelConfigSHA256: model.CapacityChannelConfigHash(channel), CredentialSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(channel.Key))), UpstreamModel: info.UpstreamModelName, Protocol: evidence.Protocol, Method: evidence.Method, Origin: "https://synthetic.invalid", Path: "/v1/images/generations", PluginKey: evidence.PluginKey, PluginVersion: evidence.PluginVersion, PluginSourceSHA256: evidence.PluginSourceSHA256}}}
	require.NoError(t, billingexpr.ValidateSupplierLiabilityPolicy(info.SupplierLiabilityPolicy))
	info.SupplierLiabilityPolicy.Domains[0].Kind = "image_fixed"
	assert.Error(t, billingexpr.ValidateSupplierLiabilityPolicy(info.SupplierLiabilityPolicy), "variable task output is not an HTTP image carrier policy")
	info.SupplierLiabilityPolicy.Domains[0].Kind = domain.Kind
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	require.NoError(t, AssertTaskSupplierLiability(c, info, evidence, info.TieredBillingSnapshot.UsageFacts))
	assert.True(t, SupplierLiabilityTaskPrepared(info))
	assert.Nil(t, info.Billing, "the liability check itself cannot create funding")
	info.SupplierLiabilitySnapshot = nil
	info.SupplierLiabilityPolicy.Domains[0].MaximumAmount = "0.041096"
	assert.ErrorIs(t, AssertTaskSupplierLiability(c, info, evidence, info.TieredBillingSnapshot.UsageFacts), ErrSupplierLiabilityUnavailable, "cached but unaccepted requests must recheck an equal or higher supplier liability")
	assert.False(t, SupplierLiabilityTaskPrepared(info))
	info.SupplierLiabilityPolicy.Domains[0].MaximumAmount = domain.MaximumAmount
	info.TieredBillingSnapshot.GroupRatio = .5
	assert.ErrorIs(t, AssertTaskSupplierLiability(c, info, evidence, info.TieredBillingSnapshot.UsageFacts), ErrSupplierLiabilityUnavailable, "the effective group cannot be bypassed")
	info.TieredBillingSnapshot.GroupRatio = 1
	for _, liability := range []struct{ amount, currency, perUSD string }{{"0.146", "CNY", ""}, {"0.144", "CREDIT", "7.2"}} {
		info.SupplierLiabilityPolicy.Domains[0].MaximumAmount = liability.amount
		info.SupplierLiabilityPolicy.Domains[0].Currency = liability.currency
		info.SupplierLiabilityPolicy.Domains[0].PerUSD = liability.perUSD
		assert.NoError(t, AssertTaskSupplierLiability(c, info, evidence, info.TieredBillingSnapshot.UsageFacts), "supplier credits and platform CNY conversion remain separate")
	}
	info.SupplierLiabilityPolicy.Domains[0] = domain
	info.SupplierLiabilitySnapshot = nil
	oldGroups := ratio_setting.GroupRatio2JSONString()
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(oldGroups)) })
	groups := ratio_setting.GetGroupRatioCopy()
	groups["synthetic-toapis-discount"], groups["synthetic-toapis-free"] = .4, 0
	rawGroups, err := common.Marshal(groups)
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(string(rawGroups)))
	info.UsingGroup = "synthetic-toapis-discount"
	info.PriceData.GroupRatioInfo.GroupRatio, info.TieredBillingSnapshot.GroupRatio = .4, .4
	result, _, err := EvaluateTaskCompletionUsage(info.TieredBillingSnapshot, nil)
	require.NoError(t, err)
	info.PriceData.Quota, info.TieredBillingSnapshot.EstimatedQuotaAfterGroup = result.ActualQuotaAfterGroup, result.ActualQuotaAfterGroup
	assert.ErrorIs(t, AssertTaskSupplierLiability(c, info, evidence, info.TieredBillingSnapshot.UsageFacts), ErrSupplierLiabilityUnavailable, "a genuine effective discount below supplier liability must fail before funding")
	info.UsingGroup = "synthetic-toapis-free"
	info.PriceData.Quota, info.TieredBillingSnapshot.EstimatedQuotaAfterGroup = 0, 0
	info.PriceData.GroupRatioInfo.GroupRatio, info.TieredBillingSnapshot.GroupRatio = 0, 0
	assert.NoError(t, AssertTaskSupplierLiability(c, info, evidence, info.TieredBillingSnapshot.UsageFacts), "an existing explicitly free group is not made paid")
	assert.Nil(t, info.Billing)
	assert.False(t, SupplierLiabilityTaskPrepared(info))
}

func supplierCodeBloomFixture(t *testing.T, model string, body map[string]any, path string) (*relaycommon.RelayInfo, *billingexpr.SupplierLiabilityPreparedRequest) {
	t.Helper()
	source, err := builtinplugins.Source("codebloom-image")
	require.NoError(t, err)
	raw, err := common.Marshal(body)
	require.NoError(t, err)
	info := &relaycommon.RelayInfo{OriginModelName: model, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: model}}
	evidence := &billingexpr.SupplierLiabilityPreparedRequest{Method: "POST", URL: "https://synthetic.invalid" + path, BodyType: "json", Body: raw, BodySHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), PluginKey: "codebloom-image", PluginVersion: "1.0.1", PluginSourceSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(source))), HasCompletionUsage: true}
	return info, evidence
}

func TestSupplierCodeBloomFixedImageCarrier(t *testing.T) {
	t.Run("existing scalar generation and image Chat generation preserve original wire", func(t *testing.T) {
		for _, name := range []string{"grok-imagine-image", "grok-imagine-image-2.0", "gemini-3.1-flash-image-preview"} {
			info, evidence := supplierCodeBloomFixture(t, "ys-"+name, map[string]any{"model": name, "messages": []any{map[string]any{"role": "user", "content": "Synthetic image prompt"}}, "stream": false}, "/v1/chat/completions")
			before := string(evidence.Body)
			require.True(t, supplierLiabilityRetainedSource(info, evidence), name)
			params, err := supplierLiabilityPreparedMediaParams(info, evidence, true)
			require.NoError(t, err, name)
			assert.Equal(t, map[string]any{"model": name, "stream": false}, params)
			assert.True(t, supplierLiabilityDomainMatches(billingexpr.SupplierLiabilityDomain{ParamsExact: params}, params, nil))
			assert.Equal(t, before, string(evidence.Body))
		}
		info, evidence := supplierCodeBloomFixture(t, "ys-gpt-image-2.6", map[string]any{"model": "gpt-image-2.6", "prompt": "Synthetic image prompt", "size": "1024x1024", "n": 1, "response_format": "url"}, "/v1/images/generations")
		before := string(evidence.Body)
		params, err := supplierLiabilityPreparedMediaParams(info, evidence, true)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"model": "gpt-image-2.6", "size": "1024x1024", "n": float64(1), "response_format": "url"}, params)
		assert.Equal(t, before, string(evidence.Body))
	})
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
	}{
		{"different actual native model", func(b map[string]any) { b["model"] = "expensive-native" }},
		{"extra paid field", func(b map[string]any) { b["service_tier"] = "priority" }},
		{"streaming image", func(b map[string]any) { b["stream"] = true }},
		{"second user prompt", func(b map[string]any) {
			b["messages"] = append(b["messages"].([]any), map[string]any{"role": "user", "content": "second"})
		}},
		{"system prompt carrier", func(b map[string]any) { b["messages"].([]any)[0].(map[string]any)["role"] = "system" }},
		{"hidden tool control", func(b map[string]any) { b["messages"].([]any)[0].(map[string]any)["tools"] = []any{} }},
		{"reference image carrier", func(b map[string]any) {
			b["messages"].([]any)[0].(map[string]any)["content"] = []any{map[string]any{"type": "text", "text": "prompt"}, map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://synthetic.invalid/reference.png"}}}
		}},
		{"text array is not silently flattened", func(b map[string]any) {
			b["messages"].([]any)[0].(map[string]any)["content"] = []any{map[string]any{"type": "text", "text": "prompt"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"model": "grok-imagine-image", "messages": []any{map[string]any{"role": "user", "content": "Synthetic image prompt"}}, "stream": false}
			tc.edit(body)
			info, evidence := supplierCodeBloomFixture(t, "ys-grok-imagine-image", body, "/v1/chat/completions")
			_, err := supplierLiabilityPreparedMediaParams(info, evidence, true)
			assert.Error(t, err)
		})
	}
	t.Run("compiled source equality cannot be replaced by semver or another plugin", func(t *testing.T) {
		info, evidence := supplierCodeBloomFixture(t, "ys-grok-imagine-image", map[string]any{"model": "grok-imagine-image", "messages": []any{map[string]any{"role": "user", "content": "prompt"}}, "stream": false}, "/v1/chat/completions")
		original := *evidence
		evidence.PluginSourceSHA256 = strings.Repeat("a", 64)
		assert.False(t, supplierLiabilityRetainedSource(info, evidence))
		_, err := supplierLiabilityPreparedMediaParams(info, evidence, true)
		assert.Error(t, err, "an override cannot borrow the Chat projection")
		*evidence = original
		evidence.HasCompletionUsage = false
		assert.False(t, supplierLiabilityRetainedSource(info, evidence))
		*evidence = original
		evidence.PluginKey = "another-plugin"
		assert.False(t, supplierLiabilityRetainedSource(info, evidence))
		*evidence = original
		evidence.URL = "https://synthetic.invalid/v1/images/edits"
		_, err = supplierLiabilityPreparedMediaParams(info, evidence, true)
		assert.Error(t, err)
	})
	t.Run("original YC exact-source branch remains independent", func(t *testing.T) {
		source, err := builtinplugins.Source("ycapi")
		require.NoError(t, err)
		info := &relaycommon.RelayInfo{OriginModelName: "ycapi-flux-kontext", ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "ycapi-flux-kontext"}}
		evidence := &billingexpr.SupplierLiabilityPreparedRequest{PluginKey: "ycapi", HasCompletionUsage: true, PluginSourceSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(source)))}
		assert.True(t, supplierLiabilityRetainedSource(info, evidence))
		evidence.PluginSourceSHA256 = strings.Repeat("b", 64)
		assert.False(t, supplierLiabilityRetainedSource(info, evidence))
	})
	t.Run("fixed one-image completion keeps the original expression charge", func(t *testing.T) {
		facts := map[string]any{"image_count": float64(1)}
		expression := `tier("image",u("image_count")*0.1)`
		domain := billingexpr.SupplierLiabilityDomain{UsageExact: maps.Clone(facts)}
		evidence := &billingexpr.SupplierLiabilityPreparedRequest{PluginKey: "codebloom-image"}
		assert.True(t, supplierLiabilityRetainedFacts(evidence, domain, facts))
		assert.False(t, supplierLiabilityRetainedFacts(evidence, domain, map[string]any{"image_count": float64(2)}))
		assert.False(t, supplierLiabilityRetainedFacts(evidence, billingexpr.SupplierLiabilityDomain{}, facts))
		extra := billingexpr.SupplierLiabilityDomain{UsageExact: map[string]any{"image_count": float64(1), "seconds": float64(5)}}
		assert.False(t, supplierLiabilityRetainedFacts(evidence, extra, facts), "a plugin cannot acquire a second retained billing coordinate")
		assert.True(t, supplierLiabilityRetailInvariant(expression, true, facts, domain))
		assert.False(t, supplierLiabilityRetailInvariant(expression, false, facts, domain))
		snapshot := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: expression, ExprHash: billingexpr.ExprHashString(expression), GroupRatio: 1, QuotaPerUnit: 500000, TaskUsageBilling: true, UsageFacts: facts}
		before, _, err := EvaluateTaskCompletionUsage(snapshot, nil)
		require.NoError(t, err)
		after, settled, err := EvaluateTaskCompletionUsage(snapshot, map[string]any{})
		require.NoError(t, err)
		assert.Equal(t, 50000, before.ActualQuotaAfterGroup)
		assert.Equal(t, before.ActualQuotaAfterGroup, after.ActualQuotaAfterGroup)
		assert.Equal(t, facts, settled)
		assert.Equal(t, expression, snapshot.ExprString)
		require.NoError(t, AssertSupplierLiabilityQuota(after.ActualQuotaAfterGroup, "0.5", "CNY", "", "7.3", "500000"))
		require.Error(t, AssertSupplierLiabilityQuota(after.ActualQuotaAfterGroup, "0.73", "CNY", "", "7.3", "500000"), "equal supplier liability is still rejected")
	})
}

const supplierH3RetainedExpression = `(u("long_video") ? 2 : 1) * (u("resolution") == "2K" ? tier("2K", u("seconds") * 0.0410959 + u("input_video_seconds") * (0.15 / 7.3) + max(u("input_images") - 5, 0) * (0.05 / 7.3)) : u("resolution") == "768P" ? tier("768P", u("seconds") * 0.0410959 + u("input_video_seconds") * (0.09 / 7.3) + max(u("input_images") - 5, 0) * (0.05 / 7.3)) : u("resolution") == "480P" ? tier("480P", u("seconds") * 0.0410959 + u("input_video_seconds") * (0.06 / 7.3) + max(u("input_images") - 5, 0) * (0.05 / 7.3)) : tier("1080P", u("seconds") * 0.0410959 + u("input_video_seconds") * (0.14 / 7.3) + max(u("input_images") - 5, 0) * (0.05 / 7.3)))`

func supplierH3UsageFixture() (*billingexpr.BillingSnapshot, billingexpr.SupplierLiabilityDomain, *billingexpr.SupplierLiabilityPolicy) {
	snapshot := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprVersion: 1, ExprString: supplierH3RetainedExpression, ExprHash: billingexpr.ExprHashString(supplierH3RetainedExpression), TaskUsageBilling: true, GroupRatio: 1, QuotaPerUnit: 500000,
		UsageFacts: map[string]any{"seconds": float64(5), "resolution": "768P", "long_video": false, "input_images": float64(0), "input_video_seconds": float64(0)}}
	domain := billingexpr.SupplierLiabilityDomain{Kind: "task_usage", Currency: "CNY", RetailExpressionSHA256: snapshot.ExprHash, SettlementUsagePolicy: "bounded_components", UsageExact: map[string]any{"long_video": false},
		TaskUsage: &billingexpr.SupplierTaskUsageLiability{Profile: "hailuo_h3", AllowedMaterials: []string{"image", "video"}}}
	for _, rate := range []struct{ resolution, amount string }{{"480P", "0.06000236"}, {"768P", "0.0897396"}, {"1080P", "0.13997618"}, {"2K", "0.149566"}} {
		maximum := "30"
		if rate.resolution == "2K" {
			maximum = "15"
		}
		domain.TaskUsage.Variants = append(domain.TaskUsage.Variants, billingexpr.SupplierTaskUsageVariant{UsageExact: map[string]any{"resolution": rate.resolution, "long_video": false}, Multiplier: "1",
			UsageBounds: map[string]billingexpr.SupplierLiabilityBound{"seconds": {Min: "4", Max: maximum}, "input_images": {Min: "0", Max: "9"}, "input_video_seconds": {Min: "0", Max: "15"}},
			Components:  []billingexpr.SupplierTaskUsageComponent{{UsageKey: "seconds", Unit: "second", Amount: rate.amount, FreeQuantity: "0"}, {UsageKey: "input_video_seconds", Unit: "second", Amount: rate.amount, FreeQuantity: "0"}, {UsageKey: "input_images", Unit: "count", Amount: "0.0501486", FreeQuantity: "5"}}})
	}
	return snapshot, domain, &billingexpr.SupplierLiabilityPolicy{CNYPerUSD: "7.3", QuotaPerUSD: "500000"}
}

func TestSupplierH3BoundedUsageComponents(t *testing.T) {
	t.Run("joint affine proof covers all source completion quantities", func(t *testing.T) {
		snapshot, domain, policy := supplierH3UsageFixture()
		require.NoError(t, billingexpr.ValidateSupplierTaskUsageDomain(domain))
		assert.True(t, supplierH3UsageMarginProven(snapshot, domain, policy), "all four resolutions, image integers0..9 and continuous duration/reference rectangles must be proven")
		original := snapshot.ExprString
		before, _, err := EvaluateTaskCompletionUsage(snapshot, nil)
		require.NoError(t, err)
		assert.Equal(t, 102740, before.ActualQuotaAfterGroup)
		after, _, err := EvaluateTaskCompletionUsage(snapshot, map[string]any{"seconds": 4.5, "resolution": "480P", "input_images": float64(9), "input_video_seconds": float64(15)})
		require.NoError(t, err)
		require.NoError(t, AssertSupplierLiabilityQuota(after.ActualQuotaAfterGroup, "1.37064042", "CNY", "", "7.3", "500000"))
		assert.Equal(t, original, snapshot.ExprString, "normal completion still evaluates the original expression without a surcharge")
		assert.Equal(t, float64(5), snapshot.UsageFacts["seconds"])
	})
	for _, tc := range []struct {
		name string
		edit func(*billingexpr.BillingSnapshot, *billingexpr.SupplierLiabilityDomain, *billingexpr.SupplierLiabilityPolicy)
	}{
		{"missing actual resolution branch", func(_ *billingexpr.BillingSnapshot, d *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			d.TaskUsage.Variants = d.TaskUsage.Variants[:3]
		}},
		{"initial output cannot narrow completion bound", func(_ *billingexpr.BillingSnapshot, d *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			d.TaskUsage.Variants[0].UsageBounds["seconds"] = billingexpr.SupplierLiabilityBound{Min: "4", Max: "5"}
		}},
		{"input reference bound cannot be truncated", func(_ *billingexpr.BillingSnapshot, d *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			d.TaskUsage.Variants[0].UsageBounds["input_images"] = billingexpr.SupplierLiabilityBound{Min: "0", Max: "8"}
		}},
		{"unknown audio is not a free material", func(_ *billingexpr.BillingSnapshot, d *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			d.TaskUsage.AllowedMaterials = append(d.TaskUsage.AllowedMaterials, "audio")
		}},
		{"unknown long completion domain", func(_ *billingexpr.BillingSnapshot, d *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			d.UsageExact["long_video"] = true
		}},
		{"unknown supplier component", func(_ *billingexpr.BillingSnapshot, d *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			d.TaskUsage.Variants[0].Components[0].Amount = ""
		}},
		{"free-image allowance cannot hide a component", func(_ *billingexpr.BillingSnapshot, d *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			d.TaskUsage.Variants[0].Components[2].FreeQuantity = "6"
		}},
		{"group0 is not made paid", func(s *billingexpr.BillingSnapshot, _ *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			s.GroupRatio = 0
		}},
		{"unproven effective discount", func(s *billingexpr.BillingSnapshot, _ *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			s.GroupRatio = .01
		}},
		{"quota conversion mismatch", func(_ *billingexpr.BillingSnapshot, _ *billingexpr.SupplierLiabilityDomain, p *billingexpr.SupplierLiabilityPolicy) {
			p.QuotaPerUSD = "400000"
		}},
		{"underpriced actual output", func(s *billingexpr.BillingSnapshot, _ *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			s.ExprString = strings.ReplaceAll(s.ExprString, "0.0410959", "0.000001")
		}},
		{"nonlinear interior cannot borrow safe vertices", func(s *billingexpr.BillingSnapshot, _ *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			s.ExprString = `tier("unsafe", 100.0 - (u("seconds")-4)*(30-u("seconds")))`
		}},
		{"continuous conditional requires another proof", func(s *billingexpr.BillingSnapshot, _ *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			s.ExprString = `u("seconds") > 10 ? (` + s.ExprString + `) : (` + s.ExprString + `)`
		}},
		{"unpriced usage key", func(s *billingexpr.BillingSnapshot, _ *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			s.ExprString += ` + u("audio_seconds")`
		}},
		{"integer constant folding cannot wrap", func(s *billingexpr.BillingSnapshot, _ *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			s.ExprString += ` + (1000000000000 * 1000000000000)`
		}},
		{"nonfinite intermediate cannot cancel", func(s *billingexpr.BillingSnapshot, _ *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			s.ExprString += ` + u("seconds") * 1e308 / 1e308`
		}},
		{"saturated retail cannot be qualified", func(s *billingexpr.BillingSnapshot, _ *billingexpr.SupplierLiabilityDomain, _ *billingexpr.SupplierLiabilityPolicy) {
			s.ExprString = `(` + s.ExprString + `) * 1000000000000`
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot, domain, policy := supplierH3UsageFixture()
			tc.edit(snapshot, &domain, policy)
			snapshot.ExprHash = billingexpr.ExprHashString(snapshot.ExprString)
			domain.RetailExpressionSHA256 = snapshot.ExprHash
			assert.False(t, supplierH3UsageMarginProven(snapshot, domain, policy))
		})
	}
}

func TestSupplierH3TypedPreparedContent(t *testing.T) {
	fixture := func(body map[string]any) (*relaycommon.RelayInfo, *billingexpr.SupplierLiabilityPreparedRequest) {
		source, err := builtinplugins.Source("hailuo")
		require.NoError(t, err)
		raw, err := common.Marshal(body)
		require.NoError(t, err)
		return &relaycommon.RelayInfo{OriginModelName: "MiniMax-H3", ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "MiniMax-H3", ChannelBaseUrl: "https://metaso.cn/api/minimax"}},
			&billingexpr.SupplierLiabilityPreparedRequest{Method: "POST", URL: "https://metaso.cn/api/minimax/v2/video_generation", BodyType: "json", Body: raw, BodySHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), PluginKey: "hailuo", PluginVersion: "1.3.0", PluginSourceSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(source))), HasCompletionUsage: true}
	}
	base := func() map[string]any {
		return map[string]any{"model": "MiniMax-H3", "content": []any{map[string]any{"type": "text", "text": "Synthetic H3 prompt"}}, "resolution": "768P", "duration": 5, "ratio": "16:9", "context_ir_enabled": false, "fast_mode": false}
	}
	media := func(kind, role string) map[string]any {
		return map[string]any{"type": kind, "role": role, kind: map[string]any{"url": "https://synthetic.invalid/original"}}
	}
	t.Run("source-bound text, frames and reference quantities", func(t *testing.T) {
		body := base()
		body["content"] = append(body["content"].([]any), media("image_url", "first_frame"), media("image_url", "last_frame"))
		info, evidence := fixture(body)
		before := string(evidence.Body)
		require.True(t, supplierLiabilityH3Source(info, evidence))
		params, facts, counts, err := supplierLiabilityH3Params(info, evidence)
		require.NoError(t, err)
		assert.Equal(t, float64(2), facts["input_images"])
		assert.Equal(t, false, facts["long_video"])
		assert.Equal(t, float64(0), facts["input_video_seconds"])
		assert.Equal(t, 2, counts["image"])
		assert.Equal(t, map[string]any{"model": "MiniMax-H3", "ratio": "16:9", "context_ir_enabled": false, "fast_mode": false}, params)
		assert.Equal(t, before, string(evidence.Body))
		_, domain, _ := supplierH3UsageFixture()
		assert.True(t, supplierTaskMaterialsAllowed(domain.TaskUsage, counts))
		domain.TaskUsage.AllowedMaterials = nil
		assert.False(t, supplierTaskMaterialsAllowed(domain.TaskUsage, counts))
		body = base()
		for i := 0; i < 9; i++ {
			body["content"] = append(body["content"].([]any), media("image_url", "reference_image"))
		}
		for i := 0; i < 3; i++ {
			body["content"] = append(body["content"].([]any), media("video_url", "reference_video"))
		}
		info, evidence = fixture(body)
		_, facts, counts, err = supplierLiabilityH3Params(info, evidence)
		require.NoError(t, err)
		assert.Equal(t, float64(9), facts["input_images"])
		assert.Equal(t, float64(15), facts["input_video_seconds"])
		assert.Equal(t, 3, counts["video"])
		evidence.PluginSourceSHA256 = strings.Repeat("a", 64)
		assert.False(t, supplierLiabilityH3Source(info, evidence), "a semver-compatible override cannot borrow the builtin proof")
	})
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
	}{
		{"different actual model", func(b map[string]any) { b["model"] = "another-native" }},
		{"priority fee", func(b map[string]any) { b["fast_mode"] = true }},
		{"IR fee", func(b map[string]any) { b["context_ir_enabled"] = true }},
		{"unknown control", func(b map[string]any) { b["service_tier"] = "priority" }},
		{"unpriced audio", func(b map[string]any) {
			b["content"] = append(b["content"].([]any), media("audio_url", "reference_audio"))
		}},
		{"mixed frame and reference roles", func(b map[string]any) {
			b["content"] = append(b["content"].([]any), media("image_url", "first_frame"), media("video_url", "reference_video"))
		}},
		{"duplicate first frame role", func(b map[string]any) {
			b["content"] = append(b["content"].([]any), media("image_url", "first_frame"), media("image_url", "first_frame"))
		}},
		{"extra image over source limit", func(b map[string]any) {
			for i := 0; i < 10; i++ {
				b["content"] = append(b["content"].([]any), media("image_url", "reference_image"))
			}
		}},
		{"unknown media role", func(b map[string]any) { b["content"] = append(b["content"].([]any), media("image_url", "unreviewed")) }},
		{"file placeholder is not a measured URL", func(b map[string]any) {
			b["content"] = append(b["content"].([]any), map[string]any{"type": "image_url", "role": "first_frame", "image_url": map[string]any{"url": map[string]any{"__fileRef": "request_file:image"}}})
		}},
		{"adaptive without visual", func(b map[string]any) { b["ratio"] = "adaptive" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := base()
			tc.edit(body)
			info, evidence := fixture(body)
			_, _, _, err := supplierLiabilityH3Params(info, evidence)
			assert.Error(t, err)
		})
	}
}

func TestSupplierH3LongRequestLiability(t *testing.T) {
	longFixture := func() (*billingexpr.BillingSnapshot, billingexpr.SupplierLiabilityDomain, *billingexpr.SupplierLiabilityPolicy) {
		snapshot, domain, policy := supplierH3UsageFixture()
		snapshot.UsageFacts = map[string]any{"seconds": float64(30), "resolution": "768P", "long_video": true, "input_images": float64(9), "input_video_seconds": float64(15)}
		domain.UsageExact = nil
		for _, short := range domain.TaskUsage.Variants {
			long := short
			long.UsageExact, long.UsageBounds = maps.Clone(short.UsageExact), maps.Clone(short.UsageBounds)
			long.UsageExact["long_video"], long.Multiplier = true, "2"
			// Private completion upper only: a missing second value can retain30
			// after the builtin reports2K. Initial2K>15 stays invalid.
			if long.UsageExact["resolution"] == "2K" {
				long.UsageBounds["seconds"] = billingexpr.SupplierLiabilityBound{Min: "4", Max: "30"}
			}
			domain.TaskUsage.Variants = append(domain.TaskUsage.Variants, long)
		}
		return snapshot, domain, policy
	}
	t.Run("long request has an explicit doubled component domain", func(t *testing.T) {
		snapshot, domain, policy := longFixture()
		require.NoError(t, billingexpr.ValidateSupplierTaskUsageDomain(domain))
		require.True(t, supplierH3UsageMarginProven(snapshot, domain, policy))
		originalExpression := snapshot.ExprString
		originalFacts := maps.Clone(snapshot.UsageFacts)
		for _, tc := range []struct {
			resolution string
			seconds    float64
			cost       string
		}{
			{"480P", 30, "5.8014012"},
			{"768P", 30, "8.4777528"},
			{"1080P", 30, "12.999045"},
			// The source may report a changed completion resolution. This
			// bounded short 2K completion does not admit a 2K long request.
			{"2K", 15, "9.3751488"},
		} {
			t.Run(tc.resolution, func(t *testing.T) {
				result, facts, err := EvaluateTaskCompletionUsage(snapshot, map[string]any{"seconds": tc.seconds, "resolution": tc.resolution, "input_images": float64(9), "input_video_seconds": float64(15)})
				require.NoError(t, err)
				assert.Equal(t, true, facts["long_video"], "completion omits and therefore retains the frozen request's long condition")
				require.NoError(t, AssertSupplierLiabilityQuota(result.ActualQuotaAfterGroup, tc.cost, "CNY", "", "7.3", "500000"))
				short := *snapshot
				short.UsageFacts = maps.Clone(snapshot.UsageFacts)
				short.UsageFacts["long_video"] = false
				shortResult, _, err := EvaluateTaskCompletionUsage(&short, map[string]any{"seconds": tc.seconds, "resolution": tc.resolution, "input_images": float64(9), "input_video_seconds": float64(15)})
				require.NoError(t, err)
				assert.InDelta(t, float64(shortResult.ActualQuotaAfterGroup)*2, float64(result.ActualQuotaAfterGroup), 1, "the unchanged retail expression doubles its whole component sum, with one normal rounding")
				assert.Equal(t, originalExpression, snapshot.ExprString)
				assert.Equal(t, originalFacts, snapshot.UsageFacts)
			})
		}
	})
	t.Run("request boundary determines long before funding", func(t *testing.T) {
		source, err := builtinplugins.Source("hailuo")
		require.NoError(t, err)
		plugin, err := jsplugin.NewRegistry().RegisterFactory(source, jsplugin.Options{Key: "hailuo"})
		require.NoError(t, err)
		for _, tc := range []struct {
			resolution    string
			seconds       float64
			long, allowed bool
		}{
			{"480P", 15, false, true}, {"480P", 16, true, true}, {"480P", 30, true, true},
			{"768P", 16, true, true}, {"768P", 30, true, true}, {"1080P", 30, true, true},
			{"1080P", 31, false, false}, {"2K", 15, false, true}, {"2K", 16, false, false}, {"2K", 30, false, false},
		} {
			t.Run(fmt.Sprintf("%s-%g", tc.resolution, tc.seconds), func(t *testing.T) {
				body := map[string]any{"model": "MiniMax-H3", "content": []any{map[string]any{"type": "text", "text": "Synthetic H3 long request"}}, "resolution": tc.resolution, "duration": tc.seconds, "ratio": "16:9", "context_ir_enabled": false, "fast_mode": false}
				value, buildErr := plugin.Engine.Call(t.Context(), "buildSubmitRequest", map[string]any{
					"requestBody": map[string]any{"model": "MiniMax-H3", "prompt": "Synthetic H3 long request", "duration": tc.seconds, "resolution": tc.resolution, "ratio": "16:9"},
					"model":       "MiniMax-H3", "upstreamModel": "MiniMax-H3", "baseUrl": "https://metaso.cn/api/minimax", "apiKey": "synthetic-noncredential",
				})
				if tc.allowed {
					require.NoError(t, buildErr)
					raw, err := common.Marshal(value)
					require.NoError(t, err)
					var built map[string]any
					require.NoError(t, common.Unmarshal(raw, &built))
					body = built["body"].(map[string]any)
					assert.Equal(t, tc.seconds, body["duration"], "the real adapter never downgrades or splits a valid long request")
				} else {
					require.Error(t, buildErr, "the real adapter rejects2K-long and31s before any provider IO")
				}
				raw, err := common.Marshal(body)
				require.NoError(t, err)
				info := &relaycommon.RelayInfo{OriginModelName: "MiniMax-H3", ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "MiniMax-H3", ChannelBaseUrl: "https://metaso.cn/api/minimax"}}
				e := &billingexpr.SupplierLiabilityPreparedRequest{Method: "POST", URL: "https://metaso.cn/api/minimax/v2/video_generation", BodyType: "json", Body: raw, BodySHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), PluginKey: "hailuo", PluginVersion: "1.3.0", PluginSourceSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(source))), HasCompletionUsage: true}
				require.True(t, supplierLiabilityH3Source(info, e))
				params, facts, _, err := supplierLiabilityH3Params(info, e)
				if !tc.allowed {
					require.Error(t, err)
					return
				}
				require.NoError(t, err)
				assert.Equal(t, tc.seconds, facts["seconds"])
				assert.Equal(t, tc.long, facts["long_video"])
				_, short, _ := supplierH3UsageFixture()
				_, long, _ := longFixture()
				short.ParamsExact, long.ParamsExact = maps.Clone(params), maps.Clone(params)
				assert.Equal(t, !tc.long, supplierLiabilityDomainMatches(short, params, facts))
				assert.True(t, supplierLiabilityDomainMatches(long, params, facts), "combined policy preserves the same short request and adds only source-derived long")
				assert.Equal(t, raw, e.Body, "ordered owned request bytes stay untouched")
			})
		}
	})
	t.Run("actual route and long policy are checked before any funding", func(t *testing.T) {
		snapshot, domain, policy := longFixture()
		snapshot.UsageFacts = map[string]any{"seconds": float64(30), "resolution": "768P", "long_video": true, "input_images": float64(0), "input_video_seconds": float64(0)}
		result, _, err := EvaluateTaskCompletionUsage(snapshot, nil)
		require.NoError(t, err)
		snapshot.EstimatedQuotaAfterGroup = result.ActualQuotaAfterGroup
		oldMemory, oldFX, oldQuota := common.MemoryCacheEnabled, operation_setting.USDExchangeRate, common.QuotaPerUnit
		common.MemoryCacheEnabled, operation_setting.USDExchangeRate, common.QuotaPerUnit = false, 7.3, 500000
		t.Cleanup(func() {
			common.MemoryCacheEnabled, operation_setting.USDExchangeRate, common.QuotaPerUnit = oldMemory, oldFX, oldQuota
		})
		base := "https://metaso.cn/api/minimax"
		channel := &model.Channel{Name: "synthetic-h3-long-policy", Type: 35, Key: "synthetic-account-only", BaseURL: &base, Status: 1, Group: "default", Models: "MiniMax-H3"}
		require.NoError(t, model.DB.Create(channel).Error)
		t.Cleanup(func() { require.NoError(t, model.DB.Delete(channel).Error) })
		source, err := builtinplugins.Source("hailuo")
		require.NoError(t, err)
		body := map[string]any{"model": "MiniMax-H3", "content": []any{map[string]any{"type": "text", "text": "Synthetic long admission"}}, "resolution": "768P", "duration": float64(30), "ratio": "16:9", "context_ir_enabled": false, "fast_mode": false}
		raw, err := common.Marshal(body)
		require.NoError(t, err)
		e := &billingexpr.SupplierLiabilityPreparedRequest{Method: "POST", URL: base + "/v2/video_generation", Protocol: "task_plugin", BodyType: "json", Body: raw, BodySHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), PluginKey: "hailuo", PluginVersion: "1.3.0", PluginSourceSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(source))), HasCompletionUsage: true,
			Headers: map[string]string{"Authorization": "Bearer " + channel.Key, "Content-Type": "application/json"}, HeaderValues: map[string][]string{"Authorization": {"Bearer " + channel.Key}, "Content-Type": {"application/json"}}}
		info := &relaycommon.RelayInfo{OriginModelName: "MiniMax-H3", ChannelMeta: &relaycommon.ChannelMeta{ChannelId: channel.Id, ApiKey: channel.Key, UpstreamModelName: "MiniMax-H3", ChannelBaseUrl: base}, UsingGroup: "default", UserGroup: "default", TieredBillingSnapshot: snapshot}
		info.PriceData.GroupRatioInfo.GroupRatio, info.PriceData.Quota = 1, result.ActualQuotaAfterGroup
		domain.ID, domain.RouteID = "h3-long-reviewed", "h3-current-account"
		domain.ParamsExact = map[string]any{"model": "MiniMax-H3", "ratio": "16:9", "context_ir_enabled": false, "fast_mode": false}
		policy.SchemaVersion, policy.Policy, policy.EvidenceSHA256, policy.EffectiveFrom, policy.EffectiveUntil = 1, "reviewed_domains", strings.Repeat("f", 64), time.Now().Unix()-1, time.Now().Unix()+60
		policy.Domains = []billingexpr.SupplierLiabilityDomain{domain}
		policy.Routes = []billingexpr.SupplierLiabilityRoute{{ID: domain.RouteID, ChannelID: channel.Id, ChannelConfigSHA256: model.CapacityChannelConfigHash(channel), CredentialSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(channel.Key))), UpstreamModel: "MiniMax-H3", Protocol: "task_plugin", Method: "POST", Origin: "https://metaso.cn", Path: "/api/minimax/v2/video_generation", PluginKey: "hailuo", PluginVersion: "1.3.0", PluginSourceSHA256: e.PluginSourceSHA256}}
		info.SupplierLiabilityPolicy = policy
		require.NoError(t, billingexpr.ValidateSupplierLiabilityPolicy(policy))
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		require.NoError(t, AssertTaskSupplierLiability(c, info, e, snapshot.UsageFacts))
		assert.True(t, SupplierLiabilityTaskPrepared(info))
		assert.Nil(t, info.Billing, "the actual liability admission has not created funding or provider IO")
		oldShort, originalShortDomain, _ := supplierH3UsageFixture()
		assert.Equal(t, originalShortDomain.TaskUsage.Variants, domain.TaskUsage.Variants[:4], "all four original short variants remain exact")
		shortInfo := *info
		shortInfo.SupplierLiabilitySnapshot = nil
		shortInfo.TieredBillingSnapshot = oldShort
		oldShort.UsageFacts = maps.Clone(snapshot.UsageFacts)
		oldShort.UsageFacts["seconds"], oldShort.UsageFacts["long_video"] = float64(15), false
		shortResult, _, err := EvaluateTaskCompletionUsage(oldShort, nil)
		require.NoError(t, err)
		oldShort.EstimatedQuotaAfterGroup, shortInfo.PriceData.Quota = shortResult.ActualQuotaAfterGroup, shortResult.ActualQuotaAfterGroup
		shortBody := maps.Clone(body)
		shortBody["duration"] = float64(15)
		rawShort, err := common.Marshal(shortBody)
		require.NoError(t, err)
		shortPrepared := *e
		shortPrepared.Body, shortPrepared.BodySHA256 = rawShort, fmt.Sprintf("%x", sha256.Sum256(rawShort))
		require.NoError(t, AssertTaskSupplierLiability(c, &shortInfo, &shortPrepared, oldShort.UsageFacts), "the merged domain preserves actual short admission and its original charge")
		assert.True(t, SupplierLiabilityTaskPrepared(&shortInfo))
		assert.Nil(t, shortInfo.Billing)
		for _, flag := range []string{"fast_mode", "context_ir_enabled"} {
			bad := maps.Clone(body)
			bad[flag] = true
			raw, err := common.Marshal(bad)
			require.NoError(t, err)
			wrong := *e
			wrong.Body, wrong.BodySHA256 = raw, fmt.Sprintf("%x", sha256.Sum256(raw))
			info.SupplierLiabilitySnapshot = nil
			assert.ErrorIs(t, AssertTaskSupplierLiability(c, info, &wrong, snapshot.UsageFacts), ErrSupplierLiabilityUnavailable)
			assert.Nil(t, info.Billing)
			assert.False(t, SupplierLiabilityTaskPrepared(info))
		}
	})
	t.Run("source completion without a valid second value remains inside the proof", func(t *testing.T) {
		source, err := builtinplugins.Source("hailuo")
		require.NoError(t, err)
		plugin, err := jsplugin.NewRegistry().RegisterFactory(source, jsplugin.Options{Key: "hailuo"})
		require.NoError(t, err)
		for _, usage := range []any{nil, map[string]any{"output_seconds": float64(30)}} {
			snapshot, domain, policy := longFixture()
			value, err := plugin.Engine.Call(t.Context(), "extractUsageOnComplete", map[string]any{"baseUrl": "https://metaso.cn/api/minimax"}, nil,
				map[string]any{"task": map[string]any{"resolution": "2K", "usage": usage}})
			require.NoError(t, err)
			raw, err := common.Marshal(value)
			require.NoError(t, err)
			var completion map[string]any
			require.NoError(t, common.Unmarshal(raw, &completion))
			assert.Equal(t, map[string]any{"resolution": "2K"}, completion, "the exact builtin omits missing and out-of-contract2K seconds")
			result, facts, err := EvaluateTaskCompletionUsage(snapshot, completion)
			require.NoError(t, err)
			assert.Equal(t, float64(30), facts["seconds"], "normal overlay retains the original long request duration")
			assert.Equal(t, true, facts["long_video"])
			require.NoError(t, AssertSupplierLiabilityQuota(result.ActualQuotaAfterGroup, "13.8621288", "CNY", "", "7.3", "500000"), "private worst completion upper, not an actual2K30 tariff or invoice")
			covered := false
			for _, variant := range domain.TaskUsage.Variants {
				if variant.UsageExact["resolution"] == facts["resolution"] && variant.UsageExact["long_video"] == facts["long_video"] {
					maximum, err := billingexpr.SupplierLiabilityDecimal(variant.UsageBounds["seconds"].Max, true)
					require.NoError(t, err)
					covered = maximum.GreaterThanOrEqual(decimal.NewFromFloat(facts["seconds"].(float64)))
				}
			}
			assert.True(t, covered, "a proof cannot omit the exact builtin's fallback completion facts")
			assert.True(t, supplierH3UsageMarginProven(snapshot, domain, policy))
		}
	})
	t.Run("old short2K completion limit is unchanged", func(t *testing.T) {
		_, domain, _ := supplierH3UsageFixture()
		require.NoError(t, billingexpr.ValidateSupplierTaskUsageDomain(domain))
		domain.TaskUsage.Variants[3].UsageBounds["seconds"] = billingexpr.SupplierLiabilityBound{Min: "4", Max: "30"}
		assert.Error(t, billingexpr.ValidateSupplierTaskUsageDomain(domain))
	})
	for _, tc := range []struct {
		name string
		edit func(*billingexpr.SupplierLiabilityDomain)
	}{
		{"long must include multiplier two", func(d *billingexpr.SupplierLiabilityDomain) { d.TaskUsage.Variants[4].Multiplier = "1" }},
		{"all variants retain original long selector", func(d *billingexpr.SupplierLiabilityDomain) { d.TaskUsage.Variants[5].UsageExact["long_video"] = false }},
		{"private completion upper cannot exceed thirty", func(d *billingexpr.SupplierLiabilityDomain) {
			d.TaskUsage.Variants[7].UsageBounds["seconds"] = billingexpr.SupplierLiabilityBound{Min: "4", Max: "31"}
		}},
		{"cannot omit a reachable completion resolution", func(d *billingexpr.SupplierLiabilityDomain) { d.TaskUsage.Variants = d.TaskUsage.Variants[:7] }},
		{"domain-level long flag cannot select an incomplete combined tariff", func(d *billingexpr.SupplierLiabilityDomain) { d.UsageExact = map[string]any{"long_video": "true"} }},
		{"duplicate pair cannot replace a missing band", func(d *billingexpr.SupplierLiabilityDomain) { d.TaskUsage.Variants[7] = d.TaskUsage.Variants[6] }},
		{"third nonboolean band cannot select a tariff", func(d *billingexpr.SupplierLiabilityDomain) {
			d.TaskUsage.Variants[7].UsageExact["long_video"] = "true"
		}},
		{"audio remains unavailable", func(d *billingexpr.SupplierLiabilityDomain) {
			d.TaskUsage.AllowedMaterials = append(d.TaskUsage.AllowedMaterials, "audio")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot, domain, policy := longFixture()
			tc.edit(&domain)
			assert.Error(t, billingexpr.ValidateSupplierTaskUsageDomain(domain))
			assert.False(t, supplierH3UsageMarginProven(snapshot, domain, policy))
		})
	}
}
