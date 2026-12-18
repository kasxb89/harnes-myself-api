package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/ycapi"
)

// ModelParameterSyncReviewInput contains local review inputs only. Definitions
// should be complete published definition JSON, not a catalog projection. Raw
// JSON preserves private tariffs, cost evidence, unknown extensions and numbers
// that cannot be represented by float64. No database or current option is read.
type ModelParameterSyncReviewInput struct {
	Definitions       map[string]json.RawMessage    `json:"definitions"`
	PreviousContracts []ycapi.MediaContract         `json:"previous_contracts"`
	SourceContracts   []ycapi.MediaContract         `json:"source_contracts"`
	Selections        []ModelParameterSyncSelection `json:"selections"`
}

type ModelParameterSyncSelection struct {
	ID         string         `json:"id"`
	ModelName  string         `json:"model_name"`
	Parameters map[string]any `json:"parameters"`
}

// This is deliberately not a publish request or an execution qualification.
// Candidate definitions contain only a proposed execution-contract binding;
// preserved old policy/evidence bindings can make them invalid to publish.
type ModelParameterSyncReviewPlan struct {
	SchemaVersion          int                             `json:"schema_version"`
	ReviewOnly             bool                            `json:"review_only"`
	Executable             bool                            `json:"executable"`
	AcceptedTasksUnchanged bool                            `json:"accepted_tasks_unchanged"`
	Entries                []ModelParameterSyncReviewEntry `json:"entries"`
	UnchangedModels        []string                        `json:"unchanged_models"`
}

type ModelParameterSyncReviewEntry struct {
	ModelName              string                        `json:"model_name"`
	OriginalSHA256         string                        `json:"original_sha256"`
	CandidateSHA256        string                        `json:"candidate_sha256"`
	PreviousContractSHA256 string                        `json:"previous_contract_sha256"`
	SourceContractSHA256   string                        `json:"source_contract_sha256"`
	CandidateDefinition    json.RawMessage               `json:"candidate_definition"`
	Changes                []ModelParameterSyncChange    `json:"changes"`
	Issues                 []ModelParameterSyncIssue     `json:"issues"`
	Selections             []ModelParameterSyncSelection `json:"selections"`
	PaidQualification      string                        `json:"paid_qualification"`
	Publishable            bool                          `json:"publishable"`
}

type ModelParameterSyncChange struct {
	Path   string          `json:"path"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
}

// MigrationRequired means the original explicit/default/menu value needs a
// visible decision. A review issue is never permission to replace that value.
type ModelParameterSyncIssue struct {
	Path              string          `json:"path"`
	Code              string          `json:"code"`
	Original          json.RawMessage `json:"original,omitempty"`
	Message           string          `json:"message"`
	MigrationRequired bool            `json:"migration_required"`
}

// ReviewModelParameterSync creates a detached, deterministic local plan. It
// never saves configuration, changes availability, refreshes qualification,
// rewrites a selection, touches accepted tasks, or performs a provider request.
// Non-native products (including CodeBloom and official Flash) are unchanged.
func ReviewModelParameterSync(in ModelParameterSyncReviewInput) (ModelParameterSyncReviewPlan, error) {
	plan := ModelParameterSyncReviewPlan{SchemaVersion: 1, ReviewOnly: true, Executable: false, AcceptedTasksUnchanged: true,
		Entries: []ModelParameterSyncReviewEntry{}, UnchangedModels: []string{}}
	previous, err := parameterSyncContracts(in.PreviousContracts)
	if err != nil {
		return plan, err
	}
	source, err := parameterSyncContracts(in.SourceContracts)
	if err != nil {
		return plan, err
	}
	names := slices.Sorted(maps.Keys(in.Definitions))
	for _, name := range names {
		contract, native := source[name]
		if !native {
			if _, wasNative := previous[name]; !wasNative {
				plan.UnchangedModels = append(plan.UnchangedModels, name)
				continue
			}
		}
		original := in.Definitions[name]
		var definition map[string]json.RawMessage
		if common.Unmarshal(original, &definition) != nil || definition == nil || parameterSyncString(definition["model_name"]) != name {
			return plan, fmt.Errorf("invalid local published definition for %s", name)
		}
		entry := ModelParameterSyncReviewEntry{ModelName: name, OriginalSHA256: MediaGenerationDigest(json.RawMessage(original)),
			Changes: []ModelParameterSyncChange{}, Issues: []ModelParameterSyncIssue{}, Selections: []ModelParameterSyncSelection{}, PaidQualification: "not_reviewed_by_this_plan"}
		if native {
			entry.SourceContractSHA256 = mediaGenerationContractSHA(contract)
		}
		issue := func(path, code, message string, value any, migration bool) {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path, code, message, value, migration))
		}
		var execution map[string]json.RawMessage
		_ = common.Unmarshal(definition["media_execution"], &execution)
		if execution != nil {
			entry.PreviousContractSHA256 = parameterSyncString(execution["contract_sha256"])
		}
		if _, present := definition["pricing"]; !present {
			issue("pricing", "incomplete_definition_projection", "A parameter-only projection cannot authorize a complete configuration publication", nil, false)
		}
		old, hasPrevious := previous[name]
		for _, selection := range in.Selections {
			if selection.ModelName != name {
				continue
			}
			raw, marshalErr := common.Marshal(selection)
			var detached ModelParameterSyncSelection
			if marshalErr != nil || common.Unmarshal(raw, &detached) != nil {
				return plan, errors.New("saved selections must contain finite JSON values")
			}
			entry.Selections = append(entry.Selections, detached)
		}
		if hasPrevious && entry.PreviousContractSHA256 != "" && entry.PreviousContractSHA256 != mediaGenerationContractSHA(old) {
			issue("media_execution.contract_sha256", "previous_source_binding_mismatch", "The supplied previous contract does not match the stored binding; retain the discrepancy for review", entry.PreviousContractSHA256, false)
		}
		switch {
		case !native:
			issue("model_name", "source_contract_missing", "Keep the original product and selections; the new source contract is absent", name, true)
		case contract.Kind != parameterSyncString(definition["kind"]) || hasPrevious && (old.NativeID != contract.NativeID || old.Kind != contract.Kind):
			issue("model_name", "source_identity_changed", "A changed native identity requires a separate explicit migration", name, true)
		default:
			if !contract.Available {
				issue("available", "source_contract_unavailable", "The source declaration is unavailable; preserve explicit selections without submitting them", false, true)
			}
			if execution == nil {
				issue("media_execution", "execution_binding_missing", "Do not invent an execution grant from a source declaration", nil, false)
			} else if entry.PreviousContractSHA256 != entry.SourceContractSHA256 {
				before := append(json.RawMessage(nil), execution["contract_sha256"]...)
				after, _ := common.Marshal(entry.SourceContractSHA256)
				execution["contract_sha256"] = after
				definition["media_execution"], _ = common.Marshal(execution)
				entry.Changes = append(entry.Changes, ModelParameterSyncChange{Path: "media_execution.contract_sha256", Before: before, After: after})
				issue("media_execution.qualification_sha256", "historical_qualification_not_rebound", "The old qualification and date remain historical; a new contract needs an explicit source/configuration review, not invented paid verification", json.RawMessage(execution["qualification_sha256"]), false)
				for _, field := range []string{"batch_policy", "retail_policy", "price_examples"} {
					var evidence map[string]json.RawMessage
					if common.Unmarshal(execution[field], &evidence) == nil && evidence != nil && parameterSyncString(evidence["contract_sha256"]) != "" && parameterSyncString(evidence["contract_sha256"]) != entry.SourceContractSHA256 {
						issue("media_execution."+field, "historical_evidence_binding_stale", "Preserve the complete original evidence; do not relabel its contract, qualification, metadata, tariff or quote hashes", json.RawMessage(execution[field]), false)
					}
				}
			}
			if hasPrevious {
				parameterSyncSourceChanges(old, contract, &entry)
			} else {
				issue("source_contract", "previous_source_missing", "A complete previous contract is needed to review removed defaults and choices", nil, false)
			}
			parameterSyncNativeControls(execution["parameters"], contract, &entry)
			for _, selection := range entry.Selections {
				parameterSyncSelection(contract, selection, &entry)
			}
		}
		if len(entry.Changes) == 0 {
			entry.CandidateDefinition = append(json.RawMessage(nil), original...)
		} else {
			entry.CandidateDefinition, err = common.Marshal(definition)
			if err != nil {
				return plan, err
			}
		}
		entry.CandidateSHA256 = MediaGenerationDigest(entry.CandidateDefinition)
		slices.SortFunc(entry.Issues, func(a, b ModelParameterSyncIssue) int {
			if path := strings.Compare(a.Path, b.Path); path != 0 {
				return path
			}
			if code := strings.Compare(a.Code, b.Code); code != 0 {
				return code
			}
			return strings.Compare(string(a.Original), string(b.Original))
		})
		plan.Entries = append(plan.Entries, entry)
	}
	return plan, nil
}

func parameterSyncContracts(contracts []ycapi.MediaContract) (map[string]ycapi.MediaContract, error) {
	result := map[string]ycapi.MediaContract{}
	for _, contract := range contracts {
		if !strings.HasPrefix(contract.ID, "ycapi-") || contract.NativeID == "" || !slices.Contains([]string{"image", "video"}, contract.Kind) {
			return nil, errors.New("invalid local source contract identity")
		}
		if _, duplicate := result[contract.ID]; duplicate {
			return nil, errors.New("duplicate local source contract identity")
		}
		result[contract.ID] = contract
	}
	return result, nil
}

func parameterSyncString(raw json.RawMessage) string {
	var value string
	_ = common.Unmarshal(raw, &value)
	return value
}

func parameterSyncIssue(path, code, message string, value any, migration bool) ModelParameterSyncIssue {
	var raw json.RawMessage
	if value != nil {
		raw, _ = common.Marshal(value)
	}
	return ModelParameterSyncIssue{Path: path, Code: code, Original: raw, Message: message, MigrationRequired: migration}
}

func parameterSyncSourceChanges(old, next ycapi.MediaContract, entry *ModelParameterSyncReviewEntry) {
	for _, name := range slices.Sorted(maps.Keys(old.Parameters)) {
		before := old.Parameters[name]
		after, exists := next.Parameters[name]
		path := "source_contract.param_schema." + name
		if !exists {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path, "field_removed", "Retain stored values and obtain a visible migration decision; never drop this field", before.Native, true))
			continue
		}
		if reflect.DeepEqual(before.Native, after.Native) {
			continue
		}
		entry.Issues = append(entry.Issues, parameterSyncIssue(path, "source_constraints_changed", "Review the exact changed declaration; this plan does not qualify assets or supplier execution", before.Native, false))
		if before.Maximum != nil && after.Maximum != nil && *before.Maximum > *after.Maximum {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path+".max", "previous_maximum_exceeds_source", "Do not clamp explicit values to the new maximum", *before.Maximum, true))
		}
		if before.Minimum != nil && after.Minimum != nil && *before.Minimum < *after.Minimum {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path+".min", "previous_minimum_below_source", "Do not raise explicit values to the new minimum", *before.Minimum, true))
		}
		if before.MaxItems != nil && after.MaxItems != nil && *before.MaxItems > *after.MaxItems {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path+".max_items", "previous_reference_limit_exceeds_source", "Do not truncate existing selected references to the new source ceiling", *before.MaxItems, true))
		}
		if before.HasDefault && (!after.HasDefault || !reflect.DeepEqual(before.Default, after.Default)) {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path+".default", "previous_default_changed", "Keep an already selected value explicit; do not silently apply the new source default", before.Default, true))
		}
		if before.HasDefault && parameterSyncValueError(after, before.Default, nil) != nil {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path+".default", "previous_default_invalid", "The old default is no longer legal and must not be replaced silently", before.Default, true))
		}
		for _, value := range before.Enum {
			candidate := value
			if after.Type == "multi_enum" {
				candidate = []any{value} // One menu candidate, not a complete saved selection.
			}
			if parameterSyncValueError(after, candidate, nil) != nil {
				entry.Issues = append(entry.Issues, parameterSyncIssue(path+".enum", "previous_choice_invalid", "An existing explicit choice is no longer legal; no alternative is selected", value, true))
			}
		}
	}
}

func parameterSyncNativeControls(raw json.RawMessage, contract ycapi.MediaContract, entry *ModelParameterSyncReviewEntry) {
	var controls struct {
		Properties map[string]any `json:"properties"`
	}
	if common.Unmarshal(raw, &controls) != nil {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(controls.Properties)) {
		control, typed := controls.Properties[name].(map[string]any)
		if !typed {
			continue // An explicit disabled field is preserved, never enabled here.
		}
		field, exists := contract.Parameters[name]
		path := "media_execution.parameters.properties." + name
		if !exists {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path, "native_control_removed", "Preserve this configured control pending an explicit migration", control, true))
			continue
		}
		if configured, present := control["type"]; present && configured != parameterSyncJSONType(field.Type) {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path+".type", "configured_type_changed", "Review the old control type without coercing its explicit values", configured, true))
		}
		for _, key := range []string{"default", "const"} {
			if value, present := control[key]; present && parameterSyncValueError(field, value, nil) != nil {
				entry.Issues = append(entry.Issues, parameterSyncIssue(path+"."+key, "configured_value_invalid", "Do not replace the configured value with a source default", value, true))
			}
		}
		for _, value := range parameterSyncArray(control["enum"]) {
			candidate := value
			if field.Type == "multi_enum" {
				candidate = []any{value} // Keep complete saved selections on the array-only path.
			}
			if parameterSyncValueError(field, candidate, nil) != nil {
				entry.Issues = append(entry.Issues, parameterSyncIssue(path+".enum", "configured_choice_invalid", "Do not drop or substitute an explicit configured choice", value, true))
			}
		}
		if maximum, ok := control["maxItems"].(float64); ok && field.MaxItems != nil && maximum > float64(*field.MaxItems) {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path+".maxItems", "configured_reference_limit_exceeds_source", "Keep the old reference ceiling visible for migration; never truncate selected references", maximum, true))
		}
		if maximum, ok := control["maximum"].(float64); ok && field.Maximum != nil && maximum > *field.Maximum {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path+".maximum", "configured_maximum_exceeds_source", "Do not clamp values selected under the old configured ceiling", maximum, true))
		}
		if minimum, ok := control["minimum"].(float64); ok && field.Minimum != nil && minimum < *field.Minimum {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path+".minimum", "configured_minimum_below_source", "Do not raise values selected under the old configured floor", minimum, true))
		}
	}
}

func parameterSyncSelection(contract ycapi.MediaContract, selection ModelParameterSyncSelection, entry *ModelParameterSyncReviewEntry) {
	// Effective defaults are used only for checking dependencies. The returned
	// selection is the original detached object, without adding/removing values.
	effective := map[string]any{}
	for name, field := range contract.Parameters {
		if field.HasDefault && len(field.AvailableWhen) == 0 {
			effective[name] = field.Default
		}
	}
	maps.Copy(effective, selection.Parameters)
	for name, field := range contract.Parameters {
		if _, present := effective[name]; !present && field.HasDefault && parameterSyncAvailable(field.AvailableWhen, effective) {
			effective[name] = field.Default
		}
	}
	for _, name := range slices.Sorted(maps.Keys(selection.Parameters)) {
		value := selection.Parameters[name]
		field, exists := contract.Parameters[name]
		path := "selections." + selection.ID + ".parameters." + name
		if !exists {
			if name == "prompt" || name == "negative_prompt" {
				continue // Prompt policy is checked below; no content is synthesized.
			}
			entry.Issues = append(entry.Issues, parameterSyncIssue(path, "selection_field_not_declared", "The original selection is preserved and requires explicit migration", value, true))
			continue
		}
		if err := parameterSyncValueError(field, value, effective); err != nil {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path, "selection_invalid", err.Error()+"; the original value is preserved", value, true))
		}
		if field.Type == "upload" {
			entry.Issues = append(entry.Issues, parameterSyncIssue(path, "asset_metadata_not_reviewed", "Reference identity/count is preserved; byte, duration, MIME and media relationships still require normal validation", nil, false))
		}
	}
	if err := ycapi.ValidateMediaParameterConditions(contract, effective); err != nil {
		entry.Issues = append(entry.Issues, parameterSyncIssue("selections."+selection.ID+".parameters", "selection_condition_invalid", err.Error()+"; do not rewrite the selection", selection.Parameters, true))
	}
}

// This deliberately checks declaration-local choices only. It is not a new
// generation validator: assets, complete mode relationships and runtime batch
// admission remain the responsibility of the existing normal validation path.
func parameterSyncValueError(field ycapi.MediaParameter, value any, values map[string]any) error {
	if values != nil && !parameterSyncAvailable(field.AvailableWhen, values) {
		return errors.New("field is unavailable for the selected controls")
	}
	if field.Type == "upload" {
		refs := parameterSyncArray(value)
		if text, ok := value.(string); ok {
			refs = []any{text}
		}
		if refs == nil {
			return errors.New("reference selection must remain a string or array")
		}
		maximum := int(^uint(0) >> 1)
		if field.MaxItems != nil {
			maximum = *field.MaxItems
		}
		for key, limits := range map[string]map[string]int{"mode": field.MaxItemsByMode, "quality": field.MaxItemsByQuality} {
			if selected, ok := values[key].(string); ok {
				if limit, bounded := limits[selected]; bounded {
					maximum = min(maximum, limit)
				}
			}
		}
		if len(refs) > maximum {
			return errors.New("selected reference count exceeds the new source limit")
		}
		for _, ref := range refs {
			if text, ok := ref.(string); !ok || strings.TrimSpace(text) == "" {
				return errors.New("selected references must remain nonempty strings")
			}
		}
		return nil
	}
	switch field.Type {
	case "int":
		number, ok := value.(float64)
		if !ok || math.IsNaN(number) || math.IsInf(number, 0) || math.Trunc(number) != number ||
			field.Minimum != nil && number < *field.Minimum || field.Maximum != nil && number > *field.Maximum {
			return errors.New("integer value is outside the new source declaration")
		}
	case "bool":
		if _, ok := value.(bool); !ok {
			return errors.New("boolean value is required by the new source declaration")
		}
	case "string", "enum":
		if _, ok := value.(string); !ok {
			return errors.New("string value is required by the new source declaration")
		}
	case "multi_enum":
		choices := parameterSyncArray(value)
		if choices == nil || field.MaxItems != nil && len(choices) > *field.MaxItems {
			return errors.New("choice array exceeds the new source declaration")
		}
	default:
		return errors.New("new source parameter type requires a separate review")
	}
	if field.Type == "enum" && !slices.ContainsFunc(field.Enum, func(allowed any) bool { return reflect.DeepEqual(allowed, value) }) {
		return errors.New("choice is outside the new source declaration")
	}
	if quality, ok := values["quality"].(string); ok {
		if allowed, constrained := field.EnumValuesByQuality[quality]; constrained && !slices.ContainsFunc(allowed, func(allowed any) bool { return reflect.DeepEqual(allowed, value) }) {
			return errors.New("choice is unavailable for the selected quality")
		}
	}
	choices := []any{value}
	if field.Type == "multi_enum" {
		choices = parameterSyncArray(value)
		for index, choice := range choices {
			if !slices.ContainsFunc(field.Enum, func(allowed any) bool { return reflect.DeepEqual(allowed, choice) }) {
				return errors.New("choice is outside the new source declaration")
			}
			if slices.ContainsFunc(choices[:index], func(previous any) bool { return reflect.DeepEqual(previous, choice) }) || len(choices) > 1 && slices.ContainsFunc(field.ExclusiveOptions, func(exclusive any) bool { return reflect.DeepEqual(exclusive, choice) }) {
				return errors.New("choice is duplicated or cannot be combined in the new source declaration")
			}
		}
	}
	for _, choice := range choices {
		for _, option := range field.Options {
			if reflect.DeepEqual(option.Value, choice) && (option.Available != nil && !*option.Available || values != nil && !parameterSyncAvailable(option.AvailableWhen, values)) {
				return errors.New("choice is unavailable in the new source declaration")
			}
		}
	}
	return nil
}

func parameterSyncJSONType(native string) string {
	if value := (map[string]string{"int": "integer", "bool": "boolean", "upload": "array", "multi_enum": "array"})[native]; value != "" {
		return value
	}
	return "string"
}

func parameterSyncAvailable(conditions map[string][]any, values map[string]any) bool {
	for name, allowed := range conditions {
		if !slices.ContainsFunc(allowed, func(value any) bool { return reflect.DeepEqual(value, values[name]) }) {
			return false
		}
	}
	return true
}

func parameterSyncArray(value any) []any {
	switch value := value.(type) {
	case []any:
		return value
	case []string:
		result := make([]any, 0, len(value))
		for _, item := range value {
			result = append(result, item)
		}
		return result
	}
	return nil
}
