package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func parameterSyncTestContract(t *testing.T, duration, refs, extra string) ycapi.MediaContract {
	t.Helper()
	var contract ycapi.MediaContract
	require.NoError(t, common.Unmarshal([]byte(fmt.Sprintf(`{"id":"ycapi-sync-review-fixture","native_id":"sync-review-fixture","kind":"video","name":"Local synthetic review fixture","available":true,"param_schema":{"mode":{"type":"enum","enum":["text-to-video","image-to-video"],"default":"text-to-video"},"duration":%s,"reference_images":{"type":"upload","max_items":%s}%s}}`, duration, refs, extra)), &contract))
	return contract
}

func parameterSyncTestDefinition(t *testing.T, contract ycapi.MediaContract) json.RawMessage {
	t.Helper()
	return json.RawMessage(fmt.Sprintf(`{"model_name":"%s","kind":"video","display_name":"Keep this name","enabled":true,"routes":[{"channel_id":31,"group":"product","upstream_model":"the-original-model","enabled":true}],"context_window":123456,"max_output_tokens":65432,"default_output_tokens":3210,"budget_field":"max_tokens","pricing":{"billing_setting.billing_mode":"tiered_expr","billing_setting.billing_expr":"original expression","exact_integer":9007199254740993},"cost_rules":[{"original_cost":"0.1234567890123456789"}],"parameters":{"type":"object","properties":{"seconds":{"type":"integer","const":30}}},"source":"original publication evidence","future_extension":{"exact_integer":9007199254740995,"keep":[true,"original"]},"media_execution":{"schema_version":1,"lane_policy":"reviewed_model_scheduler","parameter_policy":"reviewed_contract","contract_sha256":"%s","qualification_sha256":"%s","checked_at":"2026-11-29","parameters":{"type":"object","properties":{"duration":{"type":"string","default":"30","enum":["5","30"]},"reference_images":{"type":"array","maxItems":2,"items":{"type":"string"}},"disabled_future_control":false}},"batch_policy":{"schema_version":1,"policy":"reviewed_native_whole_order","contract_sha256":"%s","qualification_sha256":"%s","evidence_sha256":"%s","max_count":20,"future_batch_metadata":{"retain":true}},"retail_policy":{"policy":"reviewed_official_rate","contract_sha256":"%s","qualification_sha256":"%s","rate_rules":[{"original":"0.45"}]},"price_examples":{"contract_sha256":"%s","qualification_sha256":"%s","metadata_sha256":"%s","rows":[{"parameters":{"duration":"30"},"quote_response_sha256":"%s"}]},"unknown_execution_extension":{"original":true}}}`,
		contract.ID, mediaGenerationContractSHA(contract), strings.Repeat("a", 64), mediaGenerationContractSHA(contract), strings.Repeat("a", 64), strings.Repeat("b", 64), mediaGenerationContractSHA(contract), strings.Repeat("a", 64), mediaGenerationContractSHA(contract), strings.Repeat("a", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)))
}

func parameterSyncTestFields(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, common.Unmarshal(raw, &fields))
	return fields
}

func parameterSyncTestCompact(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var compact bytes.Buffer
	require.NoError(t, json.Compact(&compact, raw))
	return compact.String()
}

func parameterSyncTestIssues(entry ModelParameterSyncReviewEntry, code string) []ModelParameterSyncIssue {
	var result []ModelParameterSyncIssue
	for _, issue := range entry.Issues {
		if issue.Code == code {
			result = append(result, issue)
		}
	}
	return result
}

func TestModelParameterSyncReviewOnlyChangesContractBindingAndKeepsEvidence(t *testing.T) {
	old := parameterSyncTestContract(t, `{"type":"enum","enum":["5","30"],"default":"30"}`, "2", "")
	next := parameterSyncTestContract(t, `{"type":"enum","enum":["5","30"],"default":"30"}`, "3", `,"new_boolean":{"type":"bool","default":false}`)
	definition := parameterSyncTestDefinition(t, old)
	before := append(json.RawMessage(nil), definition...)
	in := ModelParameterSyncReviewInput{Definitions: map[string]json.RawMessage{old.ID: definition}, PreviousContracts: []ycapi.MediaContract{old}, SourceContracts: []ycapi.MediaContract{next}}
	plan, err := ReviewModelParameterSync(in)
	require.NoError(t, err)
	assert.True(t, plan.ReviewOnly)
	assert.False(t, plan.Executable)
	assert.True(t, plan.AcceptedTasksUnchanged)
	require.Len(t, plan.Entries, 1)
	entry := plan.Entries[0]
	require.Len(t, entry.Changes, 1)
	assert.Equal(t, "media_execution.contract_sha256", entry.Changes[0].Path)
	assert.Equal(t, "not_reviewed_by_this_plan", entry.PaidQualification)
	assert.Len(t, parameterSyncTestIssues(entry, "historical_evidence_binding_stale"), 3)
	assert.Len(t, parameterSyncTestIssues(entry, "historical_qualification_not_rebound"), 1)
	assert.Equal(t, before, definition, "the caller's original document is never edited")
	original := parameterSyncTestFields(t, definition)
	candidate := parameterSyncTestFields(t, entry.CandidateDefinition)
	for name, originalValue := range original {
		if name != "media_execution" {
			assert.Equal(t, parameterSyncTestCompact(t, originalValue), parameterSyncTestCompact(t, candidate[name]), name)
		}
	}
	previousExecution := parameterSyncTestFields(t, original["media_execution"])
	nextExecution := parameterSyncTestFields(t, candidate["media_execution"])
	for name, originalValue := range previousExecution {
		if name != "contract_sha256" {
			assert.Equal(t, parameterSyncTestCompact(t, originalValue), parameterSyncTestCompact(t, nextExecution[name]), name)
		}
	}
	assert.Equal(t, mediaGenerationContractSHA(next), parameterSyncString(nextExecution["contract_sha256"]))
	assert.Contains(t, string(entry.CandidateDefinition), "9007199254740993", "financial/config JSON is not decoded through float64")
	assert.Contains(t, string(entry.CandidateDefinition), "9007199254740995", "unknown future JSON keeps its exact integer")
	second, err := ReviewModelParameterSync(in)
	require.NoError(t, err)
	assert.Equal(t, plan, second, "the review does not depend on time, settings, DB state or provider calls")
}

func TestModelParameterSyncReviewPreservesExplicitThirtySecondsAndReferences(t *testing.T) {
	old := parameterSyncTestContract(t, `{"type":"enum","enum":["5","30"],"default":"30"}`, "2", "")
	next := parameterSyncTestContract(t, `{"type":"enum","enum":["5","15"],"default":"5"}`, "1", "")
	selection := ModelParameterSyncSelection{ID: "existing-draft", ModelName: old.ID, Parameters: map[string]any{"mode": "image-to-video", "duration": "30", "reference_images": []any{"owned-asset-a", "owned-asset-b"}}}
	originalSelection := MediaGenerationDigest(selection)
	plan, err := ReviewModelParameterSync(ModelParameterSyncReviewInput{Definitions: map[string]json.RawMessage{old.ID: parameterSyncTestDefinition(t, old)}, PreviousContracts: []ycapi.MediaContract{old}, SourceContracts: []ycapi.MediaContract{next}, Selections: []ModelParameterSyncSelection{selection}})
	require.NoError(t, err)
	entry := plan.Entries[0]
	require.Len(t, entry.Selections, 1)
	assert.Equal(t, originalSelection, MediaGenerationDigest(entry.Selections[0]))
	assert.Equal(t, originalSelection, MediaGenerationDigest(selection))
	assert.Equal(t, "30", entry.Selections[0].Parameters["duration"])
	assert.Len(t, entry.Selections[0].Parameters["reference_images"], 2)
	assert.Len(t, parameterSyncTestIssues(entry, "selection_invalid"), 2)
	assert.Len(t, parameterSyncTestIssues(entry, "previous_default_invalid"), 1)
	assert.Len(t, parameterSyncTestIssues(entry, "previous_choice_invalid"), 1)
	assert.Len(t, parameterSyncTestIssues(entry, "previous_reference_limit_exceeds_source"), 1)
	assert.Len(t, parameterSyncTestIssues(entry, "configured_reference_limit_exceeds_source"), 1)
	assert.Len(t, parameterSyncTestIssues(entry, "configured_choice_invalid"), 1)
	assert.Len(t, parameterSyncTestIssues(entry, "configured_value_invalid"), 1)
	assert.Contains(t, string(entry.CandidateDefinition), `"default":"30"`, "the original configured default remains explicit for migration")
	entry.Selections[0].Parameters["duration"] = "15"
	assert.Equal(t, "30", selection.Parameters["duration"], "even consumer edits to the detached plan cannot rewrite a saved draft")
}

func TestModelParameterSyncReviewDoesNotApplyNewDefaultsOrGrantMissingBinding(t *testing.T) {
	old := parameterSyncTestContract(t, `{"type":"enum","enum":["5","30"],"default":"30"}`, "2", "")
	next := parameterSyncTestContract(t, `{"type":"enum","enum":["5","30"],"default":"5"}`, "2", `,"watermark":{"type":"bool","default":true}`)
	definition := json.RawMessage(`{"model_name":"ycapi-sync-review-fixture","kind":"video","enabled":true,"parameters":null}`)
	selection := ModelParameterSyncSelection{ID: "selected-before-refresh", ModelName: old.ID, Parameters: map[string]any{"duration": "30"}}
	plan, err := ReviewModelParameterSync(ModelParameterSyncReviewInput{Definitions: map[string]json.RawMessage{old.ID: definition}, PreviousContracts: []ycapi.MediaContract{old}, SourceContracts: []ycapi.MediaContract{next}, Selections: []ModelParameterSyncSelection{selection}})
	require.NoError(t, err)
	entry := plan.Entries[0]
	assert.Empty(t, entry.Changes)
	assert.Len(t, parameterSyncTestIssues(entry, "execution_binding_missing"), 1)
	assert.Len(t, parameterSyncTestIssues(entry, "incomplete_definition_projection"), 1)
	assert.Len(t, parameterSyncTestIssues(entry, "previous_default_changed"), 1)
	assert.Empty(t, parameterSyncTestIssues(entry, "selection_invalid"), "an explicitly selected 30 remains legal even after the source default changes")
	assert.NotContains(t, entry.Selections[0].Parameters, "watermark")
	assert.NotContains(t, parameterSyncTestFields(t, entry.CandidateDefinition), "media_execution")
}

func TestModelParameterSyncReviewSourceRemovalRetainsOriginalSelections(t *testing.T) {
	old := parameterSyncTestContract(t, `{"type":"enum","enum":["5","30"],"default":"30"}`, "2", "")
	selection := ModelParameterSyncSelection{ID: "keep-draft", ModelName: old.ID, Parameters: map[string]any{"duration": "30", "reference_images": []any{"owned-original"}}}
	definition := parameterSyncTestDefinition(t, old)
	plan, err := ReviewModelParameterSync(ModelParameterSyncReviewInput{Definitions: map[string]json.RawMessage{old.ID: definition}, PreviousContracts: []ycapi.MediaContract{old}, Selections: []ModelParameterSyncSelection{selection}})
	require.NoError(t, err)
	entry := plan.Entries[0]
	assert.Empty(t, entry.Changes)
	assert.Len(t, parameterSyncTestIssues(entry, "source_contract_missing"), 1)
	assert.Equal(t, MediaGenerationDigest(selection), MediaGenerationDigest(entry.Selections[0]))
	assert.Equal(t, definition, entry.CandidateDefinition, "a no-change plan retains the complete original JSON bytes")
}

func TestModelParameterSyncReviewLeavesNonNativeProductsUnchanged(t *testing.T) {
	definitions := map[string]json.RawMessage{
		"ys-gpt-image-2.5": json.RawMessage(`{"model_name":"ys-gpt-image-2.5","parameters":{"properties":{"reference_images":{"type":"array","maxItems":0}}}}`),
		"ys-gpt-6.3-astra": json.RawMessage(`{"model_name":"ys-gpt-6.3-astra","parameters":null}`),
		"yunshu-flash":     json.RawMessage(`{"model_name":"yunshu-flash","parameters":null}`),
	}
	before := MediaGenerationDigest(definitions)
	plan, err := ReviewModelParameterSync(ModelParameterSyncReviewInput{Definitions: definitions})
	require.NoError(t, err)
	assert.Empty(t, plan.Entries)
	assert.Equal(t, []string{"ys-gpt-6.3-astra", "ys-gpt-image-2.5", "yunshu-flash"}, plan.UnchangedModels)
	assert.Equal(t, before, MediaGenerationDigest(definitions))
	assert.False(t, plan.Executable)
}

func TestModelParameterSyncReviewMultiEnumCandidatesAreSingleSelections(t *testing.T) {
	totalChoices := 0
	for _, tc := range []struct {
		model, field string
		choices      int
	}{
		{"ycapi-grok-imagine-1.5", "voices", 26},
		{"ycapi-grok-imagine-1-5-7tu-special", "voices", 26},
		{"ycapi-muse-video", "skill_preset", 17},
	} {
		t.Run(tc.model, func(t *testing.T) {
			old, ok := ycapi.LookupMediaContract(tc.model)
			require.True(t, ok)
			originalDigest := MediaGenerationDigest(old)
			originalField := old.Parameters[tc.field]
			require.Equal(t, "multi_enum", originalField.Type)
			require.Len(t, originalField.Enum, tc.choices)
			totalChoices += len(originalField.Enum)
			clone := func(contract ycapi.MediaContract) ycapi.MediaContract {
				raw, err := common.Marshal(contract)
				require.NoError(t, err)
				var detached ycapi.MediaContract
				require.NoError(t, common.Unmarshal(raw, &detached))
				return detached
			}
			// A metadata-only change must exercise the source-change loop while
			// leaving every existing multi-select candidate legal.
			next := clone(old)
			field := next.Parameters[tc.field]
			field.Native["description"] = "Synthetic metadata-only review drift; choices unchanged"
			next.Parameters[tc.field] = field
			entry := ModelParameterSyncReviewEntry{}
			parameterSyncSourceChanges(old, next, &entry)
			require.Len(t, parameterSyncTestIssues(entry, "source_constraints_changed"), 1)
			assert.Empty(t, parameterSyncTestIssues(entry, "previous_choice_invalid"), "scalar enum declarations describe legal one-element selections")
			controls, err := common.Marshal(map[string]any{"properties": map[string]any{tc.field: map[string]any{"type": "array", "enum": originalField.Enum}}})
			require.NoError(t, err)
			configured := ModelParameterSyncReviewEntry{}
			parameterSyncNativeControls(controls, next, &configured)
			assert.Empty(t, parameterSyncTestIssues(configured, "configured_choice_invalid"))

			removed := originalField.Enum[0]
			narrowed := clone(next)
			field = narrowed.Parameters[tc.field]
			field.Enum = append([]any(nil), field.Enum[1:]...)
			field.Native["enum"] = field.Enum
			narrowed.Parameters[tc.field] = field
			invalidSource := ModelParameterSyncReviewEntry{}
			parameterSyncSourceChanges(old, narrowed, &invalidSource)
			removedSource := parameterSyncTestIssues(invalidSource, "previous_choice_invalid")
			require.Len(t, removedSource, 1, "only the actually removed candidate needs migration")
			assert.Equal(t, MediaGenerationDigest(removed), MediaGenerationDigest(removedSource[0].Original))
			assert.True(t, removedSource[0].MigrationRequired)
			invalidConfigured := ModelParameterSyncReviewEntry{}
			parameterSyncNativeControls(controls, narrowed, &invalidConfigured)
			removedConfigured := parameterSyncTestIssues(invalidConfigured, "configured_choice_invalid")
			require.Len(t, removedConfigured, 1)
			assert.Equal(t, MediaGenerationDigest(removed), MediaGenerationDigest(removedConfigured[0].Original))
			assert.True(t, removedConfigured[0].MigrationRequired)

			// Wrapping is limited to declaration review. A complete saved scalar
			// must remain an error, never silently become a selected array.
			scalar := ModelParameterSyncSelection{ID: "saved-scalar", ModelName: old.ID, Parameters: map[string]any{tc.field: removed}}
			scalarDigest := MediaGenerationDigest(scalar)
			invalidSelection := ModelParameterSyncReviewEntry{}
			parameterSyncSelection(next, scalar, &invalidSelection)
			require.Len(t, parameterSyncTestIssues(invalidSelection, "selection_invalid"), 1)
			assert.Equal(t, scalarDigest, MediaGenerationDigest(scalar))
			array := ModelParameterSyncSelection{ID: "saved-array", ModelName: old.ID, Parameters: map[string]any{tc.field: []any{removed}}}
			validSelection := ModelParameterSyncReviewEntry{}
			parameterSyncSelection(next, array, &validSelection)
			assert.Empty(t, parameterSyncTestIssues(validSelection, "selection_invalid"))
			removedSelection := ModelParameterSyncReviewEntry{}
			parameterSyncSelection(narrowed, array, &removedSelection)
			require.Len(t, parameterSyncTestIssues(removedSelection, "selection_invalid"), 1)
			assert.Equal(t, originalDigest, MediaGenerationDigest(old), "real embedded declarations are never edited by the synthetic review cases")
		})
	}
	require.Equal(t, 69, totalChoices)
}
