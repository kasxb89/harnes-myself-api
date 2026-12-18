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
		{"veo-4-omni", "resolution", "1080p", 5},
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
