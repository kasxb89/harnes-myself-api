package ycapi

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRefreshedContractKeepsExistingModelsWithoutInventingNewTransports(t *testing.T) {
	for _, tc := range []struct {
		model   string
		pending []string
	}{
		{"ycapi-kling-v4", []string{"elements"}},
		{"ycapi-wan-3-0", []string{"reference_documents", "reference_link"}},
	} {
		t.Run(tc.model, func(t *testing.T) {
			contract, ok := LookupMediaContract(tc.model)
			require.True(t, ok)
			fields, err := AssetFields(contract)
			require.NoError(t, err)
			roles := map[string]bool{}
			for _, f := range fields {
				roles[f.Name] = true
			}
			require.True(t, roles["images"])
			require.True(t, roles["videos"])
			require.True(t, roles["audios"])
			schema, ok := MediaContractSchema(tc.model)
			require.True(t, ok)
			properties := schema["properties"].(map[string]any)
			for _, name := range tc.pending {
				require.NotContains(t, properties, name, "an unintegrated material is not an ordinary string control")
				require.NotEmpty(t, MediaTransportUnsupportedFields(contract)[name])
				input := map[string]any{"prompt": "A stable single shot", "duration": "30", name: []any{}}
				before, err := json.Marshal(input)
				require.NoError(t, err)
				_, err = ValidateMediaContractParams(tc.model, input, nil)
				require.ErrorContains(t, err, name)
				after, err := json.Marshal(input)
				require.NoError(t, err)
				require.Equal(t, before, after, "do not discard a reference to make submission pass")
			}
		})
	}
}

func TestRefreshedAudioContractsPreserveExplicitThirtySeconds(t *testing.T) {
	params := map[string]any{"mode": "reference", "quality": "标准", "duration": "30", "resolution": "720p", "aspect_ratio": "16:9", "count": float64(1), "prompt": "One continuous performance, no text", "images": []any{"portrait"}, "audios": []any{"song"}}
	assets := map[string]MediaAssetMetadata{
		"portrait": {Kind: "image", Bytes: 1024, Width: 800, Height: 800, MIMEType: "image/png", Format: "png"},
		"song":     {Kind: "audio", Bytes: 1024, DurationSeconds: 30, MIMEType: "audio/mpeg", Format: "mp3"},
	}
	normalized, err := ValidateMediaContractParams("ycapi-seedance-2-5", params, assets)
	require.NoError(t, err)
	require.Equal(t, "30", normalized["duration"])
	require.Equal(t, []string{"song"}, normalized["audios"])
	require.Equal(t, "30", params["duration"])
	for _, model := range []string{"ycapi-seedance-2-5-special", "ycapi-seedance-2-5-promo", "ycapi-minimax-h3-lipsync"} {
		input := map[string]any{"prompt": "One performance", "images": []any{"portrait"}, "audios": []any{"song"}}
		_, err := ValidateMediaContractParams(model, input, assets)
		require.Error(t, err, "a model with a 15-second audio ceiling must not cut a 30-second song")
		require.Equal(t, []any{"song"}, input["audios"])
	}
}

func TestRefreshedContractUnavailableDoesNotEraseOriginalIdentity(t *testing.T) {
	contract, ok := LookupMediaContract("ycapi-magi-2-special")
	require.True(t, ok)
	require.False(t, contract.Available)
	_, err := ValidateMediaContractParams(contract.ID, map[string]any{"prompt": "A shot", "duration": "30"}, nil)
	require.ErrorContains(t, err, "available supplier contract")
	for _, id := range []string{contract.ID, contract.NativeID, contract.UpstreamPublicID} {
		retained, exists := LookupMediaContract(id)
		require.True(t, exists, "unavailability is not identity deletion")
		require.Equal(t, contract.ID, retained.ID)
	}
}

func TestRefreshedAudioModesRejectOnlyTheUnsupportedCombination(t *testing.T) {
	contract, ok := LookupMediaContract("ycapi-wan-3-0-special")
	require.True(t, ok)
	conditions := MediaContractMaterialConditions(contract)
	for _, role := range []string{"audios", "videos"} {
		counts := map[string]int{role: 1}
		err := validateMediaMaterialConditions(conditions, map[string]any{"resolution": "480p", "mode": "reference"}, counts)
		require.Error(t, err)
		require.NoError(t, validateMediaMaterialConditions(conditions, map[string]any{"resolution": "720p", "mode": "reference"}, counts))
		require.Equal(t, 1, counts[role])
	}
	require.NoError(t, validateMediaMaterialConditions(conditions, map[string]any{"resolution": "480p"}, map[string]int{"images": 1}))
	for _, model := range []string{"seedance-2-5", "seedance-2-5-promo"} {
		contract, ok := LookupMediaContract(model)
		require.True(t, ok)
		require.Error(t, ValidateMediaParameterConditions(contract, map[string]any{"quality": "flash", "draft": true}))
		require.NoError(t, ValidateMediaParameterConditions(contract, map[string]any{"quality": "flash", "draft": false}))
		require.NoError(t, ValidateMediaParameterConditions(contract, map[string]any{"quality": "标准", "draft": true}))
	}
}

func TestRefreshedPromptLimitsRetainUnicodeAndByteUnits(t *testing.T) {
	contract, ok := LookupMediaContract("ycapi-kling-v4")
	require.True(t, ok)
	schema, ok := MediaContractSchema(contract.ID)
	require.True(t, ok)
	require.Equal(t, contract.MaxPromptChars, schema["x-ycapi-prompt-limits"].(map[string]any)["max_unicode_characters"])
	// A supplementary Unicode character is one supplier character, even
	// though an older JavaScript value.length would count two code units.
	contract.MaxPromptChars = 1
	require.NoError(t, validateMediaPrompt(contract, map[string]any{"prompt": "🎵"}))
	contract.MaxPromptBytes = 3
	require.Error(t, validateMediaPrompt(contract, map[string]any{"prompt": "🎵"}))
}

func TestRefreshedDisabledTextModeDoesNotAdvertiseTextIntent(t *testing.T) {
	contract, ok := LookupMediaContract("ycapi-veo-3-1-manju-special")
	require.True(t, ok)
	require.NotContains(t, MediaContractIntents(contract), "text")
	require.Contains(t, MediaContractIntents(contract), "frames")
	schema, ok := MediaContractSchema(contract.ID)
	require.True(t, ok)
	require.NotContains(t, schema["properties"].(map[string]any)["mode"].(map[string]any)["enum"], "text-to-video")
}
