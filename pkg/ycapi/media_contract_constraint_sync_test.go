package ycapi

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
		current, found := LookupMediaContract(contract.ID)
		require.True(t, found)
		assert.NotEqual(t, MediaContractSHA256(contract), MediaContractSHA256(current))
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
		{"current Grok extension unavailable", "grok-imagine-video", "current", map[string]any{"prompt": "Continue", "mode": "extend", "duration": "10", "videos": []string{"asset:video"}}, MediaIntentTransform, "choice is unavailable", ""},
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
				contract, found = LookupMediaContract(tc.model)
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
	current, found := LookupMediaContract("seedance-2-0-ecom-special")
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
	unavailable, found := LookupMediaContract("magi-2-special")
	require.True(t, found)
	unavailableSchema, projected := MediaContractSchemaFor(unavailable)
	require.True(t, projected)
	for _, name := range []string{"aspect_ratio", "duration", "mode", "resolution"} {
		assert.NotContains(t, unavailableSchema["required"], name, "an unavailable default does not create a new requirement")
	}
	current, found = LookupMediaContract("grok-imagine-video")
	require.True(t, found)
	schema, ok = MediaContractSchemaFor(current)
	require.True(t, ok)
	assert.NotContains(t, schema["properties"].(map[string]any)["mode"].(map[string]any)["enum"], "extend")
	assert.Contains(t, MediaContractIntents(old["grok-imagine-video"]), "transform")
	assert.NotContains(t, MediaContractIntents(current), "transform")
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
