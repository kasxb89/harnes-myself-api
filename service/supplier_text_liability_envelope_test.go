package service

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func supplierYCEnvelopeFixture(t *testing.T) (*relaycommon.RelayInfo, map[string]any) {
	t.Helper()
	const name = "ycapi-gpt-6.1-sol"
	body, err := ycapi.ChatEnvelope(name, map[string]any{
		"model": name, "max_tokens": 128,
		"messages": []any{map[string]any{"role": "user", "content": "Synthetic ordinary text"}},
	})
	require.NoError(t, err)
	// ChatEnvelope writes its Go output budget as int. The real admission guard
	// inspects the final HTTP JSON, whose numbers decode to float64.
	raw, err := common.Marshal(body)
	require.NoError(t, err)
	var wire map[string]any
	require.NoError(t, common.Unmarshal(raw, &wire))
	return &relaycommon.RelayInfo{OriginModelName: name, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: name}}, wire
}

func TestSupplierYCFixedLaneTokenEnvelope(t *testing.T) {
	t.Run("current catalog envelopes retain exact price coordinates without changing wire", func(t *testing.T) {
		models, err := ycapi.Models()
		require.NoError(t, err)
		count := 0
		for _, entry := range models {
			if entry.Kind != "text" {
				continue
			}
			count++
			body, err := ycapi.ChatEnvelope(entry.ID, map[string]any{"model": entry.ID, "max_tokens": 128, "messages": []any{map[string]any{"role": "user", "content": "Synthetic text"}}})
			require.NoError(t, err, entry.ID)
			before, err := common.Marshal(body)
			require.NoError(t, err)
			info := &relaycommon.RelayInfo{OriginModelName: entry.ID, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: entry.ID}}
			view, ok := supplierYCTextEnvelope(info, body)
			require.True(t, ok, entry.ID)
			assert.Equal(t, entry.UpstreamID, view["model_id"])
			assert.Equal(t, entry.Prices[0].LaneID, view["lane_id"])
			exact := map[string]any{"model_id": entry.UpstreamID, "modality": "chat", "lane_id": entry.Prices[0].LaneID}
			assert.True(t, supplierTokenParamsMatch(view, exact))
			assert.True(t, supplierTokenRootFields(view, exact))
			assert.False(t, supplierTokenRootFields(view, nil), "envelope coordinates cannot be dropped from policy")
			view["max_tokens"] = float64(64)
			after, err := common.Marshal(body)
			require.NoError(t, err)
			assert.Equal(t, before, after, "only an owned validation view may change")
		}
		require.Positive(t, count)
	})
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
	}{
		{"different native model", func(b map[string]any) { b["model_id"] = "another-native" }},
		{"different lane", func(b map[string]any) { b["lane_id"] = "another-lane" }},
		{"different modality", func(b map[string]any) { b["modality"] = "audio" }},
		{"extra top-level price coordinate", func(b map[string]any) { b["priority"] = "fast" }},
		{"missing stream", func(b map[string]any) { delete(b, "stream") }},
		{"nonboolean stream", func(b map[string]any) { b["stream"] = "false" }},
		{"empty messages", func(b map[string]any) { b["messages"] = []any{} }},
		{"nested route override", func(b map[string]any) { b["params"].(map[string]any)["lane_id"] = "another-lane" }},
		{"nested model override", func(b map[string]any) { b["params"].(map[string]any)["model"] = "another-model" }},
		{"missing actual output limit", func(b map[string]any) { delete(b["params"].(map[string]any), "max_tokens") }},
		{"opaque metadata accounting", func(b map[string]any) { b["params"].(map[string]any)["metadata"] = map[string]any{"priority": "fast"} }},
		{"provider search control", func(b map[string]any) { b["params"].(map[string]any)["web_search_options"] = map[string]any{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, body := supplierYCEnvelopeFixture(t)
			tc.edit(body)
			_, ok := supplierYCTextEnvelope(info, body)
			assert.False(t, ok)
		})
	}
	t.Run("ordinary-token domain and complete costs remain required", func(t *testing.T) {
		info, body := supplierYCEnvelopeFixture(t)
		view, ok := supplierYCTextEnvelope(info, body)
		require.True(t, ok)
		token := &billingexpr.SupplierTokenLiability{InputAmount: "1", OutputAmount: "1", CacheMode: "none", InputSemantic: "openai_includes_cache", Units: 1000000, MaximumTokens: 256, RateScope: "maximum_reviewed_domain"}
		assert.True(t, supplierOrdinaryTokenBody(view, "openai", token))
		policy := &billingexpr.SupplierLiabilityPolicy{CNYPerUSD: "7.3", QuotaPerUSD: "500000"}
		domain := &billingexpr.SupplierLiabilityDomain{Currency: "USD", Token: token}
		expression := `tier("retail",p+c>0 ? (p+c)*1.2+2.0 : 0.0)`
		assert.True(t, supplierTokenMarginProven(expression, 1, domain, policy))
		assert.False(t, supplierTokenMarginProven(`tier("equal",p+c)`, 1, domain, policy))
		assert.False(t, supplierTokenMarginProven(expression, 0, domain, policy), "a free group is not invented positive margin")
		token.CacheMode = "read"
		assert.False(t, supplierTokenMarginProven(expression, 1, domain, policy), "unknown cache rate cannot become zero")
		token.CacheMode = "write"
		assert.False(t, supplierOrdinaryTokenBody(view, "openai", token), "the YC wire does not establish native Claude cache-write accounting")
		token.CacheMode = "none"
		view["tools"] = []any{map[string]any{"type": "web_search_preview"}}
		assert.False(t, supplierOrdinaryTokenBody(view, "openai", token))
		delete(view, "tools")
		view["messages"] = []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://synthetic.invalid/reference.png"}}}}}
		assert.False(t, supplierOrdinaryTokenBody(view, "openai", token))
		view["messages"] = []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "text", "cache_control": map[string]any{"type": "ephemeral"}}}}}
		assert.False(t, supplierOrdinaryTokenBody(view, "openai", token))
	})
}
