package service

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	builtinplugins "github.com/QuantumNous/new-api/plugins"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
