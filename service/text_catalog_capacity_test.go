package service

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/codebloom"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPublishedCodeBloomTextUsesEffectiveCapacityAndCompleteUnverifiedContract(t *testing.T) {
	common.OptionMapRWMutex.Lock()
	previous := common.OptionMap
	common.OptionMap = maps.Clone(previous)
	if common.OptionMap == nil {
		common.OptionMap = map[string]string{}
	}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = previous
		common.OptionMapRWMutex.Unlock()
	})
	const version = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	for _, id := range []string{"ys-kimi-k2.7-code", "ys-mimo-v2.5"} {
		document := map[string]any{"schema_version": 1, "published": map[string]any{id: map[string]any{
			"version": version, "published_at": int64(1797465600), "definition": map[string]any{
				"model_name": id, "kind": "text", "enabled": true, "routes": []any{map[string]any{"channel_id": 48, "group": "default", "upstream_model": strings.TrimPrefix(id, "ys-"), "enabled": true}},
			},
		}}}
		raw, err := common.Marshal(document)
		require.NoError(t, err)
		common.OptionMapRWMutex.Lock()
		common.OptionMap[model.ModelConfigurationKey] = string(raw)
		common.OptionMapRWMutex.Unlock()
		parameters := codebloom.ClientParameters(id)
		require.NotNil(t, parameters)
		capacity := model.EffectiveModelCapacity{ContextWindow: common.GetPointer(32768), MaxOutputTokens: common.GetPointer(8192), DefaultOutputTokens: common.GetPointer(4096)}
		projected, err := WithEffectiveTextCatalogCapacity(id, parameters, capacity)
		require.NoError(t, err)
		wire, err := common.Marshal(projected)
		require.NoError(t, err)
		var decoded map[string]any
		require.NoError(t, common.Unmarshal(wire, &decoded))
		caps := decoded["x-text-capabilities"].(map[string]any)
		assert.EqualValues(t, 2, caps["schema_version"])
		assert.EqualValues(t, 32768, caps["max_input_tokens"])
		assert.EqualValues(t, 32768, caps["context_window"])
		assert.EqualValues(t, 8192, caps["max_output_tokens"])
		assert.EqualValues(t, 4096, caps["default_output_tokens"])
		assert.Equal(t, "gateway_policy", caps["context_window_source"])
		assert.Nil(t, caps["native_max_input_tokens"])
		assert.Nil(t, caps["native_max_output_tokens"])
		assert.Equal(t, version, caps["revision"])
		_, err = time.Parse(time.RFC3339, caps["checked_at"].(string))
		require.NoError(t, err)
		for _, feature := range []string{"tools", "vision", "reasoning"} {
			assert.Equal(t, false, caps[feature])
			assert.Equal(t, "unverified", caps["verification"].(map[string]any)[feature])
		}
		assert.Equal(t, true, caps["stream"])
		assert.Equal(t, []any{"text"}, caps["input_modalities"])
		assert.Equal(t, map[string]any{"protocol": "openai-chat", "roundtrip_verified": false, "verified_tool_choices": []any{}, "parallel_calls": "unverified"}, caps["tools_config"])
		assert.Equal(t, map[string]any{"verified_transports": []any{}, "verified_mime_types": []any{}, "billing": "unverified"}, caps["vision_config"])
		assert.Equal(t, "unknown", caps["reasoning_mode"])
		assert.Equal(t, map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}, caps["reasoning_controls"])
		assert.Equal(t, "provider_default", caps["reasoning_omit_behavior"])
		assert.Equal(t, "available", caps["operational_status"])
		assert.NotContains(t, parameters["x-text-capabilities"], "max_input_tokens", "projection does not mutate a cached source map")
		_, err = WithEffectiveTextCatalogCapacity(id, parameters, model.EffectiveModelCapacity{})
		require.Error(t, err, "an unavailable gateway capacity cannot become a guessed native maximum")
		if candidate, exists := codebloom.Lookup(id); exists {
			assert.False(t, candidate.ActivationReady)
		}
	}
}
