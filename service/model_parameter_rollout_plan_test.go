package service

import (
	"slices"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func parameterRolloutTestSnapshot(t *testing.T, id string) model.ModelConfigurationSnapshot {
	t.Helper()
	previous, err := ycapi.PreviousMediaContracts()
	require.NoError(t, err)
	var source ycapi.MediaContract
	for _, contract := range previous {
		if contract.ID == id {
			source = contract
		}
	}
	require.NotEmpty(t, source.ID)
	definition := model.ModelConfiguration{ModelName: id, DisplayName: "Local parameter review", Kind: source.Kind, Enabled: true, Source: "Original source must remain unchanged", Routes: []model.ModelConfigurationRoute{{ChannelID: 46, Group: "product", UpstreamModel: id, Enabled: true}}, Pricing: model.PricingValues{"original_unknown_extension": "unchanged"}, Parameters: map[string]any{"legacy_extension": "retained"}, MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LanePolicy: "reviewed_model_scheduler", LegacyPolicy: "native_only", ParameterPolicy: "reviewed_contract", ContractSHA256: ycapi.MediaContractSHA256(source), QualificationSHA256: strings.Repeat("a", 64), CheckedAt: "2026-11-29", Intents: ycapi.MediaContractIntents(source)}}
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(definition))
	return model.ModelConfigurationSnapshot{SchemaVersion: 1, Revision: strings.Repeat("b", 64), Entries: []model.ModelConfigurationEntry{{ModelName: id, BaseVersion: strings.Repeat("c", 64), Definition: definition, Published: &model.PublishedModelConfiguration{Version: "original", Definition: definition}}}}
}

func parameterRolloutTestProducer() ModelParameterRolloutProducer {
	return ModelParameterRolloutProducer{CurrentSHA256: strings.Repeat("d", 64), RequiredSHA256: strings.Repeat("d", 64), Usage: map[string]map[string]jsplugin.UsageFieldSchema{}}
}

func TestModelParameterRolloutPreservesPricesRoutesAndReusesOnlyExactDraft(t *testing.T) {
	snapshot := parameterRolloutTestSnapshot(t, "ycapi-wan-3-0")
	before := MediaGenerationDigest(snapshot)
	plan, err := BuildModelParameterRolloutPlan(snapshot, parameterRolloutTestProducer(), ModelParameterRolloutUsageEvidence{}, "2026-12-18")
	require.NoError(t, err)
	require.True(t, plan.Ready)
	require.Len(t, plan.Entries, 1)
	entry := plan.Entries[0]
	assert.Equal(t, "update_parameters", entry.Action)
	assert.NotEqual(t, snapshot.Entries[0].Definition.MediaExecution.ContractSHA256, entry.Definition.MediaExecution.ContractSHA256)
	assert.False(t, entry.Review.PaidGeneration)
	assert.False(t, entry.Review.NewSupplierQuote)
	assert.Equal(t, before, MediaGenerationDigest(snapshot))
	copy := entry.Definition
	copy.MediaExecution = snapshot.Entries[0].Definition.MediaExecution
	assert.Equal(t, snapshot.Entries[0].Definition, copy)

	snapshot.Entries[0].Draft = &model.ModelConfigurationDraft{BaseVersion: entry.BaseVersion, RouteVersion: strings.Repeat("e", 64), Definition: entry.Definition}
	reused, err := BuildModelParameterRolloutPlan(snapshot, parameterRolloutTestProducer(), ModelParameterRolloutUsageEvidence{}, "2026-12-18")
	require.NoError(t, err)
	require.True(t, reused.Ready)
	assert.Equal(t, "reusable", reused.Entries[0].DraftState)
	assert.Equal(t, plan.ReviewSHA256, reused.ReviewSHA256)
	snapshot.Entries[0].Draft.BaseVersion = "other-version"
	conflict, err := BuildModelParameterRolloutPlan(snapshot, parameterRolloutTestProducer(), ModelParameterRolloutUsageEvidence{}, "2026-12-18")
	require.NoError(t, err)
	assert.False(t, conflict.Ready)
	require.Len(t, conflict.Blocked, 1)
	assert.Equal(t, "existing_draft_conflict", conflict.Blocked[0].Code)

	snapshot.Entries[0].Draft = nil
	snapshot.Entries[0].Definition = entry.Definition
	snapshot.Entries[0].Published.Definition = entry.Definition
	completed, err := BuildModelParameterRolloutPlan(snapshot, parameterRolloutTestProducer(), ModelParameterRolloutUsageEvidence{}, "2026-12-18")
	require.NoError(t, err)
	assert.Empty(t, completed.Entries, "a lost publication response cannot create another synchronization")
}

func TestModelParameterRolloutUnavailableDeclarationKeepsOldEvidenceAndDisablesOnlyNewRequests(t *testing.T) {
	snapshot := parameterRolloutTestSnapshot(t, "ycapi-magi-2-special")
	plan, err := BuildModelParameterRolloutPlan(snapshot, parameterRolloutTestProducer(), ModelParameterRolloutUsageEvidence{}, "2026-12-18")
	require.NoError(t, err)
	require.Len(t, plan.Entries, 1)
	entry := plan.Entries[0]
	assert.Equal(t, "disable_unavailable", entry.Action)
	assert.False(t, entry.Definition.Enabled)
	assert.Equal(t, snapshot.Entries[0].Definition.MediaExecution, entry.Definition.MediaExecution)
	assert.Equal(t, snapshot.Entries[0].Definition.Source, entry.Definition.Source)
	snapshot.Entries[0].Definition.Enabled = false
	reused, err := BuildModelParameterRolloutPlan(snapshot, parameterRolloutTestProducer(), ModelParameterRolloutUsageEvidence{}, "2026-12-18")
	require.NoError(t, err)
	assert.Empty(t, reused.Entries)
}

func TestModelParameterRolloutRejectsUnknownBindingsAndMissingCurrentProducer(t *testing.T) {
	snapshot := parameterRolloutTestSnapshot(t, "ycapi-wan-3-0")
	snapshot.Entries[0].Definition.MediaExecution.ContractSHA256 = strings.Repeat("f", 64)
	plan, err := BuildModelParameterRolloutPlan(snapshot, parameterRolloutTestProducer(), ModelParameterRolloutUsageEvidence{}, "2026-12-18")
	require.NoError(t, err)
	assert.False(t, plan.Ready)
	assert.Empty(t, plan.Entries)
	assert.Equal(t, "source_binding_unknown", plan.Blocked[0].Code)
	producer := parameterRolloutTestProducer()
	producer.CurrentSHA256 = ""
	plan, err = BuildModelParameterRolloutPlan(parameterRolloutTestSnapshot(t, "ycapi-wan-3-0"), producer, ModelParameterRolloutUsageEvidence{}, "2026-12-18")
	require.NoError(t, err)
	assert.False(t, plan.Ready)
}

func TestModelParameterRolloutBatchNarrowingNeverExpandsExistingQuantity(t *testing.T) {
	old, ok := ycapi.LookupMediaContract("ycapi-veo-3-1-manju-special")
	require.True(t, ok)
	// Use the real declaration for both sides, and only remove a mode from a
	// prior audited set. The function cannot grant any new mode or max_count.
	policy := &model.ModelMediaBatchPolicy{Policy: "reviewed_native_whole_order", MaxCount: 2, Meter: "output_count", AdmissionUnit: "native_operation", DurationBasis: "unmetered", OutputContract: "ordered_unique_media_payloads_v1", Modes: []string{"text-to-video", "first-frame"}}
	require.NoError(t, reviewParameterRolloutBatch(policy, old, old))
	assert.Equal(t, []string{"first-frame"}, policy.Modes)
	assert.Equal(t, 2, policy.MaxCount)
	policy.MaxCount = 100
	assert.Error(t, reviewParameterRolloutBatch(policy, old, old))
}

func TestModelParameterRolloutRestoresDeclaredVideoExtensionThroughNormalReview(t *testing.T) {
	for _, tc := range []struct {
		name, id, oldSHA string
		restored         bool
	}{
		{"explicitly reenabled source-video mode", "ycapi-grok-imagine-video", "93a672043cfef5f8294c9103fa0c099f0f1a8626eab2e4c2c57be0a4722d4c29", true},
		{"declared source-video role does not expand the old binding", "ycapi-muse-video", "5dd1e28bfe20440dc4704fde2fecffabe6108e9d8c5ec6d27851723c28255ddd", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, ok := ycapi.ResolveMediaContract(tc.id, tc.oldSHA)
			require.True(t, ok)
			current, ok := ycapi.LookupMediaContract(tc.id)
			require.True(t, ok)
			snapshot := parameterRolloutTestSnapshot(t, tc.id)
			definition := &snapshot.Entries[0].Definition
			expression := `tier("native", u("vendor_credits") * 1.2 / 7.3)`
			definition.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expression}
			definition.MediaExecution.ContractSHA256 = tc.oldSHA
			// A normal reviewed binding omitted transform/extend while unavailable.
			// Do not pre-add the new capability in this fixture or its candidate.
			definition.MediaExecution.Intents = []string{"text", "reference", "frames"}
			definition.MediaExecution.BatchPolicy = &model.ModelMediaBatchPolicy{SchemaVersion: 1, Policy: "reviewed_native_whole_order", MaxCount: 2,
				Meter: "output_count", Modes: []string{"text-to-video", "first-frame", "reference"}, AdmissionUnit: "native_operation", DurationBasis: "unmetered",
				OutputContract: "ordered_unique_media_payloads_v1", ExpressionSHA256: billingexpr.ExprHashString(expression), ContractSHA256: tc.oldSHA,
				QualificationSHA256: definition.MediaExecution.QualificationSHA256, EvidenceSHA256: strings.Repeat("e", 64), CheckedAt: "2026-12-19"}
			require.NoError(t, model.ValidateModelMediaExecutionConfiguration(*definition))
			snapshot.Entries[0].Published.Definition = *definition
			before := MediaGenerationDigest(snapshot)
			plan, err := BuildModelParameterRolloutPlan(snapshot, parameterRolloutTestProducer(), ModelParameterRolloutUsageEvidence{}, "2026-12-20")
			require.NoError(t, err)
			require.True(t, plan.Ready)
			require.Len(t, plan.Entries, 1)
			candidate := plan.Entries[0].Definition
			assert.Equal(t, tc.restored, slices.Contains(candidate.MediaExecution.Intents, "transform"))
			assert.Equal(t, tc.restored, slices.Contains(candidate.MediaExecution.BatchPolicy.Modes, "extend"))
			assert.Equal(t, 2, candidate.MediaExecution.BatchPolicy.MaxCount, "a restored mode never enlarges the existing quantity")
			assert.Equal(t, before, MediaGenerationDigest(snapshot), "review must not mutate the original binding or selected parameters")
			copy := candidate
			copy.MediaExecution = definition.MediaExecution
			assert.Equal(t, *definition, copy, "prices, routes, legacy selections and all non-media fields remain exact")
			if !tc.restored {
				require.NoError(t, ycapi.ValidateMediaParameterConditions(old, map[string]any{"mode": "extend"}))
				require.Equal(t, "upload", current.Parameters["videos"].Type)
				require.NoError(t, ycapi.ValidateMediaParameterConditions(current, map[string]any{"mode": "extend"}))
				assert.False(t, reviewParameterRolloutRestoresExtension(old, current), "a declared source role without the exact unavailable-to-available transition cannot authorize omitted transform or batch extend")
			}
			snapshot.Entries[0].Draft = &model.ModelConfigurationDraft{BaseVersion: plan.Entries[0].BaseVersion, RouteVersion: strings.Repeat("f", 64), Definition: candidate}
			reused, err := BuildModelParameterRolloutPlan(snapshot, parameterRolloutTestProducer(), ModelParameterRolloutUsageEvidence{}, "2026-12-20")
			require.NoError(t, err)
			require.True(t, reused.Ready)
			assert.Equal(t, "reusable", reused.Entries[0].DraftState)
			assert.Equal(t, plan.ReviewSHA256, reused.ReviewSHA256, "lost draft acknowledgement does not authorize a different proposal")
		})
	}
}

func TestModelParameterRolloutExtensionRestorationRequiresExactAvailabilityTransition(t *testing.T) {
	old, ok := ycapi.ResolveMediaContract("ycapi-grok-imagine-video", "93a672043cfef5f8294c9103fa0c099f0f1a8626eab2e4c2c57be0a4722d4c29")
	require.True(t, ok)
	current, ok := ycapi.LookupMediaContract(old.ID)
	require.True(t, ok)
	assert.True(t, reviewParameterRolloutRestoresExtension(old, current))
	assert.False(t, reviewParameterRolloutRestoresExtension(current, current), "a deliberately omitted but already available mode is not restored")
	for _, tc := range []struct {
		name   string
		change func(*ycapi.MediaContract)
	}{
		{"different identity", func(contract *ycapi.MediaContract) { contract.NativeID = "different-source" }},
		{"model unavailable", func(contract *ycapi.MediaContract) { contract.Available = false }},
		{"missing video role", func(contract *ycapi.MediaContract) { delete(contract.Parameters, "videos") }},
		{"video role is not upload", func(contract *ycapi.MediaContract) {
			field := contract.Parameters["videos"]
			field.Type = "string"
			contract.Parameters["videos"] = field
		}},
		{"zero video capacity", func(contract *ycapi.MediaContract) {
			field := contract.Parameters["videos"]
			field.MaxItemsByMode["extend"] = 0
			contract.Parameters["videos"] = field
		}},
		{"still unavailable", func(contract *ycapi.MediaContract) {
			field := contract.Parameters["mode"]
			for index := range field.Options {
				if field.Options[index].Value == "extend" {
					value := false
					field.Options[index].Available = &value
				}
			}
			contract.Parameters["mode"] = field
		}},
		{"conditional mode not inferred", func(contract *ycapi.MediaContract) {
			field := contract.Parameters["mode"]
			for index := range field.Options {
				if field.Options[index].Value == "extend" {
					field.Options[index].AvailableWhen = map[string][]any{"quality": {"unreviewed"}}
				}
			}
			contract.Parameters["mode"] = field
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := common.Marshal(current)
			require.NoError(t, err)
			var changed ycapi.MediaContract
			require.NoError(t, common.Unmarshal(raw, &changed))
			tc.change(&changed)
			assert.False(t, reviewParameterRolloutRestoresExtension(old, changed))
		})
	}
}

func TestModelParameterRolloutHistoricalPriceExampleRequiresExactOldMetadataAndUnchangedMeter(t *testing.T) {
	snapshot := parameterRolloutTestSnapshot(t, "ycapi-wan-3-0")
	def := snapshot.Entries[0].Definition
	old, ok := model.ModelMediaExecutionContract(def)
	require.True(t, ok)
	current, ok := ycapi.LookupMediaContract(def.ModelName)
	require.True(t, ok)
	params := map[string]any{"mode": "text-to-video", "duration": "30", "resolution": "720p", "aspect_ratio": "16:9", "count": float64(1)}
	normalized, err := mediaGenerationReviewedSelection(old, params)
	require.NoError(t, err)
	facts := mediaGenerationUsage(old, normalized, nil, ycapi.MediaIntentText)
	facts["vendor_credits"] = float64(1)
	facts["output_count"] = float64(1)
	expression := `tier("native", u("vendor_credits") * 1.2 / 7.3)`
	def.Pricing["billing_setting.billing_mode"] = "tiered_expr"
	def.Pricing["billing_setting.billing_expr"] = expression
	schema := map[string]jsplugin.UsageFieldSchema{}
	for key, value := range facts {
		field := jsplugin.UsageFieldSchema{Type: "number", Unit: "count"}
		switch value.(type) {
		case string:
			field.Type, field.Unit = "string", ""
			field.Enum = []string{value.(string)}
		case bool:
			field.Type, field.Unit = "boolean", ""
		}
		schema[key] = field
	}
	row := model.ModelMediaPriceExample{ID: "original", Parameters: params, UsageFacts: facts, BillingUnit: "per_call", Quantity: 1, QuoteRequestSHA256: strings.Repeat("a", 64), QuoteResponseSHA256: strings.Repeat("b", 64)}
	wrapper := &model.ModelMediaPriceExamples{SchemaVersion: 1, ContractSHA256: ycapi.MediaContractSHA256(old), QualificationSHA256: def.MediaExecution.QualificationSHA256, ExpressionSHA256: billingexpr.ExprHashString(expression), MetadataSHA256: MediaGenerationPriceExampleMetadataSHA(def, schema), CostConversion: &model.ModelMediaPriceCostConversion{SchemaVersion: 1, Unit: "CREDIT", PerUSD: "7.2", CNYPerUSD: "7.3", BalanceEvidenceSHA256: strings.Repeat("e", 64)}}
	original := MediaGenerationDigest(row)
	assert.True(t, reviewParameterRolloutExample(def, old, current, wrapper, row, schema, schema))
	assert.Equal(t, original, MediaGenerationDigest(row))
	assert.False(t, reviewParameterRolloutExample(def, old, current, wrapper, row, nil, schema))
	var changed map[string]jsplugin.UsageFieldSchema
	raw, err := common.Marshal(schema)
	require.NoError(t, err)
	require.NoError(t, common.Unmarshal(raw, &changed))
	field := changed["seconds"]
	field.Unit = "credit"
	changed["seconds"] = field
	assert.False(t, reviewParameterRolloutExample(def, old, current, wrapper, row, schema, changed))
	row.MaterialQuantities = map[string]float64{"image_count": 1}
	assert.False(t, reviewParameterRolloutExample(def, old, current, wrapper, row, schema, schema))
}
