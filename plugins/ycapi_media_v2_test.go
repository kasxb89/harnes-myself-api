package plugins_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	builtinplugins "github.com/QuantumNous/new-api/plugins"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestYCAPIMediaV2VendorCreditsUseOriginalBillOnceAndRetainUnknownCeiling(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	ctx := ycapiV2FixtureContext()
	private := ctx["mediaGenerationV2"].(map[string]any)
	private["usageFacts"].(map[string]any)["vendor_credits"] = float64(2)
	private["vendorCost"] = map[string]any{"schema_version": 1, "unit": "CREDIT", "per_usd": "7.2", "maximum_credits": "2", "quote_sha256": strings.Repeat("a", 64), "balance_rate_sha256": strings.Repeat("b", 64)}
	usage := codebloomHook(t, plugin, "extractUsage", ctx)
	assert.EqualValues(t, 2, usage["vendor_credits"])
	assert.EqualValues(t, 2, usage["image_count"], "supplier CREDIT is not substituted for the original quantity")
	submitted := codebloomHook(t, plugin, "parseSubmitResponse", ctx, map[string]any{"body": map[string]any{"task_id": "original-credit-task", "status": "pending"}})
	state := codebloomObject(t, submitted["state"])
	query := map[string]any{"model": ctx["model"], "taskId": "original-credit-task", "state": state}
	for _, tc := range []struct {
		name       string
		billing    map[string]any
		top        any
		wantCredit float64
		wantReview string
	}{
		{name: "actual nested supplier monetary usage", billing: map[string]any{"actual_cost_micro_usd": 100000}, wantCredit: 0.72},
		{name: "zero must be explicit upstream usage", billing: map[string]any{"actual_cost_micro_usd": 0}, wantCredit: 0},
		{name: "missing retains original approval", wantReview: "actual_cost_unavailable"},
		{name: "fractional microUSD is not a receipt", billing: map[string]any{"actual_cost_micro_usd": 0.5}, wantReview: "actual_cost_invalid"},
		{name: "disagreeing aliases cannot choose cheaper", billing: map[string]any{"actual_cost_micro_usd": 100000}, top: 200000, wantReview: "actual_cost_disagrees"},
		{name: "above approval never increases the charge", billing: map[string]any{"actual_cost_micro_usd": 600000}, wantReview: "actual_cost_above_approved_ceiling"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"task_id": "original-credit-task", "status": "completed", "is_final": true, "data": []any{map[string]any{"url": "https://cdn.invalid/first.png"}, map[string]any{"url": "https://cdn.invalid/second.png"}}}
			if tc.billing != nil {
				body["billing"] = tc.billing
			}
			if tc.top != nil {
				body["actual_cost_micro_usd"] = tc.top
			}
			result := codebloomHook(t, plugin, "parseTaskResult", query, body)
			assert.Equal(t, "SUCCESS", result["status"], "the original accepted result and two artifacts stay retrievable")
			finalState := codebloomObject(t, result["state"])
			assert.NotContains(t, codebloomObject(t, finalState["snapshot"]), "billing", "supplier money stays private")
			// The actual Host uses the pre-poll state for this completion hook.
			completion := codebloomHook(t, plugin, "extractUsageOnComplete", query, result, body)
			if tc.wantReview == "" {
				assert.InDelta(t, tc.wantCredit, completion["vendor_credits"], 1e-12)
				assert.Len(t, completion, 1, "a whole two-image receipt produces one monetary fact without multiplying count")
			} else {
				assert.Empty(t, completion, "omitted overlay preserves the original frozen reserve, not a fabricated zero")
				assert.Equal(t, tc.wantReview, codebloomObject(t, finalState["vendorBilling"])["reason"])
			}
			assert.EqualValues(t, 2, codebloomObject(t, finalState["facts"])["vendor_credits"], "never rewrite the accepted ceiling")
		})
	}
	private["vendorCost"].(map[string]any)["maximum_credits"] = "4000"
	private["usageFacts"].(map[string]any)["vendor_credits"] = float64(4000)
	require.EqualValues(t, 4000, codebloomHook(t, plugin, "extractUsage", ctx)["vendor_credits"], "credit uses its int32 unit ceiling, not the seconds ceiling3600")
	private["vendorCost"].(map[string]any)["maximum_credits"] = "2147483648"
	_, err := plugin.Engine.Call(t.Context(), "extractUsage", ctx)
	require.ErrorContains(t, err, "credit ceiling")
}

func TestYCAPIMediaV2ImageWholeOrderBatchCountsMainPayloadsAndBillsOnce(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	ctx := ycapiV2FixtureContext()
	private := ctx["mediaGenerationV2"].(map[string]any)
	private["usageFacts"].(map[string]any)["vendor_credits"] = float64(2)
	private["vendorCost"] = map[string]any{"schema_version": 1, "unit": "CREDIT", "per_usd": "7.2", "maximum_credits": "2", "quote_sha256": strings.Repeat("a", 64), "balance_rate_sha256": strings.Repeat("b", 64)}
	private["batch"] = map[string]any{"schema_version": 1, "requested_output_count": 2, "expected_main_output_count": 2, "meter": "output_count", "output_duration_seconds": 0, "total_output_seconds": 0, "admission_unit": "native_operation", "admission_weight": 1, "partial_policy": "retain_reservation_until_complete", "policy_revision": strings.Repeat("c", 64)}
	facts := codebloomHook(t, plugin, "extractUsage", ctx)
	assert.EqualValues(t, 2, facts["image_count"])
	assert.NotContains(t, facts, "output_count", "image usage profiles retain their existing keys")
	assert.NotContains(t, facts, "total_output_seconds")
	submitted := codebloomHook(t, plugin, "parseSubmitResponse", ctx, map[string]any{"body": map[string]any{"task_id": "original-image-batch", "status": "pending"}})
	query := map[string]any{"model": ctx["model"], "taskId": "original-image-batch", "state": codebloomObject(t, submitted["state"])}
	image := func(url string) map[string]any { return map[string]any{"url": url, "type": "image"} }
	for _, tc := range []struct {
		name, status, completeness string
		outputs                    []any
	}{
		{"complete", "SUCCESS", "complete", []any{image("https://cdn.invalid/a.png"), image("https://cdn.invalid/b.png")}},
		{"partial", "IN_PROGRESS", "partial", []any{image("https://cdn.invalid/a.png")}},
		{"signed-duplicate", "IN_PROGRESS", "partial", []any{image("https://cdn.invalid/a.png?sig=one"), image("https://cdn.invalid/a.png?sig=two")}},
		{"untyped-is-not-a-main-payload", "IN_PROGRESS", "partial", []any{map[string]any{"url": "https://cdn.invalid/a"}, map[string]any{"url": "https://cdn.invalid/b"}}},
		{"excess", "IN_PROGRESS", "mismatch", []any{image("https://cdn.invalid/a.png"), image("https://cdn.invalid/b.png"), image("https://cdn.invalid/c.png")}},
		{"layers-are-auxiliary", "SUCCESS", "complete", []any{image("https://cdn.invalid/a.png"), map[string]any{"url": "https://cdn.invalid/layer.png", "type": "image", "role": "layer"}, image("https://cdn.invalid/b.png")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"task_id": "original-image-batch", "status": "completed", "is_final": true, "billing": map[string]any{"actual_cost_micro_usd": 100000}, "data": tc.outputs}
			result := codebloomHook(t, plugin, "parseTaskResult", query, body)
			assert.Equal(t, tc.status, result["status"])
			state := codebloomObject(t, result["state"])
			assert.Equal(t, tc.completeness, codebloomObject(t, codebloomObject(t, state["snapshot"])["batch"])["completeness"])
			completion := codebloomHook(t, plugin, "extractUsageOnComplete", query, result, body)
			if tc.status == "SUCCESS" {
				assert.Len(t, completion, 1)
				assert.InDelta(t, 0.72, completion["vendor_credits"], 1e-12, "the original whole-order bill is converted once, never multiplied by2")
			} else {
				assert.Empty(t, completion, "incomplete outputs retain the original reserve and original task")
			}
		})
	}
	partialBody := map[string]any{"task_id": "original-image-batch", "status": "completed", "is_final": true, "data": []any{image("https://cdn.invalid/a.png")}}
	partial := codebloomHook(t, plugin, "parseTaskResult", query, partialBody)
	afterPartial := map[string]any{"model": ctx["model"], "taskId": "original-image-batch", "state": codebloomObject(t, partial["state"])}
	completeBody := map[string]any{"task_id": "original-image-batch", "status": "completed", "is_final": true, "billing": map[string]any{"actual_cost_micro_usd": 100000}, "data": []any{image("https://cdn.invalid/a.png"), image("https://cdn.invalid/b.png")}}
	complete := codebloomHook(t, plugin, "parseTaskResult", afterPartial, completeBody)
	assert.Equal(t, "SUCCESS", complete["status"])
	completion := codebloomHook(t, plugin, "extractUsageOnComplete", afterPartial, complete, completeBody)
	assert.InDelta(t, 0.72, completion["vendor_credits"], 1e-12, "a formerly partial original task may settle only from its new complete response")
}

func newYCAPIMediaV2Plugin(t *testing.T) *jsplugin.LoadedPlugin {
	t.Helper()
	source, err := builtinplugins.Source("ycapi")
	require.NoError(t, err)
	registry := jsplugin.NewRegistry()
	plugin, err := registry.RegisterFactory(source, jsplugin.Options{Key: "ycapi"})
	require.NoError(t, err)
	return plugin
}

func TestYCAPIMediaV2LayerDecomposeBatchRequiresExplicitMainGroups(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	state := map[string]any{"mediaGenerationV2": true, "gatewayModel": "ycapi-doubao-seedream-5-5", "nativeModel": "doubao-seedream-5-5", "kind": "image",
		"facts":      map[string]any{"mode": "layer-decompose", "image_count": 2, "vendor_credits": 2},
		"vendorCost": map[string]any{"schema_version": 1, "unit": "CREDIT", "per_usd": "7.2", "maximum_credits": "2", "quote_sha256": strings.Repeat("a", 64), "balance_rate_sha256": strings.Repeat("b", 64)},
		"batch":      map[string]any{"schema_version": 1, "requested_output_count": 2, "expected_main_output_count": 2, "meter": "output_count", "output_duration_seconds": 0, "total_output_seconds": 0, "admission_unit": "native_operation", "admission_weight": 1, "partial_policy": "retain_reservation_until_complete", "policy_revision": strings.Repeat("c", 64)}}
	query := map[string]any{"model": "ycapi-doubao-seedream-5-5", "taskId": "original-layer-batch", "state": state}
	for _, tc := range []struct {
		name, status string
		a, b         map[string]any
	}{
		{"flat-typed-images-are-not-logical-groups", "IN_PROGRESS", map[string]any{}, map[string]any{}},
		{"role-without-group-is-not-enough", "IN_PROGRESS", map[string]any{"role": "main"}, map[string]any{"role": "main"}},
		{"group-without-role-is-not-enough", "IN_PROGRESS", map[string]any{"output_id": "first"}, map[string]any{"output_id": "second"}},
		{"explicit-main-identities", "SUCCESS", map[string]any{"role": "main", "output_id": "first"}, map[string]any{"role": "main", "output_id": "second"}},
		{"explicit-main-indices", "SUCCESS", map[string]any{"role": "main", "output_index": 0}, map[string]any{"role": "main", "output_index": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := map[string]any{"url": "https://cdn.invalid/first.png", "type": "image"}, map[string]any{"url": "https://cdn.invalid/second.png", "type": "image"}
			for key, value := range tc.a {
				a[key] = value
			}
			for key, value := range tc.b {
				b[key] = value
			}
			body := map[string]any{"task_id": "original-layer-batch", "status": "completed", "is_final": true, "billing": map[string]any{"actual_cost_micro_usd": 100000}, "data": []any{a, b}}
			result := codebloomHook(t, plugin, "parseTaskResult", query, body)
			assert.Equal(t, tc.status, result["status"])
			retained := codebloomObject(t, codebloomObject(t, result["state"])["snapshot"])
			assert.Len(t, retained["artifacts"], 2, "ambiguous originals are retained, never discarded or regenerated")
			completion := codebloomHook(t, plugin, "extractUsageOnComplete", query, result, body)
			if tc.status == "SUCCESS" {
				assert.InDelta(t, 0.72, completion["vendor_credits"], 1e-12)
			} else {
				assert.Empty(t, completion)
			}
		})
	}
}

func TestYCAPILegacyAcceptedOutputsKeepFrozenFactsAndOriginalAlias(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	for _, kind := range []string{"image", "video"} {
		modelID := "ycapi-flux-kontext"
		if kind == "video" {
			modelID = "ycapi-grok-imagine-video"
		}
		for _, shape := range []string{"valid", "mixed invalid", "more than 64"} {
			t.Run(kind+"/"+shape, func(t *testing.T) {
				firstURL := "https://cdn.invalid/original." + map[string]string{"image": "png", "video": "mp4"}[kind]
				outputs := []any{firstURL}
				switch shape {
				case "mixed invalid":
					outputs = []any{"not-an-https-url", firstURL, "also-invalid"}
				case "more than 64":
					for index := 1; index < 65; index++ {
						outputs = append(outputs, fmt.Sprintf("https://cdn.invalid/extra-%d", index))
					}
				}
				facts := map[string]any{"spec": "frozen-historical-offer-no-longer-listed"}
				if kind == "image" {
					facts["image_count"] = 1
				} else {
					facts["seconds"] = 15
				}
				// This is the persisted 1.0.3 state shape. There is deliberately
				// no requestBody to normalize, nor a made-up query producerVersion.
				state := map[string]any{"facts": facts, "kind": kind, "snapshot": map[string]any{
					"id": "original-native-task", "kind": kind, "status": "pending", "is_final": false, "outputs": []any{},
				}}
				queryCtx := map[string]any{"model": modelID, "upstreamModel": modelID,
					"taskId": "original-native-task", "publicTaskId": "task_original",
					"state": state, "baseUrl": "https://ycapi.invalid", "apiKey": "synthetic-key"}
				query := codebloomHook(t, plugin, "buildQueryRequest", queryCtx)
				assert.Equal(t, "GET", query["method"])
				path := "/api/v1/model-runtime/tasks/original-native-task"
				if kind == "video" {
					path = "/v1/tasks/original-native-task"
				}
				assert.Equal(t, "https://ycapi.invalid"+path, query["url"])
				final := codebloomHook(t, plugin, "parseTaskResult", queryCtx, map[string]any{
					"task_id": "original-native-task", "status": "completed", "is_final": true, "outputs": outputs,
				})
				assert.Equal(t, "SUCCESS", final["status"])
				finalState := codebloomObject(t, final["state"])
				assert.Equal(t, codebloomObject(t, facts), codebloomObject(t, finalState["facts"]))
				assert.NotContains(t, finalState, "legacy_outputs_policy_version", "polling must not reclassify an old accepted task")
				assert.Equal(t, []any{firstURL}, codebloomObject(t, finalState["snapshot"])["outputs"])
				usage := codebloomHook(t, plugin, "extractUsageOnComplete", queryCtx, final, map[string]any{})
				assert.Empty(t, usage, "the original frozen image/video billing facts remain authoritative")
				value, err := plugin.Engine.Call(t.Context(), "listArtifacts", map[string]any{
					"status": "SUCCESS", "producerVersion": "1.0.3", "state": finalState,
				})
				require.NoError(t, err)
				artifacts := value.([]any)
				require.Len(t, artifacts, 1)
				assert.Equal(t, kind, codebloomObject(t, artifacts[0])["key"])
				content := codebloomHook(t, plugin, "buildContentRequest", map[string]any{
					"state": finalState, "producerVersion": "1.0.3", "artifactKey": kind,
					"clientRequest": map[string]any{"method": "HEAD"},
				})
				assert.Equal(t, firstURL, content["url"])
				assert.Equal(t, "HEAD", content["method"])
				assert.Equal(t, true, content["credentialless"])
			})
		}
	}
}

func TestYCAPINewLegacyOutputsPolicyRetainsAllAndRejectsMalformedSets(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	submitCtx := map[string]any{"model": "ycapi-flux-kontext", "upstreamModel": "ycapi-flux-kontext", "publicTaskId": "task_new_legacy",
		"requestBody": map[string]any{"model": "ycapi-flux-kontext", "prompt": "A synthetic scene", "quality": "max", "size": "1:1", "n": 1}}
	parsed := codebloomHook(t, plugin, "parseSubmitResponse", submitCtx, map[string]any{"body": map[string]any{
		"task_id": "new-legacy-native", "status": "pending",
	}})
	state := codebloomObject(t, parsed["state"])
	assert.EqualValues(t, 2, state["legacy_outputs_policy_version"])
	queryCtx := map[string]any{"model": "ycapi-flux-kontext", "upstreamModel": "ycapi-flux-kontext", "taskId": "new-legacy-native", "state": state}
	urls := []any{"https://cdn.invalid/first.png", "https://cdn.invalid/second.png"}
	final := codebloomHook(t, plugin, "parseTaskResult", queryCtx, map[string]any{
		"task_id": "new-legacy-native", "status": "completed", "is_final": true, "outputs": urls,
	})
	finalState := codebloomObject(t, final["state"])
	assert.EqualValues(t, 2, finalState["legacy_outputs_policy_version"])
	assert.Equal(t, urls, codebloomObject(t, finalState["snapshot"])["outputs"])
	value, err := plugin.Engine.Call(t.Context(), "listArtifacts", map[string]any{"status": "SUCCESS", "producerVersion": "1.0.4", "state": finalState})
	require.NoError(t, err)
	artifacts := value.([]any)
	require.Len(t, artifacts, 2)
	assert.Equal(t, "image-1", codebloomObject(t, artifacts[0])["key"])
	assert.Equal(t, "image-2", codebloomObject(t, artifacts[1])["key"])
	content := codebloomHook(t, plugin, "buildContentRequest", map[string]any{
		"state": finalState, "artifactKey": "image-2", "clientRequest": map[string]any{"method": "HEAD"},
	})
	assert.Equal(t, urls[1], content["url"])
	oversized := make([]any, 65)
	for index := range oversized {
		oversized[index] = fmt.Sprintf("https://cdn.invalid/output-%d.png", index)
	}
	for _, test := range []struct {
		name    string
		outputs []any
	}{
		{"mixed invalid", []any{urls[0], "not-an-https-url"}},
		{"more than 64", oversized},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := map[string]any{"task_id": "new-legacy-native", "status": "completed", "is_final": true, "outputs": test.outputs}
			_, err := plugin.Engine.Call(t.Context(), "parseSubmitResponse", submitCtx, map[string]any{"body": body})
			require.Error(t, err, "new submission parsing must retain strict output validation")
			_, err = plugin.Engine.Call(t.Context(), "parseTaskResult", queryCtx, body)
			require.Error(t, err, "new accepted tasks must not fall back to old output parsing")
		})
	}
	invalidState := map[string]any{"legacy_outputs_policy_version": 3, "kind": "image"}
	_, err = plugin.Engine.Call(t.Context(), "parseTaskResult", map[string]any{
		"model": "ycapi-flux-kontext", "upstreamModel": "ycapi-flux-kontext", "taskId": "new-legacy-native", "state": invalidState,
	}, map[string]any{"task_id": "new-legacy-native", "status": "completed", "is_final": true, "outputs": urls})
	require.Error(t, err, "an unknown retained output policy must fail closed")
}

func TestYCAPICachedVideoRendererUsesReal502TaskViewWithoutProducerFields(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	firstURL := "https://cdn.invalid/original.mp4"
	oversized := []any{firstURL}
	for index := 1; index < 65; index++ {
		oversized = append(oversized, fmt.Sprintf("https://cdn.invalid/extra-%d.mp4", index))
	}
	for _, outputs := range [][]any{{firstURL}, {"not-an-https-url", firstURL}, oversized} {
		// ConvertToOpenAIVideo on 502 provides this renderer context and a
		// public TaskView with raw data, not plugin state or producerVersion.
		value, err := plugin.Engine.CallPath(t.Context(), "protocols", []string{"openai_video", "render"},
			map[string]any{"protocol": "openai_video", "operation": "retrieve"},
			map[string]any{"task_id": "task_original", "status": "SUCCESS", "data": map[string]any{"outputs": outputs}})
		require.NoError(t, err)
		assert.Equal(t, firstURL, codebloomObject(t, value)["url"])
	}
}

func TestYCAPICachedUnmarkedMultipleArtifactsKeepTheirIndexedKeys(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	for _, kind := range []string{"image", "video"} {
		t.Run(kind, func(t *testing.T) {
			urls := []any{"https://cdn.invalid/one", "https://cdn.invalid/two"}
			state := map[string]any{"kind": kind, "snapshot": map[string]any{"kind": kind, "outputs": urls}}
			value, err := plugin.Engine.Call(t.Context(), "listArtifacts", map[string]any{"status": "SUCCESS", "state": state, "producerVersion": ""})
			require.NoError(t, err)
			artifacts := value.([]any)
			require.Len(t, artifacts, 2, "cached multi-output QA history must not be truncated during projection")
			assert.Equal(t, kind+"-1", codebloomObject(t, artifacts[0])["key"])
			assert.Equal(t, kind+"-2", codebloomObject(t, artifacts[1])["key"])
			content := codebloomHook(t, plugin, "buildContentRequest", map[string]any{
				"state": state, "artifactKey": kind + "-2", "clientRequest": map[string]any{"method": "HEAD"},
			})
			assert.Equal(t, urls[1], content["url"])
		})
	}
}

func TestYCAPIMediaV2OutputGuardsCannotFallBackToLegacyCompatibility(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	parsed := codebloomHook(t, plugin, "parseSubmitResponse", ycapiV2FixtureContext(), map[string]any{"body": map[string]any{
		"task_id": "native-v2-task", "status": "pending",
	}})
	queryCtx := map[string]any{"model": "ycapi-gpt-image-2.6-flare", "taskId": "native-v2-task", "state": parsed["state"]}
	oversized := make([]any, 65)
	for index := range oversized {
		oversized[index] = map[string]any{"url": fmt.Sprintf("https://cdn.invalid/%d.png", index), "type": "image"}
	}
	for _, outputs := range [][]any{
		{map[string]any{"url": "https://cdn.invalid/valid.png", "type": "image"}, map[string]any{"url": "not-an-https-url", "type": "image"}},
		oversized,
	} {
		_, err := plugin.Engine.Call(t.Context(), "parseTaskResult", queryCtx, map[string]any{
			"task_id": "native-v2-task", "status": "completed", "is_final": true, "data": outputs,
		})
		require.Error(t, err)
	}
}

func TestYCAPIMediaV2BatchKeepsOriginalRolesKeysAndRetainedPolicy(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	batch := map[string]any{"schema_version": 1, "requested_output_count": 2, "expected_main_output_count": 2,
		"meter": "output_count", "output_duration_seconds": 5, "total_output_seconds": 10,
		"admission_unit": "native_operation", "admission_weight": 1,
		"partial_policy": "retain_reservation_until_complete", "policy_revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	state := map[string]any{"mediaGenerationV2": true, "gatewayModel": "ycapi-kling-v4", "nativeModel": "kling-v4", "kind": "video",
		"batch": batch, "snapshot": map[string]any{"id": "native-batch-task"}}
	final := codebloomHook(t, plugin, "parseTaskResult", map[string]any{"model": "ycapi-kling-v4", "taskId": "native-batch-task", "state": state}, map[string]any{
		"task_id": "native-batch-task", "status": "completed", "is_final": true,
		"data": []any{
			map[string]any{"url": "https://cdn.invalid/one.mp4", "type": "video", "output_id": "vendor-one", "output_index": 0},
			map[string]any{"url": "https://cdn.invalid/two.mp4", "type": "video", "output_id": "vendor-two", "output_index": 1},
		},
	})
	assert.Equal(t, "SUCCESS", final["status"])
	finalState := codebloomObject(t, final["state"])
	assert.Equal(t, codebloomObject(t, batch), codebloomObject(t, finalState["batch"]))
	snapshot := codebloomObject(t, finalState["snapshot"])
	assert.Equal(t, "complete", codebloomObject(t, snapshot["batch"])["completeness"])
	retained := snapshot["artifacts"].([]any)
	require.Len(t, retained, 2)
	for index, expected := range []string{"video-1", "video-2"} {
		artifact := codebloomObject(t, retained[index])
		assert.Equal(t, expected, artifact["key"])
		assert.Equal(t, "main", artifact["role"])
		assert.Equal(t, fmt.Sprintf("main-%d", index+1), artifact["output_id"])
	}
	value, err := plugin.Engine.Call(t.Context(), "listArtifacts", map[string]any{"status": "SUCCESS", "state": finalState})
	require.NoError(t, err)
	artifacts := value.([]any)
	require.Len(t, artifacts, 2)
	assert.Equal(t, "video-1", codebloomObject(t, artifacts[0])["key"])
	assert.Equal(t, "video-2", codebloomObject(t, artifacts[1])["key"])
	content := codebloomHook(t, plugin, "buildContentRequest", map[string]any{
		"state": finalState, "artifactKey": "video-2", "clientRequest": map[string]any{"method": "HEAD"},
	})
	assert.Equal(t, "https://cdn.invalid/two.mp4", content["url"])
}

func ycapiV2FixtureContext() map[string]any {
	return map[string]any{"model": "ycapi-gpt-image-2.6-flare", "upstreamModel": "gpt-image-2.6-flare", "publicTaskId": "task_gateway_v2",
		"baseUrl": "https://ycapi.invalid", "apiKey": "synthetic-vendor-secret", "requestBody": map[string]any{"prompt": "untrusted body is not the native envelope"},
		"mediaGenerationV2": map[string]any{"kind": "image", "retailCny": "0.2",
			"nativeRequest": map[string]any{"model_id": "gpt-image-2.6-flare", "modality": "image", "operation": "generate", "params": map[string]any{"prompt": "native validated prompt", "count": 2, "output_format": "png"}, "lane_id": "fixture:lane", "client_request_id": "task_gateway_v2"},
			"usageFacts":    map[string]any{"image_count": 2, "input_video_seconds": 0, "input_audio_seconds": 0, "input_image_count": 0, "generate_audio": false, "draft": false, "intent": "text", "spec": "media-v2", "resolution": "1K", "quality": "low", "mode": "text-to-image", "aspect_ratio": "1:1"}}}
}

func TestYCAPIMediaV2PrivateEnvelopeAndUsageBinding(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	assert.Equal(t, "1.0.6", plugin.Meta.Version)
	assert.Len(t, plugin.Meta.Models, 78, "75 media contracts union the unchanged three legacy audio cards")
	usageSchema, _ := plugin.Meta.UsageForModel("ycapi-gpt-image-2.6-flare")
	assert.Equal(t, "boolean", usageSchema["generate_audio"].Type)
	assert.Equal(t, "boolean", usageSchema["draft"].Type)
	ctx := ycapiV2FixtureContext()
	wire := codebloomHook(t, plugin, "buildSubmitRequest", ctx)
	assert.Equal(t, "https://ycapi.invalid/api/v1/model-runtime/invoke", wire["url"])
	assert.Equal(t, codebloomObject(t, ctx["mediaGenerationV2"])["nativeRequest"], wire["body"])
	facts := codebloomHook(t, plugin, "extractUsage", ctx)
	expectedFacts := codebloomObject(t, codebloomObject(t, ctx["mediaGenerationV2"])["usageFacts"])
	expectedFacts["vendor_credits"] = float64(0)
	assert.Equal(t, expectedFacts, facts, "an old fixed-price envelope receives only an inert zero credit fact")
	structContext := ycapiV2FixtureContext()
	structContext["mediaGenerationV2"].(map[string]any)["nativeRequest"] = ycapi.MediaRuntimeRequest{
		ModelID: "gpt-image-2.6-flare", Modality: "image", Operation: "generate", Params: map[string]any{"prompt": "native validated prompt", "count": 2, "output_format": "png"},
		LaneID: "fixture:lane", ClientRequestID: "task_gateway_v2",
	}
	structWire := codebloomHook(t, plugin, "buildSubmitRequest", structContext)
	assert.Equal(t, wire["body"], structWire["body"], "the Host's typed envelope must honor its JSON field names")
	private := ctx["mediaGenerationV2"].(map[string]any)
	request := private["nativeRequest"].(map[string]any)
	request["client_request_id"] = "different-task"
	_, err := plugin.Engine.Call(t.Context(), "buildSubmitRequest", ctx)
	require.ErrorContains(t, err, "task identity mismatch")
	ctx = ycapiV2FixtureContext()
	delete(ctx["mediaGenerationV2"].(map[string]any)["usageFacts"].(map[string]any), "input_image_count")
	_, err = plugin.Engine.Call(t.Context(), "extractUsage", ctx)
	require.ErrorContains(t, err, "usage facts")
}

func TestYCAPIMediaV2ImageEditAttachmentsPreserveVerifiedImageOrder(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	images := []string{"https://media.invalid/first%2Fsource.png?sig=one&part=1", "https://media.invalid/second.png?sig=two%2Bthree"}
	image := ycapi.MediaAssetMetadata{Kind: "image", Bytes: 1024, Width: 1024, Height: 1024, MIMEType: "image/png"}
	assets := map[string]ycapi.MediaAssetMetadata{images[0]: image, images[1]: image}
	// Muse's multi-reference mode permits two inputs and maps to operation=edit;
	// its separately declared image-edit mode still permits only one input.
	input := map[string]any{"prompt": "Combine 图片1 and 图片2", "mode": "multi-reference", "images": images, "output_format": "png"}
	inputBefore := codebloomObject(t, input)
	normalized, err := ycapi.ValidateMediaContractParams("muse-image", input, assets)
	require.NoError(t, err)
	normalizedBefore := codebloomObject(t, normalized)
	native, err := ycapi.BuildMediaRuntimeRequest("muse-image", normalized, "muse-image@fixture:lane", "task_gateway_v2", ycapi.MediaIntentReference)
	require.NoError(t, err)
	assert.Equal(t, "edit", native.Operation)
	assert.Equal(t, images, native.Attachments)
	assert.Equal(t, images, native.Params["images"])

	ctx := ycapiV2FixtureContext()
	ctx["model"], ctx["upstreamModel"] = "ycapi-muse-image", "muse-image"
	private := ctx["mediaGenerationV2"].(map[string]any)
	private["nativeRequest"] = native
	private["usageFacts"] = map[string]any{"image_count": 1, "input_video_seconds": 0, "input_audio_seconds": 0, "input_image_count": 2,
		"generate_audio": false, "draft": false, "intent": "reference", "spec": "media-v2", "resolution": "2K", "quality": "", "mode": "multi-reference", "aspect_ratio": "1:1"}
	nativeBefore := codebloomObject(t, native)
	wire := codebloomHook(t, plugin, "buildSubmitRequest", ctx)
	assert.Equal(t, nativeBefore, wire["body"], "the typed native envelope must reach invoke without dropping or rewriting either image carrier")
	assert.Equal(t, []any{images[0], images[1]}, codebloomObject(t, wire["body"])["attachments"])
	assert.Equal(t, inputBefore, codebloomObject(t, input))
	assert.Equal(t, normalizedBefore, codebloomObject(t, normalized))
	assert.Equal(t, nativeBefore, codebloomObject(t, native))

	for _, tc := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"missing", func(request map[string]any) { delete(request, "attachments") }},
		{"reordered", func(request map[string]any) { request["attachments"] = []string{images[1], images[0]} }},
		{"dropped", func(request map[string]any) { request["attachments"] = images[:1] }},
		{"added", func(request map[string]any) {
			request["attachments"] = []string{images[0], images[1], "https://media.invalid/extra.png"}
		}},
		{"scalar", func(request map[string]any) { request["attachments"] = images[0] }},
		{"generate", func(request map[string]any) { request["operation"] = "generate" }},
	} {
		t.Run(tc.name+" attachments rejected", func(t *testing.T) {
			changed := codebloomObject(t, ctx)
			request := changed["mediaGenerationV2"].(map[string]any)["nativeRequest"].(map[string]any)
			tc.change(request)
			_, err := plugin.Engine.Call(t.Context(), "buildSubmitRequest", changed)
			require.ErrorContains(t, err, "attachments")
		})
	}

	t.Run("source material bounds remain authoritative", func(t *testing.T) {
		_, err := ycapi.ValidateMediaContractParams("muse-image", input, map[string]ycapi.MediaAssetMetadata{images[0]: image})
		require.ErrorContains(t, err, "verified source asset metadata")
		oversized := image
		oversized.Bytes = 10*1024*1024 + 1
		_, err = ycapi.ValidateMediaContractParams("muse-image", input, map[string]ycapi.MediaAssetMetadata{images[0]: image, images[1]: oversized})
		require.ErrorContains(t, err, "byte size")
		_, err = ycapi.ValidateMediaContractParams("muse-image", map[string]any{"prompt": "Edit", "mode": "image-edit", "images": images}, assets)
		require.ErrorContains(t, err, "source image count")
		excessImages := make([]string, 10)
		excessAssets := map[string]ycapi.MediaAssetMetadata{}
		for i := range excessImages {
			excessImages[i] = fmt.Sprintf("https://media.invalid/source-%d.png", i)
			excessAssets[excessImages[i]] = image
		}
		_, err = ycapi.ValidateMediaContractParams("muse-image", map[string]any{"prompt": "Combine", "mode": "multi-reference", "images": excessImages}, excessAssets)
		require.ErrorContains(t, err, "too many source assets")
	})
}

func TestYCAPIMediaV2AttachmentsDoNotChangeOtherNativeEnvelopes(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	image := ycapi.MediaAssetMetadata{Kind: "image", Bytes: 1024, Width: 1024, Height: 1024, MIMEType: "image/png"}
	assets := map[string]ycapi.MediaAssetMetadata{"https://media.invalid/first.png": image, "https://media.invalid/last.png": image}
	for _, tc := range []struct {
		name, model string
		params      map[string]any
		intent      ycapi.MediaRuntimeIntent
	}{
		{"text image", "gpt-image-2-c", map[string]any{"prompt": "A calm landscape"}, ycapi.MediaIntentText},
		{"ordered video frames", "viduq3", map[string]any{"prompt": "Move gently", "mode": "first-last", "images": []string{"https://media.invalid/first.png", "https://media.invalid/last.png"}}, ycapi.MediaIntentFrames},
		{"scalar processing URL", "aliyun-image-superres", map[string]any{"url": "https://media.invalid/first.png"}, ycapi.MediaIntentTransform},
		{"character and style roles", "mj_imagine", map[string]any{"prompt": "A landscape", "version": "6.1", "cref": "https://media.invalid/first.png", "sref": "https://media.invalid/last.png"}, ycapi.MediaIntentReference},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputBefore := codebloomObject(t, tc.params)
			normalized, err := ycapi.ValidateMediaContractParams(tc.model, tc.params, assets)
			require.NoError(t, err)
			native, err := ycapi.BuildMediaRuntimeRequest(tc.model, normalized, "fixture:lane", "task_gateway_v2", tc.intent)
			require.NoError(t, err)
			assert.Empty(t, native.Attachments, "only the images role of an image edit becomes attachments")
			encoded, err := common.Marshal(native)
			require.NoError(t, err)
			// Mirror the pre-attachments envelope to prove omitempty preserves its
			// serialized bytes, including omission of operation for video.
			legacy, err := common.Marshal(struct {
				ModelID         string         `json:"model_id"`
				Modality        string         `json:"modality"`
				Operation       string         `json:"operation,omitempty"`
				Params          map[string]any `json:"params"`
				LaneID          string         `json:"lane_id"`
				ClientRequestID string         `json:"client_request_id"`
			}{native.ModelID, native.Modality, native.Operation, native.Params, native.LaneID, native.ClientRequestID})
			require.NoError(t, err)
			assert.Equal(t, legacy, encoded)
			assert.NotContains(t, codebloomObject(t, native), "attachments")
			assert.Equal(t, inputBefore, codebloomObject(t, tc.params))
			for _, role := range []string{"url", "cref", "sref"} {
				if value, present := tc.params[role]; present {
					assert.Equal(t, value, native.Params[role], "special scalar roles must not be renamed or flattened")
				}
			}
			if native.Modality == "video" {
				assert.NotContains(t, codebloomObject(t, native), "operation")
				ctx := ycapiV2FixtureContext()
				ctx["model"], ctx["upstreamModel"] = "ycapi-viduq3", "viduq3"
				private := ctx["mediaGenerationV2"].(map[string]any)
				private["kind"], private["nativeRequest"] = "video", native
				private["usageFacts"] = map[string]any{"seconds": 5, "input_video_seconds": 0, "input_audio_seconds": 0, "input_image_count": 2,
					"generate_audio": false, "draft": false, "intent": "frames", "spec": "media-v2", "resolution": "", "quality": "", "mode": "first-last", "aspect_ratio": ""}
				wire := codebloomHook(t, plugin, "buildSubmitRequest", ctx)
				assert.Equal(t, codebloomObject(t, native), wire["body"])
				request := codebloomObject(t, native)
				request["attachments"] = []string{"https://media.invalid/first.png"}
				private["nativeRequest"] = request
				_, err = plugin.Engine.Call(t.Context(), "buildSubmitRequest", ctx)
				require.ErrorContains(t, err, "attachments")
			}
		})
	}
}

func TestYCAPIMediaV2RejectsRequestBodyContextForgery(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	ctx := ycapiV2FixtureContext()
	fake := ctx["mediaGenerationV2"]
	delete(ctx, "mediaGenerationV2")
	ctx["requestBody"] = map[string]any{"mediaGenerationV2": fake, "nativeRequest": fake}
	_, err := plugin.Engine.Call(t.Context(), "buildSubmitRequest", ctx)
	require.Error(t, err, "a new model cannot enter native runtime through public body fields")
	_, err = plugin.Engine.Call(t.Context(), "extractUsage", ctx)
	require.Error(t, err)
	ctx["model"], ctx["upstreamModel"] = "ycapi-flux-kontext", "ycapi-flux-kontext"
	_, err = plugin.Engine.Call(t.Context(), "buildSubmitRequest", ctx)
	require.ErrorContains(t, err, "Unsupported generation parameter")
}

func TestYCAPIMediaV2VideoOmitsImageOperationAndFreezesReferenceQuantities(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	ctx := ycapiV2FixtureContext()
	ctx["model"], ctx["upstreamModel"] = "ycapi-kling-v4", "kling-v4"
	private := ctx["mediaGenerationV2"].(map[string]any)
	private["kind"] = "video"
	private["nativeRequest"] = ycapi.MediaRuntimeRequest{ModelID: "kling-v4", Modality: "video", LaneID: "fixture:lane", ClientRequestID: "task_gateway_v2",
		Params: map[string]any{"prompt": "A shot", "mode": "reference", "quality": "standard", "resolution": "720p", "duration": "5", "generate_audio": true, "images": []string{"asset:first"}, "videos": []string{"asset:motion"}}}
	facts := map[string]any{"seconds": 5, "input_video_seconds": 3.5, "input_audio_seconds": 0, "input_image_count": 1,
		"generate_audio": true, "draft": false,
		"intent": "reference", "spec": "media-v2", "resolution": "720p", "quality": "standard", "mode": "reference", "aspect_ratio": "16:9"}
	private["usageFacts"] = facts
	wire := codebloomHook(t, plugin, "buildSubmitRequest", ctx)
	assert.NotContains(t, codebloomObject(t, wire["body"]), "operation")
	expectedFacts := codebloomObject(t, facts)
	expectedFacts["output_count"], expectedFacts["total_output_seconds"], expectedFacts["vendor_credits"] = float64(0), float64(0), float64(0)
	assert.Equal(t, expectedFacts, codebloomHook(t, plugin, "extractUsage", ctx))
	assert.NotContains(t, facts, "output_count", "historical captured facts remain unchanged")
	assert.NotContains(t, facts, "total_output_seconds")
	request := codebloomObject(t, private["nativeRequest"])
	request["operation"] = "generate"
	private["nativeRequest"] = request
	_, err := plugin.Engine.Call(t.Context(), "buildSubmitRequest", ctx)
	require.ErrorContains(t, err, "Invalid Host media operation")
}

func TestYCAPIMediaV2BooleanFactsStayTypedAndHostErrorsCannotFallBack(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	ctx := ycapiV2FixtureContext()
	ctx["model"], ctx["upstreamModel"] = "ycapi-seedance-2-5", "seedance-2-5"
	private := ctx["mediaGenerationV2"].(map[string]any)
	private["kind"] = "video"
	private["nativeRequest"] = ycapi.MediaRuntimeRequest{ModelID: "seedance-2-5", Modality: "video", LaneID: "fixture:lane", ClientRequestID: "task_gateway_v2",
		Params: map[string]any{"prompt": "A draft shot", "mode": "text-to-video", "resolution": "720p", "duration": "5", "draft": true}}
	facts := map[string]any{"seconds": 5, "input_video_seconds": 0, "input_audio_seconds": 0, "input_image_count": 0,
		"generate_audio": false, "draft": true, "intent": "text", "spec": "media-v2", "resolution": "720p", "quality": "", "mode": "text-to-video", "aspect_ratio": "16:9"}
	private["usageFacts"] = facts
	wire := codebloomHook(t, plugin, "buildSubmitRequest", ctx)
	assert.Equal(t, true, codebloomObject(t, codebloomObject(t, wire["body"])["params"])["draft"])
	expectedFacts := codebloomObject(t, facts)
	expectedFacts["output_count"], expectedFacts["total_output_seconds"], expectedFacts["vendor_credits"] = float64(0), float64(0), float64(0)
	assert.Equal(t, expectedFacts, codebloomHook(t, plugin, "extractUsage", ctx))
	assert.NotContains(t, facts, "output_count", "historical captured facts remain unchanged")
	assert.NotContains(t, facts, "total_output_seconds")
	for _, key := range []string{"generate_audio", "draft"} {
		original := facts[key]
		for _, invalid := range []any{"true", "false", 0, 1, nil} {
			facts[key] = invalid
			_, err := plugin.Engine.Call(t.Context(), "extractUsage", ctx)
			require.ErrorContains(t, err, "usage facts")
		}
		delete(facts, key)
		_, err := plugin.Engine.Call(t.Context(), "extractUsage", ctx)
		require.ErrorContains(t, err, "usage facts")
		facts[key] = original
	}
	ctx["mediaGenerationV2Error"] = true
	_, err := plugin.Engine.Call(t.Context(), "buildSubmitRequest", ctx)
	require.ErrorContains(t, err, "Invalid Host media generation context")
}

func TestYCAPIMediaV2RetainsAllOrderedMixedArtifactsAndOriginalTask(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	ctx := ycapiV2FixtureContext()
	body := map[string]any{"task_id": "native-v2-task", "model": map[string]any{"public_model": "gt-image-2.6-flare"}, "status": "completed", "is_final": true,
		"output_url": "https://cdn.invalid/first.png", "billing": map[string]any{"secret": "not-public-billing"},
		"data": []any{
			map[string]any{"url": "https://cdn.invalid/first.png", "type": "image", "mime_type": "image/png"},
			map[string]any{"url": "https://cdn.invalid/layer.svg", "type": "image", "mime_type": "image/svg+xml"},
			map[string]any{"url": "https://cdn.invalid/clip.mp4", "type": "video", "mime_type": "video/mp4"},
			map[string]any{"url": "https://cdn.invalid/audio.mp3", "type": "audio", "mime_type": "audio/mpeg"},
		}}
	parsed := codebloomHook(t, plugin, "parseSubmitResponse", ctx, map[string]any{"body": body, "statusCode": 200})
	assert.Equal(t, "native-v2-task", parsed["taskId"])
	assert.NotContains(t, parsed, "immediate", "persist the original task and recovery state before declaring completion")
	queryCtx := map[string]any{"model": ctx["model"], "taskId": parsed["taskId"], "state": parsed["state"], "baseUrl": ctx["baseUrl"], "apiKey": ctx["apiKey"]}
	query := codebloomHook(t, plugin, "buildQueryRequest", queryCtx)
	assert.Equal(t, "https://ycapi.invalid/v1/tasks/native-v2-task", query["url"])
	final := codebloomHook(t, plugin, "parseTaskResult", queryCtx, body)
	assert.Equal(t, "SUCCESS", final["status"])
	value, err := plugin.Engine.Call(t.Context(), "listArtifacts", map[string]any{"status": "SUCCESS", "state": final["state"]})
	require.NoError(t, err)
	artifacts := value.([]any)
	require.Len(t, artifacts, 4)
	for index, expected := range []string{"image-1", "file-2", "video-3", "audio-4"} {
		assert.Equal(t, expected, codebloomObject(t, artifacts[index])["key"])
	}
	assert.Equal(t, "image/svg+xml", codebloomObject(t, artifacts[1])["mimeType"])
	content := codebloomHook(t, plugin, "buildContentRequest", map[string]any{"state": final["state"], "artifactKey": "file-2", "clientRequest": map[string]any{"method": "HEAD"}})
	assert.Equal(t, "https://cdn.invalid/layer.svg", content["url"])
	assert.Equal(t, true, content["credentialless"])
	assert.NotContains(t, content, "headers")
	rendered, err := plugin.Engine.CallPath(t.Context(), "protocols", []string{"openai_image", "render"}, map[string]any{"artifacts": map[string]any{
		"audio-4": map[string]any{"url": "/v1/tasks/task_gateway_v2/artifacts/audio-4/content"}, "video-3": map[string]any{"url": "/v1/tasks/task_gateway_v2/artifacts/video-3/content"},
		"file-2": map[string]any{"url": "/v1/tasks/task_gateway_v2/artifacts/file-2/content"}, "image-1": map[string]any{"url": "/v1/tasks/task_gateway_v2/artifacts/image-1/content"},
	}}, map[string]any{})
	require.NoError(t, err)
	renderedData := codebloomObject(t, rendered)["data"].([]any)
	require.Len(t, renderedData, 4)
	for index, expected := range []string{"image-1", "file-2", "video-3", "audio-4"} {
		assert.Equal(t, "/v1/tasks/task_gateway_v2/artifacts/"+expected+"/content", codebloomObject(t, renderedData[index])["url"])
	}
	encoded, err := common.Marshal(parsed)
	require.NoError(t, err)
	for _, private := range []string{"not-public-billing", "fixture:lane", "synthetic-vendor-secret"} {
		assert.NotContains(t, string(encoded), private)
	}
	queryCtx["taskId"] = "other-task"
	_, err = plugin.Engine.Call(t.Context(), "parseTaskResult", queryCtx, body)
	require.ErrorContains(t, err, "identity mismatch")
}

func TestYCAPIMediaV2RejectsOversizedOutputSetsAndWaitsForFinality(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	ctx := ycapiV2FixtureContext()
	parsed := codebloomHook(t, plugin, "parseSubmitResponse", ctx, map[string]any{"body": map[string]any{"task_id": "native-v2-task", "status": "pending"}})
	query := map[string]any{"model": ctx["model"], "taskId": "native-v2-task", "state": parsed["state"]}
	review := codebloomHook(t, plugin, "parseTaskResult", query, map[string]any{"task_id": "native-v2-task", "status": "needs_review", "is_final": false})
	assert.Equal(t, "IN_PROGRESS", review["status"])
	var outputs []any
	for index := 0; index < 65; index++ {
		outputs = append(outputs, map[string]any{"url": fmt.Sprintf("https://cdn.invalid/%d.png", index), "type": "image"})
	}
	_, err := plugin.Engine.Call(t.Context(), "parseTaskResult", query, map[string]any{"task_id": "native-v2-task", "status": "completed", "is_final": true, "data": outputs})
	require.ErrorContains(t, err, "Too many upstream media outputs")
	missing := codebloomHook(t, plugin, "parseTaskResult", query, map[string]any{"task_id": "native-v2-task", "status": "completed", "is_final": true})
	assert.Equal(t, "UNKNOWN", missing["status"])
}

func TestYCAPIMediaV2KeepsLegacyQueryArtifactKeyAndOriginalOffer(t *testing.T) {
	plugin := newYCAPIMediaV2Plugin(t)
	model, ok := ycapi.Lookup("ycapi-flux-kontext")
	require.True(t, ok)
	ctx := map[string]any{"model": model.ID, "upstreamModel": model.ID, "publicTaskId": "task-old", "baseUrl": "https://ycapi.invalid", "apiKey": "synthetic-secret",
		"requestBody": map[string]any{"prompt": "A cat", "size": "1:1", "quality": "pro"}}
	wire := codebloomHook(t, plugin, "buildSubmitRequest", ctx)
	assert.Equal(t, "https://ycapi.invalid/api/v1/model-runtime/invoke", wire["url"])
	legacyFacts := codebloomHook(t, plugin, "extractUsage", ctx)
	assert.Equal(t, false, legacyFacts["generate_audio"])
	assert.Equal(t, false, legacyFacts["draft"])
	parsed := codebloomHook(t, plugin, "parseSubmitResponse", ctx, map[string]any{"body": map[string]any{"task_id": "native-legacy", "status": "pending"}})
	queryCtx := map[string]any{"model": model.ID, "upstreamModel": model.ID, "taskId": "native-legacy", "state": parsed["state"], "baseUrl": "https://ycapi.invalid", "apiKey": "synthetic-secret"}
	query := codebloomHook(t, plugin, "buildQueryRequest", queryCtx)
	assert.Equal(t, "https://ycapi.invalid/api/v1/model-runtime/tasks/native-legacy", query["url"])
	final := codebloomHook(t, plugin, "parseTaskResult", queryCtx, map[string]any{"task_id": "native-legacy", "status": "completed", "is_final": true, "outputs": []any{"https://cdn.invalid/old.png"}})
	value, err := plugin.Engine.Call(t.Context(), "listArtifacts", map[string]any{"status": "SUCCESS", "state": final["state"]})
	require.NoError(t, err)
	artifacts := value.([]any)
	require.Len(t, artifacts, 1)
	assert.Equal(t, "image", codebloomObject(t, artifacts[0])["key"])
	v2 := ycapiV2FixtureContext()
	v2["model"] = model.ID
	private := v2["mediaGenerationV2"].(map[string]any)
	request := private["nativeRequest"].(map[string]any)
	request["model_id"] = model.UpstreamID
	facts := private["usageFacts"].(map[string]any)
	facts["spec"], facts["resolution"], facts["quality"], facts["aspect_ratio"] = model.Offers[0].ID, "", "pro", "1:1"
	result := codebloomHook(t, plugin, "extractUsage", v2)
	assert.Equal(t, model.Offers[0].ID, result["spec"], "Host-selected old offer identity must not be overwritten by the sentinel")
}

func TestYCAPIRollingParameterSourcesSeparateFactoryAndExplicitArtifact(t *testing.T) {
	factory, err := builtinplugins.Source("ycapi")
	require.NoError(t, err)
	current, err := builtinplugins.CurrentMediaSource()
	require.NoError(t, err)
	again, err := builtinplugins.CurrentMediaSource()
	require.NoError(t, err)
	assert.Equal(t, current, again, "the review/upload source digest is deterministic")
	require.NotEqual(t, factory, current)
	readContracts := func(source string) []ycapi.MediaContract {
		start := "globalThis.ycapiMediaContracts = "
		i := strings.Index(source, start)
		require.GreaterOrEqual(t, i, 0)
		value := source[i+len(start):]
		end := strings.Index(value, ";\n")
		require.Greater(t, end, 0)
		var contracts []ycapi.MediaContract
		require.NoError(t, common.Unmarshal([]byte(value[:end]), &contracts))
		return contracts
	}
	previous, err := ycapi.PreviousMediaContracts()
	require.NoError(t, err)
	latest, err := ycapi.MediaContracts()
	require.NoError(t, err)
	factoryContracts := readContracts(factory)
	require.Len(t, factoryContracts, len(previous))
	for i, contract := range previous {
		assert.Equal(t, ycapi.MediaContractSHA256(contract), ycapi.MediaContractSHA256(factoryContracts[i]), "factory remains the released protocol baseline")
	}
	producerContracts := readContracts(current)
	require.Len(t, producerContracts, len(latest))
	for i, contract := range latest {
		// Only the private billing-menu fields may differ; public execution
		// contracts, assets, count and maxima remain the original Go snapshot.
		for _, name := range []string{"resolution", "quality", "mode", "aspect_ratio", "size"} {
			if field, ok := contract.Parameters[name]; ok {
				producerContracts[i].Parameters[name] = field
			} else {
				delete(producerContracts[i].Parameters, name)
			}
		}
		assert.Equal(t, ycapi.MediaContractSHA256(contract), ycapi.MediaContractSHA256(producerContracts[i]))
	}
	latestAgain, err := ycapi.MediaContracts()
	require.NoError(t, err)
	assert.Equal(t, latest, latestAgain, "producer menu union never mutates the execution registry")
	factoryRegistry, artifactRegistry := jsplugin.NewRegistry(), jsplugin.NewRegistry()
	factoryPlugin, err := factoryRegistry.RegisterFactory(factory, jsplugin.Options{Key: "ycapi"})
	require.NoError(t, err)
	artifactPlugin, err := artifactRegistry.RegisterFactory(current, jsplugin.Options{Key: "ycapi"})
	require.NoError(t, err)
	assert.Equal(t, "1.0.6", factoryPlugin.Meta.Version)
	assert.Equal(t, "1.0.10", artifactPlugin.Meta.Version)
	assert.Equal(t, factoryPlugin.Meta.Models, artifactPlugin.Meta.Models)
	assert.NotEqual(t, factoryPlugin.SourceHash, artifactPlugin.SourceHash)
	// These are isolated registries only. Neither generation replaces the live
	// host registry or activates/upload a database plugin version.
	for _, plugin := range []*jsplugin.LoadedPlugin{factoryPlugin, artifactPlugin} {
		schema, _ := plugin.Meta.UsageForModels("ycapi-seedance-2-5")
		assert.NotEmpty(t, schema)
	}
	// New billing metadata accepts both an old legitimate tier and a new
	// legitimate value while Go's exact contracts still enforce their own sets.
	oldByID := map[string]ycapi.MediaContract{}
	for _, contract := range previous {
		oldByID[contract.ID] = contract
	}
	for _, tc := range []struct {
		id, field, value string
		newAllowed       bool
	}{
		{"ycapi-veo-3.1", "quality", "快速", false},
		{"ycapi-seedance-2-5", "resolution", "4k", true},
	} {
		contract, ok := ycapi.LookupMediaContract(tc.id)
		require.True(t, ok)
		params := map[string]any{"prompt": "Synthetic billing vocabulary only", "mode": "text-to-video", "duration": "5", "resolution": "720p", "quality": "标准", "aspect_ratio": "16:9", "count": float64(1)}
		if tc.id == "ycapi-veo-3.1" {
			params["duration"] = "8"
		}
		params[tc.field] = tc.value
		_, oldErr := ycapi.ValidateMediaContractParamsFor(oldByID[tc.id], params, nil)
		_, newErr := ycapi.ValidateMediaContractParamsFor(contract, params, nil)
		if tc.newAllowed {
			assert.Error(t, oldErr)
			assert.NoError(t, newErr)
		} else {
			assert.NoError(t, oldErr)
			assert.Error(t, newErr)
		}
		schema, _ := artifactPlugin.Meta.UsageForModels(tc.id)
		facts := map[string]any{}
		for name, field := range schema {
			if len(field.Enum) > 0 {
				facts[name] = field.Enum[0]
			} else if field.Type == "boolean" {
				facts[name] = false
			} else {
				facts[name] = float64(0)
			}
		}
		for _, name := range []string{"resolution", "quality", "mode", "aspect_ratio"} {
			facts[name] = params[name]
		}
		seconds := float64(5)
		if tc.id == "ycapi-veo-3.1" {
			seconds = 8
		}
		facts["seconds"], facts["output_count"], facts["total_output_seconds"], facts["spec"], facts["intent"] = seconds, float64(1), seconds, "media-v2", "text"
		ctx := map[string]any{"model": tc.id, "mediaGenerationV2": map[string]any{"kind": "video", "retailCny": "0.1", "usageFacts": facts,
			"nativeRequest": map[string]any{"model_id": contract.NativeID, "modality": "video", "params": params, "lane_id": "synthetic-lane", "client_request_id": "synthetic-original-work"}}}
		result := codebloomHook(t, artifactPlugin, "extractUsage", ctx)
		assert.Equal(t, tc.value, result[tc.field])
	}
	// All shared legacy source entries (including the live16) keep exactly
	// their old approved offer normalization. Private menu union grants no
	// extra legacy quantity or specification.
	legacy, err := ycapi.Models()
	require.NoError(t, err)
	shared := 0
	for _, model := range legacy {
		if _, known := oldByID[model.ID]; !known || len(model.Offers) == 0 {
			continue
		}
		shared++
		body := maps.Clone(model.Offers[0].Params)
		delete(body, "mode")
		delete(body, "thinking_level")
		body["model"], body["prompt"] = model.ID, "Synthetic legacy compatibility"
		ctx := map[string]any{"model": model.ID, "requestBody": body}
		before, err := factoryPlugin.Engine.Call(t.Context(), "extractUsage", ctx)
		require.NoError(t, err, model.ID)
		after, err := artifactPlugin.Engine.Call(t.Context(), "extractUsage", ctx)
		require.NoError(t, err, model.ID)
		assert.Equal(t, before, after, model.ID)
		invalid := maps.Clone(body)
		invalid["count"] = float64(2)
		_, err = artifactPlugin.Engine.Call(t.Context(), "extractUsage", map[string]any{"model": model.ID, "requestBody": invalid})
		assert.Error(t, err, model.ID)
	}
	assert.GreaterOrEqual(t, shared, 16)
	assert.True(t, slices.Contains(artifactPlugin.Meta.Models, "ycapi-seedance-2-5"))
}
