package service

import (
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/QuantumNous/new-api/plugins"
	"github.com/QuantumNous/new-api/setting/billing_setting"
)

// This is protocol metadata, not a credential or a database snapshot. Original
// price-example hashes must independently match it before any row is retained.
//
//go:embed model_parameter_rollout_previous_usage.json
var modelParameterPreviousUsageData []byte

type ModelParameterRolloutUsageEvidence struct {
	SchemaVersion        int                                             `json:"schema_version"`
	ProducerSourceSHA256 string                                          `json:"producer_source_sha256"`
	Models               map[string]map[string]jsplugin.UsageFieldSchema `json:"models"`
}

type ModelParameterRolloutProducer struct {
	CurrentSHA256  string                                          `json:"current_sha256"`
	RequiredSHA256 string                                          `json:"required_sha256"`
	Usage          map[string]map[string]jsplugin.UsageFieldSchema `json:"-"`
}

type ModelParameterRolloutEvidence struct {
	Policy                       string   `json:"policy"`
	CheckedAt                    string   `json:"checked_at"`
	PreviousContractSHA256       string   `json:"previous_contract_sha256"`
	CurrentContractSHA256        string   `json:"current_contract_sha256"`
	PreviousQualificationSHA256  string   `json:"previous_qualification_sha256"`
	PreviousBatchSHA256          string   `json:"previous_batch_sha256"`
	PreviousPriceExamplesSHA256  string   `json:"previous_price_examples_sha256"`
	PricingSHA256                string   `json:"pricing_sha256"`
	RoutesSHA256                 string   `json:"routes_sha256"`
	LegacyParametersSHA256       string   `json:"legacy_parameters_sha256"`
	ProducerSourceSHA256         string   `json:"producer_source_sha256"`
	PreviousProducerSourceSHA256 string   `json:"previous_producer_source_sha256"`
	RetainedHistoricalExampleIDs []string `json:"retained_historical_example_ids"`
	InapplicableExampleIDs       []string `json:"inapplicable_example_ids"`
	PaidGeneration               bool     `json:"paid_generation"`
	NewSupplierQuote             bool     `json:"new_supplier_quote"`
}

type ModelParameterRolloutEntry struct {
	ModelName       string                        `json:"model_name"`
	BaseVersion     string                        `json:"base_version"`
	Action          string                        `json:"action"`
	OriginalSHA256  string                        `json:"original_sha256"`
	CandidateSHA256 string                        `json:"candidate_sha256"`
	Definition      model.ModelConfiguration      `json:"definition"`
	Review          ModelParameterRolloutEvidence `json:"review"`
	DraftState      string                        `json:"draft_state"`
}

type ModelParameterRolloutIssue struct {
	ModelName string `json:"model_name"`
	Code      string `json:"code"`
	Detail    string `json:"detail,omitempty"`
}

type ModelParameterRolloutPlan struct {
	SchemaVersion int                           `json:"schema_version"`
	Revision      string                        `json:"revision"`
	ReviewSHA256  string                        `json:"review_sha256"`
	CheckedAt     string                        `json:"checked_at"`
	Producer      ModelParameterRolloutProducer `json:"producer"`
	Ready         bool                          `json:"ready"`
	Entries       []ModelParameterRolloutEntry  `json:"entries"`
	Unchanged     []string                      `json:"unchanged"`
	Blocked       []ModelParameterRolloutIssue  `json:"blocked"`
}

// CurrentModelParameterRolloutPlan is read-only. Drafts and publication still
// use the existing root/session/Origin/revision/route-CAS management endpoints.
func CurrentModelParameterRolloutPlan(snapshot model.ModelConfigurationSnapshot) (ModelParameterRolloutPlan, error) {
	source, err := plugins.CurrentMediaSource()
	if err != nil {
		return ModelParameterRolloutPlan{}, err
	}
	producer := ModelParameterRolloutProducer{RequiredSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(source))), Usage: map[string]map[string]jsplugin.UsageFieldSchema{}}
	if active, ok := jsplugin.DefaultRegistry.Get("ycapi"); ok {
		producer.CurrentSHA256 = active.SourceHash
		for _, entry := range snapshot.Entries {
			if schema, _ := active.Meta.UsageForModels(entry.ModelName); len(schema) > 0 {
				producer.Usage[entry.ModelName] = schema
			}
		}
	}
	var previous ModelParameterRolloutUsageEvidence
	if common.Unmarshal(modelParameterPreviousUsageData, &previous) != nil || previous.SchemaVersion != 1 || !validMediaReviewDigest(previous.ProducerSourceSHA256) {
		return ModelParameterRolloutPlan{}, errors.New("Invalid previous parameter usage evidence")
	}
	return BuildModelParameterRolloutPlan(snapshot, producer, previous, time.Now().In(time.FixedZone("Asia/Shanghai", 8*60*60)).Format("2006-01-02"))
}

// BuildModelParameterRolloutPlan makes a detached explicit review, never a
// grant inferred from a supplier schema. It retains prior evidence as history,
// narrows existing batch rights except for an explicitly reenabled, declared
// source-video extension, and never reprices or submits generation.
func BuildModelParameterRolloutPlan(snapshot model.ModelConfigurationSnapshot, producer ModelParameterRolloutProducer, previousUsage ModelParameterRolloutUsageEvidence, date string) (ModelParameterRolloutPlan, error) {
	plan := ModelParameterRolloutPlan{SchemaVersion: 1, Revision: snapshot.Revision, CheckedAt: date, Producer: producer, Entries: []ModelParameterRolloutEntry{}, Unchanged: []string{}, Blocked: []ModelParameterRolloutIssue{}}
	if parsed, err := time.Parse("2006-01-02", date); err != nil || parsed.Format("2006-01-02") != date || !validMediaReviewDigest(producer.RequiredSHA256) {
		return plan, errors.New("Invalid parameter review source")
	}
	plan.Ready = producer.CurrentSHA256 == producer.RequiredSHA256
	for _, entry := range snapshot.Entries {
		original := entry.Definition
		if entry.Published == nil || original.MediaExecution == nil {
			continue
		}
		current, known := ycapi.LookupMediaContract(entry.ModelName)
		if !known {
			continue
		}
		old, registered := model.ModelMediaExecutionContract(original)
		if !registered {
			plan.Blocked = append(plan.Blocked, ModelParameterRolloutIssue{entry.ModelName, "source_binding_unknown", ""})
			continue
		}
		if err := model.ValidateModelMediaExecutionConfiguration(original); err != nil {
			plan.Blocked = append(plan.Blocked, ModelParameterRolloutIssue{entry.ModelName, "execution_review_required", err.Error()})
			continue
		}
		if ycapi.MediaContractSHA256(old) == ycapi.MediaContractSHA256(current) || !current.Available && !original.Enabled {
			plan.Unchanged = append(plan.Unchanged, entry.ModelName)
			continue
		}
		if old.NativeID != current.NativeID || old.Kind != current.Kind || old.ID != current.ID || original.MediaExecution.ParameterPolicy != "reviewed_contract" {
			plan.Blocked = append(plan.Blocked, ModelParameterRolloutIssue{entry.ModelName, "source_identity_changed", ""})
			continue
		}
		raw, err := common.Marshal(original)
		if err != nil {
			return plan, err
		}
		var candidate model.ModelConfiguration
		if err := common.Unmarshal(raw, &candidate); err != nil {
			return plan, err
		}
		evidence := ModelParameterRolloutEvidence{Policy: "exact-native-parameter-review-v1", CheckedAt: date, PreviousContractSHA256: ycapi.MediaContractSHA256(old), CurrentContractSHA256: ycapi.MediaContractSHA256(current), PreviousQualificationSHA256: original.MediaExecution.QualificationSHA256,
			PreviousBatchSHA256: MediaGenerationDigest(original.MediaExecution.BatchPolicy), PreviousPriceExamplesSHA256: MediaGenerationDigest(original.MediaExecution.PriceExamples), PricingSHA256: MediaGenerationDigest(original.Pricing), RoutesSHA256: MediaGenerationDigest(original.Routes), LegacyParametersSHA256: MediaGenerationDigest(original.Parameters), ProducerSourceSHA256: producer.RequiredSHA256,
			PreviousProducerSourceSHA256: previousUsage.ProducerSourceSHA256, RetainedHistoricalExampleIDs: []string{}, InapplicableExampleIDs: []string{}}
		action := "update_parameters"
		if !current.Available {
			candidate.Enabled, action = false, "disable_unavailable"
		} else {
			execution := candidate.MediaExecution
			if execution.RetailPolicy != nil && execution.RetailPolicy.Policy != "disabled" {
				plan.Blocked = append(plan.Blocked, ModelParameterRolloutIssue{entry.ModelName, "execution_review_required", "retail_policy"})
				continue
			}
			execution.Intents = []string{}
			for _, intent := range original.MediaExecution.Intents {
				if slices.Contains(ycapi.MediaContractIntents(current), intent) {
					execution.Intents = append(execution.Intents, intent)
				}
			}
			if reviewParameterRolloutRestoresExtension(old, current) && !slices.Contains(execution.Intents, "transform") {
				execution.Intents = append(execution.Intents, "transform")
			}
			if err := reviewParameterRolloutBatch(execution.BatchPolicy, old, current); err != nil {
				plan.Blocked = append(plan.Blocked, ModelParameterRolloutIssue{entry.ModelName, "execution_review_required", err.Error()})
				continue
			}
			examples := &model.ModelMediaPriceExamples{SchemaVersion: 1, Rows: []model.ModelMediaPriceExample{}}
			if prior := execution.PriceExamples; prior != nil {
				previousSchema, currentSchema := previousUsage.Models[entry.ModelName], producer.Usage[entry.ModelName]
				for _, row := range prior.Rows {
					if reviewParameterRolloutExample(original, old, current, prior, row, previousSchema, currentSchema) {
						examples.Rows = append(examples.Rows, row)
						evidence.RetainedHistoricalExampleIDs = append(evidence.RetainedHistoricalExampleIDs, row.ID)
					} else {
						evidence.InapplicableExampleIDs = append(evidence.InapplicableExampleIDs, row.ID)
					}
				}
				if len(examples.Rows) > 0 {
					rows := examples.Rows
					*examples = *prior
					examples.Rows = rows
					examples.MetadataSHA256 = MediaGenerationPriceExampleMetadataSHA(candidate, currentSchema)
				}
			}
			execution.ContractSHA256, execution.CheckedAt = ycapi.MediaContractSHA256(current), date
			execution.QualificationSHA256 = MediaGenerationDigest(evidence)
			if batch := execution.BatchPolicy; batch != nil && batch.Policy != "disabled" {
				batch.ContractSHA256, batch.QualificationSHA256, batch.CheckedAt = execution.ContractSHA256, execution.QualificationSHA256, date
				batch.EvidenceSHA256 = MediaGenerationDigest([]any{evidence, batch.MaxCount, batch.Modes, batch.Meter, batch.AdmissionUnit, batch.DurationBasis, batch.OutputContract, batch.ExpressionSHA256})
			}
			if len(examples.Rows) > 0 {
				examples.ContractSHA256, examples.QualificationSHA256 = execution.ContractSHA256, execution.QualificationSHA256
			}
			execution.PriceExamples = examples
		}
		if err := model.ValidateModelMediaExecutionConfiguration(candidate); err != nil {
			plan.Blocked = append(plan.Blocked, ModelParameterRolloutIssue{entry.ModelName, "execution_review_required", err.Error()})
			continue
		}
		proposal := ModelParameterRolloutEntry{ModelName: entry.ModelName, BaseVersion: entry.BaseVersion, Action: action, OriginalSHA256: MediaGenerationDigest(original), CandidateSHA256: MediaGenerationDigest(candidate), Definition: candidate, Review: evidence, DraftState: "missing"}
		if entry.Draft != nil {
			if entry.Draft.BaseVersion != entry.BaseVersion || entry.Draft.RouteVersion == "" || MediaGenerationDigest(entry.Draft.Definition) != proposal.CandidateSHA256 {
				plan.Blocked = append(plan.Blocked, ModelParameterRolloutIssue{entry.ModelName, "existing_draft_conflict", ""})
			} else {
				proposal.DraftState = "reusable"
			}
		}
		plan.Entries = append(plan.Entries, proposal)
	}
	slices.SortFunc(plan.Entries, func(a, b ModelParameterRolloutEntry) int { return strings.Compare(a.ModelName, b.ModelName) })
	slices.Sort(plan.Unchanged)
	// Draft acknowledgements/global revision change after each normal save, but
	// do not create another review or authorize repeating an unknown write.
	identity := []any{date, producer.RequiredSHA256}
	for _, entry := range plan.Entries {
		identity = append(identity, []string{entry.ModelName, entry.BaseVersion, entry.OriginalSHA256, entry.CandidateSHA256})
	}
	plan.ReviewSHA256 = MediaGenerationDigest(identity)
	plan.Ready = plan.Ready && len(plan.Blocked) == 0
	return plan, nil
}

func reviewParameterRolloutBatch(policy *model.ModelMediaBatchPolicy, old, current ycapi.MediaContract) error {
	if policy == nil || policy.Policy == "disabled" {
		return nil
	}
	before, beforeOK := old.Parameters["count"]
	after, afterOK := current.Parameters["count"]
	if policy.Policy != "reviewed_native_whole_order" || !beforeOK || !afterOK || before.Maximum == nil || after.Maximum == nil || float64(policy.MaxCount) > *before.Maximum || float64(policy.MaxCount) > *after.Maximum || policy.Meter != "output_count" || policy.AdmissionUnit != "native_operation" || policy.DurationBasis != "unmetered" || policy.OutputContract != "ordered_unique_media_payloads_v1" {
		return errors.New("batch_policy")
	}
	modes := []string{}
	for _, value := range policy.Modes {
		for _, option := range current.Parameters["mode"].Options {
			if option.Value == value && option.Available != nil && !*option.Available {
				value = ""
				break
			}
		}
		if value != "" && slices.Contains(old.Parameters["mode"].Enum, any(value)) && slices.Contains(current.Parameters["mode"].Enum, any(value)) {
			modes = append(modes, value)
		}
	}
	if reviewParameterRolloutRestoresExtension(old, current) && !slices.Contains(modes, "extend") {
		modes = append(modes, "extend")
	}
	if _, hasMode := current.Parameters["mode"]; hasMode && len(modes) == 0 {
		return errors.New("batch_modes")
	}
	policy.Modes = modes
	return nil
}

// A declaration that was explicitly unavailable may regain its original
// source-video operation through the normal explicit administrator review.
// An omitted administrator mode, a new enum, an undeclared video role, or a
// parameter-condition hold is not authorization to expand an execution binding.
func reviewParameterRolloutRestoresExtension(old, current ycapi.MediaContract) bool {
	if old.ID != current.ID || old.NativeID != current.NativeID || old.Kind != "video" || current.Kind != "video" || !current.Available {
		return false
	}
	before, after := old.Parameters["mode"], current.Parameters["mode"]
	if before.Type != "enum" || after.Type != "enum" || !slices.Contains(before.Enum, any("extend")) || !slices.Contains(after.Enum, any("extend")) || len(after.AvailableWhen) != 0 {
		return false
	}
	disabledBefore := false
	for _, option := range before.Options {
		if option.Value == "extend" && option.Available != nil && !*option.Available {
			disabledBefore = true
		}
	}
	if !disabledBefore {
		return false
	}
	for _, option := range after.Options {
		if option.Value != "extend" || option.Available != nil && !*option.Available || len(option.AvailableWhen) != 0 || option.RefMinVideos == nil || *option.RefMinVideos < 1 {
			continue
		}
		videos, declared := current.Parameters["videos"]
		if !declared || videos.Type != "upload" || videos.MaxItems == nil || *videos.MaxItems < *option.RefMinVideos || len(videos.AvailableWhen) != 0 {
			return false
		}
		if maximum, limited := videos.MaxItemsByMode["extend"]; limited && maximum < *option.RefMinVideos {
			return false
		}
		return slices.Contains(ycapi.MediaContractIntents(current), "transform") && ycapi.ValidateMediaParameterConditions(current, map[string]any{"mode": "extend"}) == nil
	}
	return false
}

func reviewParameterRolloutExample(def model.ModelConfiguration, old, current ycapi.MediaContract, wrapper *model.ModelMediaPriceExamples, row model.ModelMediaPriceExample, previous, active map[string]jsplugin.UsageFieldSchema) bool {
	expression, _ := def.Pricing["billing_setting.billing_expr"].(string)
	if variants, ok := def.Pricing[billing_setting.PluginBillingExprOption].(map[string]any); ok {
		if override, ok := variants["ycapi"].(string); ok {
			expression = override
		}
	}
	if wrapper.SchemaVersion != 1 || wrapper.ContractSHA256 != ycapi.MediaContractSHA256(old) || wrapper.QualificationSHA256 != def.MediaExecution.QualificationSHA256 || expression == "" || wrapper.ExpressionSHA256 != billingexpr.ExprHashString(expression) || wrapper.CostConversion == nil || model.ValidateModelMediaPriceCostConversion(wrapper.CostConversion) != nil || len(previous) == 0 || len(previous) != len(active) || wrapper.MetadataSHA256 != MediaGenerationPriceExampleMetadataSHA(def, previous) || !mediaGenerationPriceExampleFacts(row, previous) || !mediaGenerationPriceExampleFacts(row, active) {
		return false
	}
	for key, field := range previous {
		if next, ok := active[key]; !ok || next.Type != field.Type || next.Unit != field.Unit {
			return false
		}
	}
	for _, value := range row.MaterialQuantities {
		if value != 0 {
			return false // Counts alone cannot prove original MIME/duration/dimension constraints.
		}
	}
	for name, next := range current.Parameters {
		before, exists := old.Parameters[name]
		if _, explicit := row.Parameters[name]; !explicit && (!exists && next.HasDefault || before.HasDefault != next.HasDefault || next.HasDefault && MediaGenerationDigest(before.Default) != MediaGenerationDigest(next.Default)) {
			return false
		}
	}
	before, err := mediaGenerationReviewedSelection(old, row.Parameters)
	if err != nil {
		return false
	}
	after, err := mediaGenerationReviewedSelection(current, row.Parameters)
	if err != nil || !mediaGenerationPriceExampleSelection(current, row.Parameters) || validateMediaGenerationControls(current, mediaGenerationNativeControls(def), after) != nil {
		return false
	}
	// Both are the existing native meter, with no asset metadata invented. Cost
	// and quote hashes remain the original dated evidence, not a fresh estimate.
	return MediaGenerationDigest(mediaGenerationUsage(old, before, nil, ycapi.MediaIntentText)) == MediaGenerationDigest(mediaGenerationUsage(current, after, nil, ycapi.MediaIntentText))
}
