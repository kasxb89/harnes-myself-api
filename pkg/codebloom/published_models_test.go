package codebloom

import (
	"encoding/json"
	"maps"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func preservePublishedModelOption(t *testing.T) {
	t.Helper()
	common.OptionMapRWMutex.Lock()
	if common.OptionMap == nil {
		common.OptionMap = make(map[string]string)
	}
	previous, exists := common.OptionMap[publishedConfigurationKey]
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		defer common.OptionMapRWMutex.Unlock()
		if exists {
			common.OptionMap[publishedConfigurationKey] = previous
		} else {
			delete(common.OptionMap, publishedConfigurationKey)
		}
	})
}

func setPublishedModelOption(raw string) {
	common.OptionMapRWMutex.Lock()
	common.OptionMap[publishedConfigurationKey] = raw
	common.OptionMapRWMutex.Unlock()
}

func publishedModelTestDocument(t *testing.T, id, kind string, change func(map[string]any)) string {
	t.Helper()
	definition := map[string]any{
		"model_name": id, "kind": kind, "enabled": true,
		"routes": []any{map[string]any{
			"channel_id": 48, "group": "default", "upstream_model": strings.TrimPrefix(id, "ys-"), "enabled": true,
		}},
	}
	if change != nil {
		change(definition)
	}
	raw, err := json.Marshal(map[string]any{"schema_version": 1, "published": map[string]any{id: map[string]any{"version": strings.Repeat("a", 64), "published_at": int64(1797465600), "definition": definition}}})
	require.NoError(t, err)
	return string(raw)
}

func TestPublishedCodeBloomModelAvailability(t *testing.T) {
	preservePublishedModelOption(t)
	const id = "ys-gemini-nano-banana-2.1"
	// Isolate a declaration-only candidate without editing any retained proof.
	originalQualifications := liveImages
	liveImages = maps.Clone(liveImages)
	delete(liveImages, id)
	t.Cleanup(func() { liveImages = originalQualifications })
	model, ok := Lookup(id)
	require.True(t, ok)
	require.False(t, model.ActivationReady)
	valid := publishedModelTestDocument(t, id, "image", nil)
	for name, raw := range map[string]string{
		"absent":                   "",
		"malformed":                "{",
		"wrong_schema":             strings.Replace(valid, `"schema_version":1`, `"schema_version":2`, 1),
		"missing_version":          strings.Replace(valid, `"version":"`+strings.Repeat("a", 64)+`"`, `"version":""`, 1),
		"missing_publication_time": strings.Replace(valid, `"published_at":1797465600`, `"published_at":0`, 1),
		"draft_only":               strings.Replace(valid, `"published":`, `"drafts":`, 1),
		"disabled":                 publishedModelTestDocument(t, id, "image", func(d map[string]any) { d["enabled"] = false }),
		"wrong_kind":               publishedModelTestDocument(t, id, "text", nil),
		"wrong_name":               publishedModelTestDocument(t, id, "image", func(d map[string]any) { d["model_name"] = "another-model" }),
		"no_route":                 publishedModelTestDocument(t, id, "image", func(d map[string]any) { d["routes"] = []any{} }),
		"disabled_route":           publishedModelTestDocument(t, id, "image", func(d map[string]any) { d["routes"].([]any)[0].(map[string]any)["enabled"] = false }),
		"wrong_upstream":           publishedModelTestDocument(t, id, "image", func(d map[string]any) { d["routes"].([]any)[0].(map[string]any)["upstream_model"] = "other-image" }),
		"no_channel":               publishedModelTestDocument(t, id, "image", func(d map[string]any) { d["routes"].([]any)[0].(map[string]any)["channel_id"] = 0 }),
		"no_group":                 publishedModelTestDocument(t, id, "image", func(d map[string]any) { d["routes"].([]any)[0].(map[string]any)["group"] = " " }),
		"oversized":                strings.Repeat(" ", maxPublishedConfigurationBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			setPublishedModelOption(raw)
			assert.False(t, PubliclyAvailable(id))
			_, allowed := PublishedModelKind(id)
			assert.False(t, allowed)
		})
	}
	setPublishedModelOption(valid)
	assert.True(t, PubliclyAvailable(id))
	kind, published := PublishedModelKind(id)
	assert.True(t, published)
	assert.Equal(t, "image", kind)
	model, ok = Lookup(id)
	require.True(t, ok)
	assert.False(t, model.ActivationReady, "publication does not invent paid qualification")
	assert.Equal(t, 0, ImageEditClientParameters(id)["x-reference-limits"].(map[string]any)["images"])
	assert.NotContains(t, ImageEditModels(), id)
	setPublishedModelOption(publishedModelTestDocument(t, id, "image", func(d map[string]any) {
		d["routes"].([]any)[0].(map[string]any)["upstream_model"] = id
	}))
	assert.True(t, PubliclyAvailable(id), "normal public-ID adapter mapping remains valid")
	setPublishedModelOption("")
	assert.False(t, PubliclyAvailable(id), "a removed publication invalidates the cached availability")
}

func TestPublishedCodeBloomTextKeepsUnverifiedCapabilities(t *testing.T) {
	preservePublishedModelOption(t)
	for _, id := range []string{"ys-kimi-k2.7-code", "ys-mimo-v2.5"} {
		setPublishedModelOption(publishedModelTestDocument(t, id, "text", nil))
		require.True(t, PubliclyAvailable(id))
		if candidate, exists := Lookup(id); exists {
			assert.False(t, candidate.ActivationReady)
		}
		parameters := ClientParameters(id)
		require.NotNil(t, parameters)
		capabilities := parameters["x-text-capabilities"].(map[string]any)
		assert.Equal(t, "available", capabilities["operational_status"])
		for _, feature := range []string{"tools", "vision", "reasoning"} {
			assert.Equal(t, false, capabilities[feature])
			assert.Equal(t, "unverified", capabilities["verification"].(map[string]string)[feature])
		}
		assert.Equal(t, []string{"text"}, capabilities["input_modalities"])
		assert.Equal(t, strings.Repeat("a", 64), capabilities["revision"])
		assert.Equal(t, "2026-12-17T00:00:00Z", capabilities["checked_at"])
		assert.Equal(t, false, capabilities["tools_config"].(map[string]any)["roundtrip_verified"])
		assert.Equal(t, []string{}, capabilities["vision_config"].(map[string]any)["verified_transports"])
		assert.Equal(t, "unverified", capabilities["vision_config"].(map[string]any)["billing"])
		assert.NotContains(t, capabilities, "max_input_tokens", "the service supplies the effective gateway limit, not an invented vendor maximum")
	}
	_, lookup := Lookup("ys-mimo-v2.5")
	assert.False(t, lookup, "a declaration must not manufacture a historical qualification record")
	setPublishedModelOption("")
	assert.Nil(t, ClientParameters("ys-mimo-v2.5"))
	assert.False(t, PubliclyAvailable("ys-mimo-v2.5"))
	qualified, ok := Lookup("ys-kimi-k2.7")
	require.True(t, ok)
	require.True(t, qualified.ActivationReady)
	assert.True(t, PubliclyAvailable(qualified.ID), "existing qualifications remain intact")
	setPublishedModelOption(publishedModelTestDocument(t, "codebloom-retired", "text", nil))
	assert.False(t, PubliclyAvailable("codebloom-retired"))
	assert.True(t, PubliclyAvailable("ys-unrelated"))
	_, published := PublishedModelKind("ys-unrelated")
	assert.False(t, published)
}

func TestPublishedCodeBloomMetadataCacheChangesWithPublication(t *testing.T) {
	preservePublishedModelOption(t)
	const id = "ys-mimo-v2.5"
	raw := publishedModelTestDocument(t, id, "text", nil)
	setPublishedModelOption(raw)
	before := ClientParameters(id)["x-text-capabilities"].(map[string]any)
	updated := strings.ReplaceAll(raw, strings.Repeat("a", 64), strings.Repeat("b", 64))
	updated = strings.ReplaceAll(updated, "1797465600", "1797552000")
	setPublishedModelOption(updated)
	after := ClientParameters(id)["x-text-capabilities"].(map[string]any)
	assert.Equal(t, strings.Repeat("b", 64), after["revision"])
	assert.Equal(t, "2026-12-18T00:00:00Z", after["checked_at"])
	assert.Equal(t, strings.Repeat("a", 64), before["revision"], "a prior caller's metadata remains immutable")
}

func TestPublishedCodeBloomAvailabilityConcurrentUpdates(t *testing.T) {
	preservePublishedModelOption(t)
	const id = "ys-mimo-v2.5"
	valid := publishedModelTestDocument(t, id, "text", nil)
	setPublishedModelOption(valid)
	var workers sync.WaitGroup
	workers.Go(func() {
		for range 100 {
			setPublishedModelOption("")
			setPublishedModelOption(valid)
		}
	})
	for range 4 {
		workers.Go(func() {
			for range 100 {
				kind, allowed := PublishedModelKind(id)
				if allowed && kind != "text" {
					t.Errorf("unexpected cached kind %q", kind)
				}
				PubliclyAvailable(id)
				ClientParameters(id)
			}
		})
	}
	workers.Wait()
	setPublishedModelOption(valid)
	assert.True(t, PubliclyAvailable(id))
	setPublishedModelOption("invalid")
	assert.False(t, PubliclyAvailable(id))
}
