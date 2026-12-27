package ycapi

import (
	"fmt"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Released parameter regressions continue to exercise their exact registered
// contracts. New-source behavior is covered by the eight-video matrix below.
func lookupReleased63OrUnchangedMediaContract(id string) (MediaContract, bool) {
	var released mediaContractSnapshot
	if common.Unmarshal(previous63MediaContractData, &released) != nil {
		return MediaContract{}, false
	}
	for _, contract := range released.Models {
		if id == contract.ID || id == contract.NativeID || id == contract.UpstreamPublicID {
			return ResolveMediaContract(contract.ID, MediaContractSHA256(contract))
		}
	}
	return LookupMediaContract(id)
}

func mediaConstraintParameter(t *testing.T, source string) MediaParameter {
	t.Helper()
	var field MediaParameter
	require.NoError(t, common.Unmarshal([]byte(source), &field))
	return field
}

func TestMediaContractOptionImageConstraintsUseExistingMaterialPolicy(t *testing.T) {
	contract := MediaContract{NativeID: "synthetic-option-contract", Available: true, Kind: "video", Parameters: map[string]MediaParameter{
		"mode":     mediaConstraintParameter(t, `{"type":"enum","enum":["text-to-video","reference"],"default":"text-to-video"}`),
		"images":   mediaConstraintParameter(t, `{"type":"upload","max_items":7}`),
		"duration": mediaConstraintParameter(t, `{"type":"enum","enum":["10","12"],"default":"12","options":[{"value":"12","images_when":{"reference":{"min":1,"max":1}}}]}`),
	}}
	conditions := MediaContractMaterialConditions(contract)
	require.NotNil(t, conditions)
	assert.Equal(t, 1, conditions.SchemaVersion, "released clients already understand this policy vocabulary")
	require.Len(t, conditions.Rules, 1)
	assert.Equal(t, map[string][]any{"duration": {"12"}, "mode": {"reference"}}, conditions.Rules[0].When)
	assert.Equal(t, []int{0, 2, 3, 4, 5, 6, 7}, conditions.Rules[0].DisallowedCounts)
	for _, example := range []struct {
		name, mode, duration string
		images               int
		rejected             bool
	}{
		{"matching one image", "reference", "12", 1, false},
		{"matching excess images", "reference", "12", 2, true},
		{"matching missing image", "reference", "12", 0, true},
		{"another option retains images", "reference", "10", 2, false},
		{"another mode retains images", "text-to-video", "12", 2, false},
	} {
		t.Run(example.name, func(t *testing.T) {
			params := map[string]any{"mode": example.mode, "duration": example.duration}
			before, err := common.Marshal(params)
			require.NoError(t, err)
			counts := map[string]int{"images": example.images}
			err = validateMediaRelationships(contract, params, counts, nil, false)
			if example.rejected {
				require.ErrorContains(t, err, "selected option and mode")
			} else {
				require.NoError(t, err)
			}
			after, marshalErr := common.Marshal(params)
			require.NoError(t, marshalErr)
			assert.Equal(t, string(before), string(after))
			assert.Equal(t, example.images, counts["images"], "image constraints never truncate input")
		})
	}
	encoded, err := common.Marshal(contract.Parameters["duration"])
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"images_when"`, "the original native constraint remains lossless")
}

func TestMediaContractOptionImageConstraintsRejectUnknownBounds(t *testing.T) {
	for _, bounds := range []string{`{}`, `{"max":-1}`, `{"max":1.5}`, `{"min":2,"max":1}`, `{"maximum":1}`} {
		t.Run(bounds, func(t *testing.T) {
			contract := MediaContract{NativeID: "synthetic-option-contract", Parameters: map[string]MediaParameter{
				"mode":       mediaConstraintParameter(t, `{"type":"enum","enum":["reference"]}`),
				"images":     mediaConstraintParameter(t, `{"type":"upload","max_items":7}`),
				"resolution": mediaConstraintParameter(t, `{"type":"enum","enum":["1080p"],"options":[{"value":"1080p","images_when":{"reference":`+bounds+`}}]}`),
			}}
			conditions := MediaContractMaterialConditions(contract)
			require.NotNil(t, conditions)
			assert.NotEqual(t, 1, conditions.SchemaVersion)
			err := validateMediaRelationships(contract, map[string]any{"mode": "reference", "resolution": "1080p"}, map[string]int{"images": 1}, nil, false)
			require.ErrorContains(t, err, "material condition version")
		})
	}
}

func TestMediaContractFreshOptionImageBoundsReachMaterialValidation(t *testing.T) {
	for _, example := range []struct {
		model, field, value string
		maximum             int
	}{
		{"grok-imagine-video", "duration", "12", 1},
	} {
		t.Run(example.model, func(t *testing.T) {
			contract, ok := LookupMediaContract(example.model)
			require.True(t, ok)
			conditions := MediaContractMaterialConditions(contract)
			require.NotNil(t, conditions)
			params := map[string]any{"mode": "reference", example.field: example.value}
			require.NoError(t, validateMediaMaterialConditions(conditions, params, map[string]int{"images": example.maximum}))
			require.ErrorContains(t, validateMediaMaterialConditions(conditions, params, map[string]int{"images": example.maximum + 1}), "selected option and mode")
		})
	}
}

func TestMediaContractThreeVideoRefreshRetainsExact1218Bindings(t *testing.T) {
	var previous mediaContractSnapshot
	require.NoError(t, common.Unmarshal(previous1218MediaContractData, &previous))
	require.Len(t, previous.Models, 3)
	old := map[string]MediaContract{}
	for _, contract := range previous.Models {
		resolved, ok := ResolveMediaContract(contract.ID, MediaContractSHA256(contract))
		require.True(t, ok, contract.ID)
		assert.False(t, resolved.previousRules, "1218 bindings retain their own refreshed interpretation")
		current, found := lookupReleased63OrUnchangedMediaContract(contract.ID)
		require.True(t, found)
		if contract.NativeID == "grok-imagine-video" {
			assert.Equal(t, MediaContractSHA256(contract), MediaContractSHA256(current), "the supplier restored the exact 1218 extension declaration; b7 remains a separate disabled revision")
		} else {
			assert.NotEqual(t, MediaContractSHA256(contract), MediaContractSHA256(current))
		}
		old[contract.NativeID] = resolved
	}
	images := []string{"asset:image1", "asset:image2", "asset:image3", "asset:image4", "asset:image5", "asset:image6", "asset:image7", "asset:image8"}
	assets := map[string]MediaAssetMetadata{}
	for _, image := range images {
		assets[image] = MediaAssetMetadata{Kind: "image", Bytes: 1024, Width: 1024, Height: 1024, MIMEType: "image/png", Format: "png"}
	}
	assets["asset:video"] = MediaAssetMetadata{Kind: "video", Bytes: 1024, Width: 1920, Height: 1080, DurationSeconds: 6, MIMEType: "video/mp4", Format: "mp4"}
	for _, tc := range []struct {
		name, model, revision string
		params                map[string]any
		intent                MediaRuntimeIntent
		rejection             string
		duration              string
	}{
		{"current Grok extension restored by supplier", "grok-imagine-video", "current", map[string]any{"prompt": "Continue", "mode": "extend", "duration": "10", "videos": []string{"asset:video"}}, MediaIntentTransform, "", "10"},
		{"1218 Grok extension retains original role", "grok-imagine-video", "1218", map[string]any{"prompt": "Continue", "mode": "extend", "duration": "10", "videos": []string{"asset:video"}}, MediaIntentTransform, "", "10"},
		{"current Grok text remains available", "grok-imagine-video", "current", map[string]any{"prompt": "A shot", "mode": "text-to-video", "duration": "6"}, MediaIntentText, "", "6"},
		{"current Veo first last 4s 1080p", "veo-4-omni", "current", map[string]any{"prompt": "Transition", "mode": "first-last", "duration": "4", "resolution": "1080p", "images": images[:2]}, MediaIntentFrames, "", "4"},
		{"current Veo first last 6s 1080p", "veo-4-omni", "current", map[string]any{"prompt": "Transition", "mode": "first-last", "duration": "6", "resolution": "1080p", "images": images[:2]}, MediaIntentFrames, "", "6"},
		{"current Veo first last 8s 1080p", "veo-4-omni", "current", map[string]any{"prompt": "Transition", "mode": "first-last", "duration": "8", "resolution": "1080p", "images": images[:2]}, MediaIntentFrames, "", "8"},
		{"1218 Veo first last 4s stays unavailable", "veo-4-omni", "1218", map[string]any{"prompt": "Transition", "mode": "first-last", "duration": "4", "images": images[:2]}, MediaIntentFrames, "choice is unavailable", ""},
		{"1218 Veo first last 1080p stays unavailable", "veo-4-omni", "1218", map[string]any{"prompt": "Transition", "mode": "first-last", "duration": "10", "resolution": "1080p", "images": images[:2]}, MediaIntentFrames, "choice is unavailable", ""},
		{"current Veo 3s first last stays unavailable", "veo-4-omni", "current", map[string]any{"prompt": "Transition", "mode": "first-last", "duration": "3", "images": images[:2]}, MediaIntentFrames, "choice is unavailable", ""},
		{"current Veo portrait 1080p stays unavailable", "veo-4-omni", "current", map[string]any{"prompt": "Transition", "mode": "first-last", "duration": "4", "resolution": "1080p", "aspect_ratio": "9:16", "images": images[:2]}, MediaIntentFrames, "choice is unavailable", ""},
		{"current Veo accepts seven 1080p references", "veo-4-omni", "current", map[string]any{"prompt": "References", "mode": "reference", "duration": "8", "resolution": "1080p", "images": images[:7]}, MediaIntentReference, "", "8"},
		{"1218 Veo keeps five reference bound", "veo-4-omni", "1218", map[string]any{"prompt": "References", "mode": "reference", "duration": "8", "resolution": "1080p", "images": images[:6]}, MediaIntentReference, "selected option and mode", ""},
		{"current Veo still rejects eight references", "veo-4-omni", "current", map[string]any{"prompt": "References", "mode": "reference", "duration": "8", "resolution": "1080p", "images": images}, MediaIntentReference, "too many source assets", ""},
		{"current ecom conflicting default rejected", "seedance-2-0-ecom-special", "current", map[string]any{"prompt": "Product", "mode": "reference", "images": images[:2]}, MediaIntentReference, "choice is unavailable for this quality", ""},
		{"current ecom explicit conflicting 5s rejected", "seedance-2-0-ecom-special", "current", map[string]any{"prompt": "Product", "mode": "reference", "duration": "5", "images": images[:2]}, MediaIntentReference, "choice is unavailable for this quality", ""},
		{"current ecom explicit 15s retained", "seedance-2-0-ecom-special", "current", map[string]any{"prompt": "Product", "mode": "reference", "duration": "15", "images": images[:2]}, MediaIntentReference, "", "15"},
		{"current ecom standard permits explicit 5s", "seedance-2-0-ecom-special", "current", map[string]any{"prompt": "Product", "mode": "reference", "quality": "标准", "duration": "5", "images": images[:2]}, MediaIntentReference, "", "5"},
		{"1218 ecom retains original 15s default", "seedance-2-0-ecom-special", "1218", map[string]any{"prompt": "Product", "mode": "reference", "images": images[:2]}, MediaIntentReference, "", "15"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contract := old[tc.model]
			if tc.revision == "current" {
				var found bool
				contract, found = lookupReleased63OrUnchangedMediaContract(tc.model)
				require.True(t, found)
			}
			before, err := common.Marshal(tc.params)
			require.NoError(t, err)
			normalized, err := ValidateMediaContractParamsFor(contract, tc.params, assets)
			if tc.rejection != "" {
				require.ErrorContains(t, err, tc.rejection)
				assert.Nil(t, normalized)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.duration, normalized["duration"])
				wire, err := BuildMediaRuntimeRequestFor(contract, normalized, "synthetic-lane", "synthetic-original-operation", tc.intent)
				require.NoError(t, err)
				assert.Equal(t, tc.duration, wire.Params["duration"])
				for _, name := range []string{"images", "videos"} {
					if refs, present := tc.params[name]; present {
						assert.Equal(t, refs, normalized[name], "original materials are never truncated")
					}
				}
			}
			after, marshalErr := common.Marshal(tc.params)
			require.NoError(t, marshalErr)
			assert.Equal(t, string(before), string(after), "validation never rewrites caller selections")
		})
	}
	current, found := lookupReleased63OrUnchangedMediaContract("seedance-2-0-ecom-special")
	require.True(t, found)
	assert.Equal(t, "5", current.Parameters["duration"].Default, "supplier evidence remains exact")
	assert.Equal(t, "满血9图", current.Parameters["quality"].Default)
	schema, ok := MediaContractSchemaFor(current)
	require.True(t, ok)
	assert.NotContains(t, schema["properties"].(map[string]any)["duration"].(map[string]any), "default")
	assert.Contains(t, schema["required"], "duration", "released clients can request an explicit valid selection")
	oldSchema, ok := MediaContractSchemaFor(old["seedance-2-0-ecom-special"])
	require.True(t, ok)
	assert.Equal(t, "15", oldSchema["properties"].(map[string]any)["duration"].(map[string]any)["default"])
	assert.NotContains(t, oldSchema["required"], "duration")
	factoryContracts, err := PreviousMediaContracts()
	require.NoError(t, err)
	for _, historical := range factoryContracts {
		if historical.ID != current.ID {
			continue
		}
		historicalSchema, available := MediaContractSchemaFor(historical)
		require.True(t, available)
		assert.Equal(t, "5", historicalSchema["properties"].(map[string]any)["duration"].(map[string]any)["default"], "the df73 projection keeps its historical interpretation")
		assert.NotContains(t, historicalSchema["required"], "duration")
	}
	unavailable, found := lookupReleased63OrUnchangedMediaContract("magi-2-special")
	require.True(t, found)
	unavailableSchema, projected := MediaContractSchemaFor(unavailable)
	require.True(t, projected)
	for _, name := range []string{"aspect_ratio", "duration", "mode", "resolution"} {
		assert.NotContains(t, unavailableSchema["required"], name, "an unavailable default does not create a new requirement")
	}
	current, found = lookupReleased63OrUnchangedMediaContract("grok-imagine-video")
	require.True(t, found)
	schema, ok = MediaContractSchemaFor(current)
	require.True(t, ok)
	assert.Contains(t, schema["properties"].(map[string]any)["mode"].(map[string]any)["enum"], "extend")
	assert.Contains(t, MediaContractIntents(old["grok-imagine-video"]), "transform")
	assert.Contains(t, MediaContractIntents(current), "transform")
}

func TestMediaContractSixRefreshRetainsExactB7BindingsAndSelections(t *testing.T) {
	var previous mediaContractSnapshot
	require.NoError(t, common.Unmarshal(previousB7MediaContractData, &previous))
	require.Len(t, previous.Models, 6)
	old := map[string]MediaContract{}
	for _, contract := range previous.Models {
		resolved, ok := ResolveMediaContract(contract.ID, MediaContractSHA256(contract))
		require.True(t, ok, contract.ID)
		assert.False(t, resolved.previousRules)
		assert.Equal(t, contract, resolved)
		current, found := lookupReleased63OrUnchangedMediaContract(contract.ID)
		require.True(t, found)
		assert.NotEqual(t, MediaContractSHA256(contract), MediaContractSHA256(current))
		_, wrongModel := ResolveMediaContract("ycapi-veo-4-omni", MediaContractSHA256(contract))
		assert.False(t, wrongModel, "historical digests are never a cross-model fallback")
		old[contract.NativeID] = resolved
	}
	for _, tc := range []struct {
		model, mode, before, after string
	}{
		{"gpt-image-2.6-sunburst", "text-to-image", "1K", "4K"},
		{"gpt-image-2.6-flare", "text-to-image", "1K", "4K"},
		{"seedance-2-0-special", "text-to-video", "720p", "480p"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			current, ok := lookupReleased63OrUnchangedMediaContract(tc.model)
			require.True(t, ok)
			input := map[string]any{"prompt": "Synthetic selection preservation", "mode": tc.mode}
			normalized, err := ValidateMediaContractParamsFor(current, input, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.after, normalized["resolution"])
			assert.NotContains(t, input, "resolution", "defaults never mutate the caller's draft")
			prior, err := ValidateMediaContractParamsFor(old[tc.model], input, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.before, prior["resolution"])
			input["resolution"] = tc.before
			normalized, err = ValidateMediaContractParamsFor(current, input, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.before, normalized["resolution"], "an explicit old valid choice is not upgraded")
			assert.Equal(t, tc.before, input["resolution"])
		})
	}
	video := map[string]MediaAssetMetadata{"asset:video": {Kind: "video", Bytes: 1024, Width: 1920, Height: 1080, DurationSeconds: 6, MIMEType: "video/mp4", Format: "mp4"}}
	_, err := ValidateMediaContractParamsFor(old["grok-imagine-video"], map[string]any{"prompt": "Continue", "mode": "extend", "duration": "10", "videos": []string{"asset:video"}}, video)
	require.ErrorContains(t, err, "choice is unavailable", "b7 retains its exact disabled extension declaration")
	current, ok := lookupReleased63OrUnchangedMediaContract("grok-imagine-video")
	require.True(t, ok)
	require.ErrorContains(t, ValidateMediaParameterConditions(current, map[string]any{"mode": "text-to-video", "resolution": "480p", "aspect_ratio": "16:9", "count": float64(1), "duration": "30"}), "delivery specification is unavailable")
}

func TestMediaContractReleased63MuseRulesKeepMaterialsAndHistoricalSourceRole(t *testing.T) {
	current, ok := lookupReleased63OrUnchangedMediaContract("muse-video")
	require.True(t, ok)
	var previous mediaContractSnapshot
	require.NoError(t, common.Unmarshal(previousB7MediaContractData, &previous))
	var old MediaContract
	for _, contract := range previous.Models {
		if contract.ID == current.ID {
			var found bool
			old, found = ResolveMediaContract(contract.ID, MediaContractSHA256(contract))
			require.True(t, found)
		}
	}
	require.NotEmpty(t, old.ID)
	assert.NotContains(t, current.Parameters, "videos", "no upload field is invented to repair contradictory supplier metadata")
	assert.Contains(t, old.Parameters, "videos")
	conditions := MediaContractParameterConditions(current)
	require.NotNil(t, conditions)
	require.Len(t, conditions.Rules, 1)
	assert.Equal(t, []any{"extend"}, conditions.Rules[0].DisallowedValues)
	require.ErrorContains(t, ValidateMediaParameterConditions(current, map[string]any{"mode": "extend"}), "source video field")
	require.NoError(t, ValidateMediaParameterConditions(current, map[string]any{"mode": "reference"}))
	assert.Nil(t, MediaContractParameterConditions(old), "the exact b7 source role keeps its original interpretation")
	images := []string{"asset:image1", "asset:image2", "asset:image3", "asset:image4", "asset:image5", "asset:image6", "asset:image7", "asset:image8", "asset:image9"}
	assets := map[string]MediaAssetMetadata{}
	for _, image := range images {
		assets[image] = MediaAssetMetadata{Kind: "image", Bytes: 1024, Width: 1024, Height: 1024, MIMEType: "image/png", Format: "png"}
	}
	assets["asset:video"] = MediaAssetMetadata{Kind: "video", Bytes: 1024, Width: 1920, Height: 1080, DurationSeconds: 6, MIMEType: "video/mp4", Format: "mp4"}
	for _, tc := range []struct {
		name, mode, duration, style string
		count                       int
		rejected                    bool
	}{
		{"reference old 1s explicitly rejected", "reference", "1", "none", 1, true},
		{"reference 5s four images", "reference", "5", "none", 4, false},
		{"reference 5s fifth image rejected", "reference", "5", "none", 5, true},
		{"reference 10s nine images", "reference", "10", "none", 9, false},
		{"reference 20s eight images", "reference", "20", "none", 8, false},
		{"reference 20s ninth image rejected", "reference", "20", "none", 9, true},
		{"reference selected 30s retained", "reference", "30", "none", 8, false},
		{"reference 60s ninth image rejected", "reference", "60", "none", 9, true},
		{"text 1s rejected", "text-to-video", "1", "none", 0, true},
		{"text 5s retained", "text-to-video", "5", "none", 0, false},
		{"first frame 1s style retained", "first-frame", "1", "cinematic_realistic", 1, false},
		{"reference restricted style rejected", "reference", "30", "cinematic_realistic", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := map[string]any{"prompt": "Synthetic constraints", "mode": tc.mode, "duration": tc.duration, "style_preset": tc.style, "aspect_ratio": "3:2", "count": float64(1)}
			if tc.count > 0 {
				input["images"] = images[:tc.count]
			}
			before, err := common.Marshal(input)
			require.NoError(t, err)
			normalized, err := ValidateMediaContractParamsFor(current, input, assets)
			if tc.rejected {
				require.Error(t, err)
				assert.Nil(t, normalized)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.duration, normalized["duration"])
				assert.Equal(t, "3:2", normalized["aspect_ratio"])
				if tc.count > 0 {
					assert.Equal(t, images[:tc.count], normalized["images"])
				}
			}
			after, err := common.Marshal(input)
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after))
		})
	}
	_, err := ValidateMediaContractParamsFor(current, map[string]any{"prompt": "Choose duration", "mode": "reference", "images": images[:1]}, assets)
	require.ErrorContains(t, err, "choice is unavailable", "the invalid raw 1s default is not silently replaced")
	assert.Equal(t, "1", current.Parameters["duration"].Default)
	schema, projected := MediaContractSchemaFor(current)
	require.True(t, projected)
	assert.NotContains(t, schema["properties"].(map[string]any)["duration"].(map[string]any), "default")
	_, err = ValidateMediaContractParamsFor(current, map[string]any{"prompt": "Continue", "mode": "extend"}, nil)
	require.ErrorContains(t, err, "source video field")
	_, err = ValidateMediaContractParamsFor(current, map[string]any{"prompt": "Continue", "mode": "extend", "videos": []string{"asset:video"}}, assets)
	require.ErrorContains(t, err, "not declared", "a saved source video cannot be silently discarded")
	normalized, err := ValidateMediaContractParamsFor(old, map[string]any{"prompt": "Continue", "mode": "extend", "videos": []string{"asset:video"}}, assets)
	require.NoError(t, err)
	assert.Equal(t, []string{"asset:video"}, normalized["videos"])
}

func TestMediaContractMissingSourceModePolicyIsGenericAndPreservesOtherRules(t *testing.T) {
	contract := MediaContract{NativeID: "synthetic-missing-role", Parameters: map[string]MediaParameter{
		"mode": mediaConstraintParameter(t, `{"type":"enum","enum":["text-to-video","extend"],"options":[{"value":"extend","ref_min_videos":1}]}`),
	}}
	require.ErrorContains(t, ValidateMediaParameterConditions(contract, map[string]any{"mode": "extend"}), "source video field")
	require.NoError(t, ValidateMediaParameterConditions(contract, map[string]any{"mode": "text-to-video"}))
	contract.NativeID = "grok-imagine-video"
	require.Len(t, MediaContractParameterConditions(contract).Rules, 2, "a missing source-role rule cannot replace an existing delivery hold")
	require.ErrorContains(t, ValidateMediaParameterConditions(contract, map[string]any{"mode": "text-to-video", "resolution": "480p", "aspect_ratio": "16:9", "count": float64(1), "duration": "30"}), "delivery specification is unavailable")
	contract.Parameters["videos"] = mediaConstraintParameter(t, `{"type":"upload","max_items":1}`)
	require.Len(t, MediaContractParameterConditions(contract).Rules, 1)
	require.NoError(t, ValidateMediaParameterConditions(contract, map[string]any{"mode": "extend"}), "a real declared upload role stays available")
}

func TestMediaContractOmniFreshVideoBoundDoesNotTruncateOrExpandOtherModes(t *testing.T) {
	current, ok := LookupMediaContract("omni-flash-1-2")
	require.True(t, ok)
	var previous mediaContractSnapshot
	require.NoError(t, common.Unmarshal(previousB7MediaContractData, &previous))
	var old MediaContract
	for _, contract := range previous.Models {
		if contract.ID == current.ID {
			old, ok = ResolveMediaContract(contract.ID, MediaContractSHA256(contract))
			require.True(t, ok)
		}
	}
	videos := []string{"asset:v1", "asset:v2", "asset:v3", "asset:v4"}
	assets := map[string]MediaAssetMetadata{}
	for _, video := range videos {
		assets[video] = MediaAssetMetadata{Kind: "video", Bytes: 1024, Width: 1920, Height: 1080, DurationSeconds: 3, MIMEType: "video/mp4", Format: "mp4"}
	}
	input := map[string]any{"prompt": "Synthetic reference", "mode": "reference", "duration": "15", "resolution": "720p", "videos": videos[:3]}
	normalized, err := ValidateMediaContractParamsFor(current, input, assets)
	require.NoError(t, err)
	assert.Equal(t, videos[:3], normalized["videos"])
	assert.Equal(t, "15", normalized["duration"])
	_, err = ValidateMediaContractParamsFor(old, input, assets)
	require.ErrorContains(t, err, "too many source assets")
	input["videos"] = videos
	_, err = ValidateMediaContractParamsFor(current, input, assets)
	require.ErrorContains(t, err, "too many source assets")
	input["videos"], input["mode"] = videos[:2], "edit"
	delete(input, "duration")
	_, err = ValidateMediaContractParamsFor(current, input, assets)
	require.ErrorContains(t, err, "too many source assets", "edit remains limited to one video")
}

// This source-level export is intentionally not a controller catalog. The
// controller/Host consumer must retain its actual response envelope separately.
func TestMediaContractSixAudioParameterInteropExport(t *testing.T) {
	ids := []string{"ycapi-gpt-image-2.6-sunburst", "ycapi-gpt-image-2.6-flare", "ycapi-seedance-2-0-special", "ycapi-muse-video", "ycapi-grok-imagine-video", "ycapi-omni-flash-1-2", "ycapi-seedance-2-5", "ycapi-kling-avatar", "ycapi-kling-lip-sync"}
	contracts, err := MediaContracts()
	require.NoError(t, err)
	require.Len(t, contracts, 75)
	available := 0
	for _, contract := range contracts {
		if contract.Available {
			available++
		}
	}
	assert.Equal(t, 74, available, "Magi-special remains unavailable")
	rows := []map[string]any{}
	for _, id := range ids {
		contract, found := lookupReleased63OrUnchangedMediaContract(id)
		require.True(t, found)
		schema, projected := MediaContractSchemaFor(contract)
		require.True(t, projected)
		fields, err := AssetFields(contract)
		require.NoError(t, err)
		rows = append(rows, map[string]any{"id": id, "contract": contract, "contract_sha256": MediaContractSHA256(contract), "parameters_schema": schema,
			"asset_fields": fields, "intents": MediaContractIntents(contract), "material_conditions": MediaContractMaterialConditions(contract), "parameter_conditions": MediaContractParameterConditions(contract)})
	}
	images := []string{"https://assets.invalid/original-1.png", "https://assets.invalid/original-2.png"}
	videos := []string{"https://assets.invalid/original-1.mp4", "https://assets.invalid/original-2.mp4", "https://assets.invalid/original-3.mp4"}
	audio, longVideo := "https://assets.invalid/original-30.wav", "https://assets.invalid/original-30.mp4"
	metadata := map[string]MediaAssetMetadata{}
	for _, ref := range images {
		metadata[ref] = MediaAssetMetadata{Kind: "image", Bytes: 1024, Width: 1024, Height: 1024, MIMEType: "image/png", Format: "png"}
	}
	for _, ref := range videos {
		metadata[ref] = MediaAssetMetadata{Kind: "video", Bytes: 1024, Width: 1280, Height: 720, FPS: 24, DurationSeconds: 3, MIMEType: "video/mp4", Format: "mp4"}
	}
	metadata[audio] = MediaAssetMetadata{Kind: "audio", Bytes: 1024, DurationSeconds: 30, MIMEType: "audio/wav", Format: "wav"}
	metadata[longVideo] = MediaAssetMetadata{Kind: "video", Bytes: 1024, Width: 1280, Height: 720, FPS: 24, DurationSeconds: 30, MIMEType: "video/mp4", Format: "mp4"}
	examples := []map[string]any{}
	for _, tc := range []struct {
		name, model string
		intent      MediaRuntimeIntent
		params      map[string]any
		rejection   string
	}{
		{"sunburst-selected1K-two-ordered-images", ids[0], MediaIntentReference, map[string]any{"prompt": "Synthetic original choices", "mode": "multi-reference", "resolution": "1K", "images": images}, ""},
		{"flare-selected1K-two-ordered-images", ids[1], MediaIntentReference, map[string]any{"prompt": "Synthetic original choices", "mode": "multi-reference", "resolution": "1K", "images": images}, ""},
		{"seedance-special-selected720p", ids[2], MediaIntentReference, map[string]any{"prompt": "Synthetic original choices", "mode": "reference", "resolution": "720p", "duration": "15", "images": images}, ""},
		{"muse-selected30-two-ordered-images", ids[3], MediaIntentReference, map[string]any{"prompt": "Synthetic original choices", "mode": "reference", "duration": "30", "aspect_ratio": "16:9", "count": float64(1), "images": images}, ""},
		{"grok-selected30-480p-two-ordered-images", ids[4], MediaIntentFrames, map[string]any{"prompt": "Synthetic original choices", "mode": "first-frame", "duration": "30", "resolution": "480p", "aspect_ratio": "16:9", "count": float64(1), "images": images}, ""},
		{"omni-three-ordered-videos", ids[5], MediaIntentReference, map[string]any{"prompt": "Synthetic original choices", "mode": "reference", "duration": "15", "resolution": "720p", "count": float64(1), "videos": videos}, ""},
		{"seedance-official-audio30", ids[6], MediaIntentReference, map[string]any{"prompt": "Synthetic original choices", "mode": "reference", "quality": "标准", "duration": "30", "resolution": "480p", "aspect_ratio": "16:9", "count": float64(1), "audios": []string{audio}}, ""},
		{"avatar-audio30", ids[7], MediaIntentTransform, map[string]any{"mode": "avatar", "quality": "std", "count": float64(1), "images": images[:1], "audios": []string{audio}}, ""},
		{"lip-sync-audio30-video30", ids[8], MediaIntentTransform, map[string]any{"mode": "lip-sync", "count": float64(1), "original_audio_volume": float64(0), "sound_volume": float64(1), "videos": []string{longVideo}, "audios": []string{audio}}, ""},
		{"muse-invalid-default-requires-explicit-correction", ids[3], MediaIntentReference, map[string]any{"prompt": "Synthetic invalid default", "mode": "reference", "images": images}, "choice is unavailable"},
		{"muse-undeclared-video-is-not-dropped", ids[3], MediaIntentTransform, map[string]any{"prompt": "Synthetic invalid role", "mode": "extend", "videos": videos[:1]}, "field is not declared"},
		{"seedance-special-old30-is-not-downgraded", ids[2], MediaIntentReference, map[string]any{"prompt": "Synthetic invalid selection", "mode": "reference", "duration": "30", "resolution": "720p", "images": images}, "duration"},
		{"unknown-parameter-is-not-silently-dropped", ids[0], MediaIntentText, map[string]any{"prompt": "Synthetic unknown control", "future_undeclared_control": "retain"}, "field is not declared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contract, found := lookupReleased63OrUnchangedMediaContract(tc.model)
			require.True(t, found)
			before, err := common.Marshal(tc.params)
			require.NoError(t, err)
			normalized, err := ValidateMediaContractParamsFor(contract, tc.params, metadata)
			row := map[string]any{"name": tc.name, "model": tc.model, "intent": tc.intent, "input": tc.params, "expected_rejection": tc.rejection}
			if tc.rejection != "" {
				require.ErrorContains(t, err, tc.rejection)
				assert.Nil(t, normalized)
				row["rejected"] = true
			} else {
				require.NoError(t, err)
				wire, err := BuildMediaRuntimeRequestFor(contract, normalized, "synthetic-no-network", "synthetic-no-task-submit", tc.intent)
				require.NoError(t, err)
				row["normalized"], row["native_request"] = normalized, wire
			}
			after, err := common.Marshal(tc.params)
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after), "neither invalid controls nor materials are rewritten")
			examples = append(examples, row)
		})
	}
	encoded, err := common.Marshal(map[string]any{"request_id": "91181573-d922-4413-bf98-ff915cdd0e8f", "synthetic": true,
		"layer": "actual Go contract/schema/normalization export; not a controller response or supplier generation", "source_binding_sha256": "44c185cc8ea4aea0bc5b001b6e061e566143e4fb40e0acc24f265b4dd8836454",
		"declared_models": len(contracts), "available_models": available, "target_ids": ids, "models": rows, "examples": examples, "asset_metadata": metadata,
		"network_calls": 0, "generation_posts": 0, "wallet_writes": 0, "execution_qualified": false})
	require.NoError(t, err)
	t.Logf("YC_SIX_AUDIO_CONTRACT_EXPORT %s", encoded)
}

func TestMediaContractEightVideoAlignmentKeepsOriginalBindingsAndChoices(t *testing.T) {
	var released mediaContractSnapshot
	require.NoError(t, common.Unmarshal(previous63MediaContractData, &released))
	require.Len(t, released.Models, 8)
	contracts, err := MediaContracts()
	require.NoError(t, err)
	require.Len(t, contracts, 75)
	available := 0
	for _, contract := range contracts {
		if contract.Available {
			available++
		}
	}
	assert.Equal(t, 74, available, "source changes never activate the held Magi model")
	rows := []map[string]any{}
	for _, previous := range released.Models {
		current, found := LookupMediaContract(previous.ID)
		require.True(t, found)
		digest := MediaContractSHA256(previous)
		recovered, found := ResolveMediaContract(previous.ID, digest)
		require.True(t, found)
		assert.Equal(t, previous, recovered)
		assert.False(t, recovered.previousRules, "63 interpretation does not become the older df73 profile")
		assert.NotEqual(t, digest, MediaContractSHA256(current))
		assert.Equal(t, previous.Available, current.Available)
		_, wrongModel := ResolveMediaContract("ycapi-video-desubtitle", digest)
		assert.False(t, wrongModel)
		schema, projected := MediaContractSchemaFor(current)
		require.True(t, projected)
		fields, err := AssetFields(current)
		require.NoError(t, err)
		rows = append(rows, map[string]any{"id": current.ID, "contract": current, "contract_sha256": MediaContractSHA256(current),
			"previous63_contract_sha256": digest, "parameters_schema": schema, "asset_fields": fields,
			"intents": MediaContractIntents(current), "material_conditions": MediaContractMaterialConditions(current), "parameter_conditions": MediaContractParameterConditions(current)})
	}
	images := []string{}
	metadata := map[string]MediaAssetMetadata{}
	for i := range 31 {
		ref := fmt.Sprintf("https://assets.invalid/eight-original-image-%02d.png", i)
		images = append(images, ref)
		metadata[ref] = MediaAssetMetadata{Kind: "image", Bytes: 1024, Width: 1024, Height: 1024, MIMEType: "image/png", Format: "png"}
	}
	video := "https://assets.invalid/eight-original-video.mp4"
	metadata[video] = MediaAssetMetadata{Kind: "video", Bytes: 2048, Width: 1280, Height: 720, DurationSeconds: 5, FPS: 24, MIMEType: "video/mp4", Format: "mp4"}
	examples := []map[string]any{}
	for _, tc := range []struct {
		name, model, revision string
		intent                MediaRuntimeIntent
		params                map[string]any
		rejection             string
		expected              map[string]any
	}{
		{"special25-new4k-keeps30", "seedance-2-5-special", "current", MediaIntentText, map[string]any{"prompt": "Synthetic shot", "mode": "text-to-video", "duration": "30", "resolution": "4k"}, "", map[string]any{"duration": "30", "resolution": "4k"}},
		{"special25-thirty-first-frame-images-stay-ordered", "seedance-2-5-special", "current", MediaIntentFrames, map[string]any{"prompt": "Synthetic shot", "mode": "first-frame", "duration": "30", "images": images[:30]}, "", nil},
		{"special25-thirty-first-image-rejected-not-trimmed", "seedance-2-5-special", "current", MediaIntentFrames, map[string]any{"prompt": "Synthetic shot", "mode": "first-frame", "duration": "30", "images": images}, "too many source assets", nil},
		{"special20-newblank-default720", "seedance-2-0-special", "current", MediaIntentText, map[string]any{"prompt": "Synthetic shot", "mode": "text-to-video"}, "", map[string]any{"resolution": "720p"}},
		{"special20-explicit480-is-not-upgraded", "seedance-2-0-special", "current", MediaIntentText, map[string]any{"prompt": "Synthetic shot", "mode": "text-to-video", "resolution": "480p"}, "", map[string]any{"resolution": "480p"}},
		{"special20-original63-default480-recovers", "seedance-2-0-special", "63", MediaIntentText, map[string]any{"prompt": "Synthetic shot", "mode": "text-to-video"}, "", map[string]any{"resolution": "480p"}},
		{"special20-invalid30-not-downgraded", "seedance-2-0-special", "current", MediaIntentText, map[string]any{"prompt": "Synthetic shot", "mode": "text-to-video", "duration": "30"}, "duration", nil},
		{"magi-held-new-work-stays-unavailable", "magi-2-special", "current", MediaIntentText, map[string]any{"prompt": "Synthetic shot", "mode": "text-to-video", "duration": "12"}, "available supplier contract", nil},
		{"muse-new-reference30-keeps-both-images", "muse-video", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic shot", "mode": "reference", "duration": "30", "images": images[:2]}, "", map[string]any{"duration": "30"}},
		{"muse-new-reference-default1-is-valid", "muse-video", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic shot", "mode": "reference", "images": images[:2]}, "", map[string]any{"duration": "1"}},
		{"muse-source63-invalid-default-not-rewritten", "muse-video", "63", MediaIntentReference, map[string]any{"prompt": "Synthetic shot", "mode": "reference", "images": images[:2]}, "choice is unavailable", nil},
		{"muse-declared-extend-without-selected-duration-keeps-source", "muse-video", "current", MediaIntentTransform, map[string]any{"prompt": "Synthetic shot", "mode": "extend", "videos": []string{video}}, "", nil},
		{"muse-old63-undeclared-source-is-not-dropped", "muse-video", "63", MediaIntentTransform, map[string]any{"prompt": "Synthetic shot", "mode": "extend", "duration": "5", "videos": []string{video}}, "field is not declared", nil},
		{"muse-extend30-rejected-not-shortened", "muse-video", "current", MediaIntentTransform, map[string]any{"prompt": "Synthetic shot", "mode": "extend", "duration": "30", "videos": []string{video}}, "field is unavailable", nil},
		{"kling-standard-dynamicrange-retained", "kling-v4", "current", MediaIntentText, map[string]any{"prompt": "Synthetic shot", "mode": "text-to-video", "quality": "standard", "dynamic_range": "sdr"}, "", map[string]any{"dynamic_range": "sdr"}},
		{"kling-flash-rejects-explicit-dynamicrange", "kling-v4", "current", MediaIntentText, map[string]any{"prompt": "Synthetic shot", "mode": "text-to-video", "quality": "flash", "dynamic_range": "sdr"}, "field is unavailable", nil},
		{"h3-new4k-reference30-two-ordered-images", "minimax-h3", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic shot", "mode": "reference", "duration": "30", "resolution": "4k", "images": images[:2]}, "", map[string]any{"duration": "30", "resolution": "4k"}},
		{"h3-4k-one-reference-rejected-not-duplicated", "minimax-h3", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic shot", "mode": "reference", "duration": "30", "resolution": "4k", "images": images[:1]}, "selected option and mode", nil},
		{"h3-4k-firstlast-rejected-not-remapped", "minimax-h3", "current", MediaIntentFrames, map[string]any{"prompt": "Synthetic shot", "mode": "first-last", "duration": "30", "resolution": "4k", "images": images[:2]}, "choice is unavailable", nil},
		{"veo-current-firstlast10-retained", "veo-4-omni", "current", MediaIntentFrames, map[string]any{"prompt": "Synthetic shot", "mode": "first-last", "duration": "10", "resolution": "720p", "images": images[:2]}, "", map[string]any{"duration": "10"}},
		{"veo-current-firstlast4-rejected-not-rewritten", "veo-4-omni", "current", MediaIntentFrames, map[string]any{"prompt": "Synthetic shot", "mode": "first-last", "duration": "4", "images": images[:2]}, "choice is unavailable", nil},
		{"veo-original63-firstlast4-1080p-recovers", "veo-4-omni", "63", MediaIntentFrames, map[string]any{"prompt": "Synthetic shot", "mode": "first-last", "duration": "4", "resolution": "1080p", "images": images[:2]}, "", map[string]any{"duration": "4", "resolution": "1080p"}},
		{"veo-current1080p-five-references-retained", "veo-4-omni", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic shot", "mode": "reference", "duration": "8", "resolution": "1080p", "images": images[:5]}, "", nil},
		{"veo-current1080p-six-references-rejected", "veo-4-omni", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic shot", "mode": "reference", "duration": "8", "resolution": "1080p", "images": images[:6]}, "selected option and mode", nil},
		{"ecom-valid-newblank-default15", "seedance-2-0-ecom-special", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic shot", "mode": "reference", "images": images[:2]}, "", map[string]any{"duration": "15"}},
		{"ecom-explicit-standard5-is-preserved", "seedance-2-0-ecom-special", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic shot", "mode": "reference", "quality": "标准", "duration": "5", "images": images[:2]}, "", map[string]any{"duration": "5"}},
		{"ecom-old63-conflicting-default-remains-visible", "seedance-2-0-ecom-special", "63", MediaIntentReference, map[string]any{"prompt": "Synthetic shot", "mode": "reference", "images": images[:2]}, "choice is unavailable for this quality", nil},
		{"ecom-explicit-conflicting5-is-not-changed", "seedance-2-0-ecom-special", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic shot", "mode": "reference", "duration": "5", "images": images[:2]}, "choice is unavailable for this quality", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contract, found := LookupMediaContract(tc.model)
			if tc.revision == "63" {
				contract, found = lookupReleased63OrUnchangedMediaContract(tc.model)
			}
			require.True(t, found)
			before, err := common.Marshal(tc.params)
			require.NoError(t, err)
			normalized, validationErr := ValidateMediaContractParamsFor(contract, tc.params, metadata)
			row := map[string]any{"name": tc.name, "model": contract.ID, "contract_sha256": MediaContractSHA256(contract), "revision": tc.revision, "intent": tc.intent, "input": tc.params, "expected_rejection": tc.rejection}
			if tc.rejection != "" {
				require.ErrorContains(t, validationErr, tc.rejection)
				assert.Nil(t, normalized)
				row["rejected"], row["error"] = true, validationErr.Error()
			} else {
				require.NoError(t, validationErr)
				wire, err := BuildMediaRuntimeRequestFor(contract, normalized, "synthetic-no-network", "synthetic-original-operation", tc.intent)
				require.NoError(t, err)
				for name, expected := range tc.expected {
					assert.Equal(t, expected, normalized[name])
				}
				for _, name := range []string{"mode", "duration", "resolution", "quality", "images", "videos", "audios"} {
					if value, supplied := tc.params[name]; supplied {
						assert.Equal(t, value, normalized[name])
						assert.Equal(t, value, wire.Params[name])
					}
				}
				row["normalized"], row["native_request"] = normalized, wire
			}
			after, err := common.Marshal(tc.params)
			require.NoError(t, err)
			assert.Equal(t, before, after, "all original input bytes and material order remain unchanged")
			row["input_bytes_unchanged"] = string(before) == string(after)
			examples = append(examples, row)
		})
	}
	// The supplier's restored declaration is inspectable, but the explicitly
	// held model stays unavailable. These checks grant no execution permission.
	magi, found := LookupMediaContract("magi-2-special")
	require.True(t, found)
	assert.False(t, magi.Available)
	for _, duration := range []string{"29", "30"} {
		assert.ErrorContains(t, validateMediaValue("duration", magi.Parameters["duration"], duration, "", map[string]any{"mode": "text-to-video"}), "choice is unavailable")
	}
	encoded, err := common.Marshal(map[string]any{"request_id": "31968555", "synthetic": true,
		"layer": "actual Go contract/schema/normalization export; not an HTTP/controller response or supplier generation", "source_binding_sha256": reviewedMediaContractSourceSHA256,
		"declared_models": len(contracts), "available_models": available, "target_count": len(rows), "models": rows, "examples": examples, "asset_metadata": metadata,
		"network_calls": 0, "generation_posts": 0, "wallet_writes": 0, "execution_qualified": false})
	require.NoError(t, err)
	t.Logf("YC_EIGHT_VIDEO_CONTRACT_EXPORT %s", encoded)
}

func TestMediaContractHTTPURLFormatIsGenericAndDoesNotRewriteValues(t *testing.T) {
	field := mediaConstraintParameter(t, `{"type":"string","value_format":"http_url"}`)
	assert.Equal(t, "http_url", field.ValueFormat)
	for _, example := range []struct {
		value    string
		rejected bool
	}{
		{"https://example.com/page?q=one&token=signed-value", false},
		{"http://example.com:8080/page#section", false},
		{"asset:original-source", true},
		{"//example.com/page", true},
		{"file:///tmp/source", true},
		{"data:text/plain,source", true},
		{"ftp://example.com/source", true},
		{"https://name:secret@example.com/source", true},
		{"https:///page", true},
		{" https://example.com/page", true},
		{"https://example.com/page\n", true},
		{"https://example.com:", true},
		{"https://example.com:65536/page", true},
		{"", true},
	} {
		t.Run(example.value, func(t *testing.T) {
			params := map[string]any{"source_page": example.value}
			err := validateMediaValue("source_page", field, example.value, "", params)
			if example.rejected {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), "signed-value")
				assert.NotContains(t, err.Error(), "secret")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, example.value, params["source_page"])
		})
	}
	unknown := mediaConstraintParameter(t, `{"type":"string","value_format":"future_format"}`)
	require.ErrorContains(t, validateMediaValue("source_page", unknown, "value", "", nil), "value format is unavailable")
}

func TestMediaContractHTTPURLAssetFormatWaitsForOwnedAssetResolution(t *testing.T) {
	contract := MediaContract{NativeID: "mj_imagine", Available: true, Kind: "image", Parameters: map[string]MediaParameter{
		"sref": mediaConstraintParameter(t, `{"type":"string","value_format":"http_url"}`),
	}}
	input := map[string]any{"prompt": "A calm landscape", "sref": "asset:style"}
	image := MediaAssetMetadata{Kind: "image", Bytes: 1024, Width: 1024, Height: 1024, MIMEType: "image/png"}
	normalized, err := validateMediaContract(contract, input, map[string]MediaAssetMetadata{"asset:style": image}, true)
	require.NoError(t, err, "owned asset identifiers are not native HTTP URLs")
	assert.Equal(t, []string{"asset:style"}, normalized["sref"])
	assert.Equal(t, "asset:style", input["sref"])
	require.Error(t, ValidateMediaContractNativeURLs(contract, normalized), "unresolved identities cannot enter the native URL envelope")
	native := map[string]any{"sref": "https://example.com/owned-style.png"}
	require.NoError(t, ValidateMediaContractNativeURLs(contract, native))
	assert.Equal(t, "https://example.com/owned-style.png", native["sref"])
	_, err = validateMediaContract(contract, input, nil, true)
	require.ErrorContains(t, err, "verified source asset metadata")
}

func TestMediaContractInvalidDefaultNeverSubstitutesAnExplicitSelection(t *testing.T) {
	contract := MediaContract{NativeID: "synthetic-option-contract", Available: true, Kind: "video", Parameters: map[string]MediaParameter{
		"mode":    mediaConstraintParameter(t, `{"type":"enum","enum":["text-to-video","reference"],"default":"text-to-video"}`),
		"quality": mediaConstraintParameter(t, `{"type":"enum","enum":["economy","premium"],"default":"economy","options":[{"value":"economy","available_when":{"mode":["text-to-video"]}}]}`),
	}}
	for _, example := range []struct {
		name     string
		params   map[string]any
		rejected bool
	}{
		{"explicit supported choice", map[string]any{"prompt": "A shot", "mode": "reference", "quality": "premium"}, false},
		{"explicit unavailable choice", map[string]any{"prompt": "A shot", "mode": "reference", "quality": "economy"}, true},
		{"invalid default requires correction", map[string]any{"prompt": "A shot", "mode": "reference"}, true},
	} {
		t.Run(example.name, func(t *testing.T) {
			before, err := common.Marshal(example.params)
			require.NoError(t, err)
			normalized, err := validateMediaContract(contract, example.params, nil, false)
			if example.rejected {
				require.ErrorContains(t, err, "choice is unavailable")
				assert.Nil(t, normalized)
			} else {
				require.NoError(t, err)
				assert.Equal(t, "premium", normalized["quality"])
			}
			after, marshalErr := common.Marshal(example.params)
			require.NoError(t, marshalErr)
			assert.Equal(t, string(before), string(after))
		})
	}
}

func TestMediaContractFiveImageRefreshRetainsOriginalBindingsAndValidatesCurrentControls(t *testing.T) {
	var previous mediaContractSnapshot
	require.NoError(t, common.Unmarshal(previous61cbMediaContractData, &previous))
	require.Len(t, previous.Models, 5)
	old := map[string]MediaContract{}
	rows := []map[string]any{}
	for _, released := range previous.Models {
		digest := MediaContractSHA256(released)
		recovered, found := ResolveMediaContract(released.ID, digest)
		require.True(t, found)
		assert.Equal(t, released, recovered)
		assert.False(t, recovered.previousRules, "the exact released interpretation is not the df73 profile")
		current, found := LookupMediaContract(released.ID)
		require.True(t, found)
		assert.NotEqual(t, digest, MediaContractSHA256(current))
		assert.Equal(t, released.NativeID, current.NativeID)
		assert.Equal(t, released.UpstreamPublicID, current.UpstreamPublicID)
		assert.Equal(t, released.Available, current.Available)
		assert.Equal(t, MediaContractIntents(released), MediaContractIntents(current))
		_, wrongModel := ResolveMediaContract("ycapi-video-desubtitle", digest)
		assert.False(t, wrongModel)
		schema, projected := MediaContractSchemaFor(current)
		require.True(t, projected)
		fields, err := AssetFields(current)
		require.NoError(t, err)
		rows = append(rows, map[string]any{"id": current.ID, "contract": current, "contract_sha256": MediaContractSHA256(current),
			"previous61cb_contract_sha256": digest, "parameters_schema": schema, "asset_fields": fields,
			"intents": MediaContractIntents(current), "material_conditions": MediaContractMaterialConditions(current), "parameter_conditions": MediaContractParameterConditions(current)})
		old[released.NativeID] = recovered
	}
	images := []string{}
	metadata := map[string]MediaAssetMetadata{}
	for i := range 14 {
		ref := fmt.Sprintf("https://assets.invalid/five-original-image-%02d.png", i)
		images = append(images, ref)
		metadata[ref] = MediaAssetMetadata{Kind: "image", Bytes: 1024, Width: 1024, Height: 1024, MIMEType: "image/png", Format: "png"}
	}
	for _, example := range []struct {
		model, field string
		minimum      float64
	}{
		{"gpt-image-2", "aspect_ratio", 655360},
		{"gpt-image-2.6-flare", "aspect_ratio", 1310720},
	} {
		current, found := LookupMediaContract(example.model)
		require.True(t, found)
		nativePixel := current.Parameters[example.field].Native["pixel_size"].(map[string]any)
		assert.Equal(t, example.minimum, nativePixel["min_pixels"])
		schema, projected := MediaContractSchemaFor(current)
		require.True(t, projected)
		projectedField := schema["properties"].(map[string]any)[example.field].(map[string]any)
		assert.Equal(t, nativePixel, projectedField["x-ycapi-contract"].(map[string]any)["pixel_size"], "pixel-size metadata stays lossless; this does not claim custom-dimension execution support")
	}
	assert.Equal(t, float64(1310720), old["gpt-image-2"].Parameters["aspect_ratio"].Native["pixel_size"].(map[string]any)["min_pixels"])
	flare, found := LookupMediaContract("ycapi-gpt-image-2.6-flare")
	require.True(t, found)
	background := flare.Parameters["background"]
	assert.False(t, background.HasDefault, "a newly introduced conditional default must not be merged into saved GIF/SVG drafts")
	assert.NotContains(t, background.Native, "default")
	for _, raw := range background.Native["options"].([]any) {
		assert.NotContains(t, raw.(map[string]any), "is_default", "the composer must not infer a default from an option marker either")
	}
	flareSchema, projected := MediaContractSchemaFor(flare)
	require.True(t, projected)
	assert.NotContains(t, flareSchema["properties"].(map[string]any)["background"].(map[string]any), "default")

	examples := []map[string]any{}
	type example struct {
		name, model, revision string
		intent                MediaRuntimeIntent
		params                map[string]any
		rejection             string
		expected              map[string]any
	}
	cases := []example{
		{"flash-text-no-references", "gemini-3.1-flash-lite-image", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "aspect_ratio": "1:1"}, "", nil},
		{"flash-eight-ordered-references", "gemini-3.1-flash-lite-image", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic original scene", "mode": "multi-reference", "images": images[:8]}, "", nil},
		{"flash-nine-references-rejected-not-trimmed", "gemini-3.1-flash-lite-image", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic original scene", "mode": "multi-reference", "images": images[:9]}, "too many source assets", nil},
		{"flash-edit-one-reference", "gemini-3.1-flash-lite-image", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic original scene", "mode": "image-edit", "images": images[:1]}, "", nil},
		{"flash-edit-two-remains-rejected", "gemini-3.1-flash-lite-image", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic original scene", "mode": "image-edit", "images": images[:2]}, "selected mode", nil},
		// Only exact historical resolution is proved here. A current binding
		// still rejects nine; retaining fourteen is not a new-submit grant.
		{"flash-original-fourteen-exact-contract-recovery", "gemini-3.1-flash-lite-image", "61cb", MediaIntentReference, map[string]any{"prompt": "Synthetic original scene", "mode": "multi-reference", "images": images}, "", nil},
		{"flash-original-unavailable-ratio-keeps-exact-history", "gemini-3.1-flash-lite-image", "61cb", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "aspect_ratio": "21:9"}, "", nil},
		{"gpt-image-original-selection-keeps4K", "gpt-image-2", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "aspect_ratio": "1:1", "resolution": "4K"}, "", nil},
		{"gpt-image-custom-dimensions-not-invented", "gpt-image-2", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "aspect_ratio": "1024x640"}, "choice is unavailable", nil},
		{"flare-newblank-keeps4K-without-injected-background", "gpt-image-2.6-flare", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image"}, "", map[string]any{"resolution": "4K"}},
		{"flare-png-transparent-keeps-selected2K-and-references", "gpt-image-2.6-flare", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic original scene", "mode": "multi-reference", "images": images[:2], "output_format": "png", "background": "transparent", "resolution": "2K"}, "", nil},
		{"flare-jpeg-opaque", "gpt-image-2.6-flare", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "output_format": "jpeg", "background": "opaque"}, "", nil},
		{"flare-jpeg-transparent", "gpt-image-2.6-flare", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "output_format": "jpeg", "background": "transparent"}, "", nil},
		{"flare-existing-gif-keeps-format-and-references-without-new-background", "gpt-image-2.6-flare", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic original scene", "mode": "multi-reference", "images": images[:2], "output_format": "gif"}, "", nil},
		{"flare-existing-svg-keeps-format-and-references-without-new-background", "gpt-image-2.6-flare", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic original scene", "mode": "multi-reference", "images": images[:2], "output_format": "svg"}, "", nil},
		{"flare-svg-background-rejected", "gpt-image-2.6-flare", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "output_format": "svg", "background": "transparent"}, "background: field is unavailable", nil},
		{"flare-gif-background-rejected", "gpt-image-2.6-flare", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "output_format": "gif", "background": "opaque"}, "background: field is unavailable", nil},
		{"flare-invalid-background-not-replaced", "gpt-image-2.6-flare", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "output_format": "png", "background": "automatic"}, "choice is unavailable", nil},
		{"flare-old-contract-has-no-new-background", "gpt-image-2.6-flare", "61cb", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "output_format": "png", "background": "transparent"}, "field is not declared", nil},
		{"nb-auto-keeps-two-references", "gemini-nano-banana-2.1-image", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic original scene", "mode": "multi-reference", "aspect_ratio": "auto", "images": images[:2]}, "", nil},
		{"nb-explicit-original-ratio-preserved", "gemini-nano-banana-2.1-image", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "aspect_ratio": "9:16"}, "", nil},
		{"nb-original-auto-remains-undeclared", "gemini-nano-banana-2.1-image", "61cb", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "aspect_ratio": "auto"}, "choice is unavailable", nil},
		{"mj9-hd-thinking-exact-three-dependencies", "mj_imagine", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "bot_type": "MID_JOURNEY", "version": "9", "hd": true, "thinking": true}, "", nil},
		{"mj9-explicit-thinking-false-preserved", "mj_imagine", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "bot_type": "MID_JOURNEY", "version": "9", "thinking": false}, "", nil},
		{"mj9-multi-reference-rejected-without-dropping-images", "mj_imagine", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic original scene", "mode": "multi-reference", "version": "9", "images": images[:2]}, "choice is unavailable", nil},
		{"mj-thinking-requires-main-engine", "mj_imagine", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "bot_type": "NIJI_JOURNEY", "version": "9", "thinking": true}, "thinking: field is unavailable", nil},
		{"mj-thinking-requires-v9", "mj_imagine", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "version": "8.2", "thinking": true}, "thinking: field is unavailable", nil},
		{"mj-thinking-requires-text-mode", "mj_imagine", "current", MediaIntentReference, map[string]any{"prompt": "Synthetic original scene", "mode": "multi-reference", "version": "8.2", "images": images[:2], "thinking": true}, "thinking: field is unavailable", nil},
		{"mj-original-version9-remains-undeclared", "mj_imagine", "61cb", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "version": "9"}, "choice is unavailable", nil},
		{"mj-existing-niji-version-rule-not-loosened", "mj_imagine", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "bot_type": "NIJI_JOURNEY", "version": "8.2"}, "selected engine", nil},
		{"mj-thinking-native-flag-still-rejected", "mj_imagine", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "version": "9", "extra": "--thinking"}, "advanced", nil},
	}
	for _, ratio := range []string{"21:9", "2:3", "3:2", "3:4", "4:3", "4:5", "5:4"} {
		cases = append(cases, example{"flash-unavailable-ratio-" + ratio, "gemini-3.1-flash-lite-image", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "aspect_ratio": ratio}, "choice is unavailable", nil})
	}
	for _, ratio := range []string{"1:1", "9:16", "16:9"} {
		cases = append(cases, example{"flash-available-ratio-" + ratio, "gemini-3.1-flash-lite-image", "current", MediaIntentText, map[string]any{"prompt": "Synthetic original scene", "mode": "text-to-image", "aspect_ratio": ratio}, "", nil})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			contract, found := LookupMediaContract(tc.model)
			if tc.revision == "61cb" {
				contract, found = old[tc.model]
			}
			require.True(t, found)
			before, err := common.Marshal(tc.params)
			require.NoError(t, err)
			normalized, validationErr := ValidateMediaContractParamsFor(contract, tc.params, metadata)
			row := map[string]any{"name": tc.name, "model": contract.ID, "contract_sha256": MediaContractSHA256(contract), "revision": tc.revision, "intent": tc.intent, "input": tc.params, "expected_rejection": tc.rejection}
			if tc.rejection != "" {
				require.ErrorContains(t, validationErr, tc.rejection)
				assert.Nil(t, normalized)
				row["rejected"], row["error"] = true, validationErr.Error()
			} else {
				require.NoError(t, validationErr)
				wire, err := BuildMediaRuntimeRequestFor(contract, normalized, "synthetic-no-network", "synthetic-original-operation", tc.intent)
				require.NoError(t, err)
				for name, expected := range tc.expected {
					assert.Equal(t, expected, normalized[name])
				}
				if tc.model == "gpt-image-2.6-flare" {
					if _, explicitlySelected := tc.params["background"]; !explicitlySelected {
						assert.NotContains(t, normalized, "background")
						assert.NotContains(t, wire.Params, "background")
					}
				}
				for _, name := range []string{"mode", "images", "resolution", "aspect_ratio", "output_format", "background", "bot_type", "version", "hd", "thinking"} {
					if value, supplied := tc.params[name]; supplied {
						assert.Equal(t, value, normalized[name])
						assert.Equal(t, value, wire.Params[name])
					}
				}
				row["normalized"], row["native_request"] = normalized, wire
			}
			after, err := common.Marshal(tc.params)
			require.NoError(t, err)
			assert.Equal(t, before, after, "original choices and reference ordering must never be changed")
			row["input_bytes_unchanged"] = string(before) == string(after)
			examples = append(examples, row)
		})
	}
	encoded, err := common.Marshal(map[string]any{"synthetic": true,
		"layer": "actual Go contract/schema/validation/normalization export; not an HTTP controller or supplier generation", "source_binding_sha256": reviewedMediaContractSourceSHA256,
		"target_count": len(rows), "models": rows, "examples": examples, "asset_metadata": metadata,
		"network_calls": 0, "generation_posts": 0, "wallet_writes": 0, "execution_qualified": false})
	require.NoError(t, err)
	t.Logf("YC_FIVE_IMAGE_CONTRACT_EXPORT %s", encoded)
}
