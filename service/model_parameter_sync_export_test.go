package service

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/stretchr/testify/require"
)

// Optional local export of the same pure review helper, never an apply path.
// Inputs are model definitions only: no users, sessions, tasks or database copy.
func TestModelParameterSyncLocalReviewExport(t *testing.T) {
	inputPath := os.Getenv("YUNSHU_PARAMETER_REVIEW_INPUT")
	if inputPath == "" {
		t.Skip("explicit local model-definition review input not supplied")
	}
	oldPath, outputPath := os.Getenv("YUNSHU_PARAMETER_PREVIOUS_CONTRACT"), os.Getenv("YUNSHU_PARAMETER_REVIEW_OUTPUT")
	require.NotEmpty(t, oldPath)
	require.NotEmpty(t, outputPath)
	raw, err := os.ReadFile(inputPath)
	require.NoError(t, err)
	var input struct {
		Sequence  int64 `json:"sequence"`
		Published map[string]struct {
			Definition json.RawMessage `json:"definition"`
		} `json:"published"`
	}
	require.NoError(t, common.Unmarshal(raw, &input))
	previousRaw, err := os.ReadFile(oldPath)
	require.NoError(t, err)
	var previous struct {
		Models []ycapi.MediaContract `json:"models"`
	}
	require.NoError(t, common.Unmarshal(previousRaw, &previous))
	current, err := ycapi.MediaContracts()
	require.NoError(t, err)
	definitions := map[string]json.RawMessage{}
	for name, record := range input.Published {
		definitions[name] = record.Definition
	}
	plan, err := ReviewModelParameterSync(ModelParameterSyncReviewInput{Definitions: definitions, PreviousContracts: previous.Models, SourceContracts: current})
	require.NoError(t, err)
	require.False(t, plan.Executable)
	require.Len(t, plan.Entries, len(definitions))
	// This is a projection-helper fixture, not a controller or account catalog.
	// Unavailable source models retain identity but are not new-work entries.
	catalog := []map[string]any{}
	for _, contract := range current {
		if !contract.Available {
			continue
		}
		schema, ok := ycapi.MediaContractSchema(contract.ID)
		require.True(t, ok, contract.ID)
		fields, err := mediaGenerationCatalogAssetFields(contract, schema)
		require.NoError(t, err)
		intents := mediaGenerationCatalogIntents(contract.Kind, ycapi.MediaContractIntents(contract), fields)
		entry := mediaGenerationCatalogEntry(model.ModelConfiguration{ModelName: contract.ID, DisplayName: contract.Name}, contract,
			mediaGenerationContractSHA(contract), schema, fields, intents, nil)
		require.NotNil(t, entry)
		catalog = append(catalog, entry)
	}
	output := map[string]any{"schema_version": 1, "fixture_kind": "actual-Go-pure-parameter-and-review-helper-not-HTTP-controller-or-live-catalog", "production_sequence_reviewed": input.Sequence,
		"review_only": true, "executable": false, "execution_qualified": false, "new_quote": 0, "provider_post": 0, "wallet_mutations": 0,
		"input_sha256": MediaGenerationDigest(json.RawMessage(raw)), "plan": plan,
		"success": true, "data": map[string]any{"models": catalog, "capabilities": MediaGenerationCatalogCapabilities(DefaultMediaGenerationMaxUploadBytes)}}
	encoded, err := common.Marshal(output)
	require.NoError(t, err)
	file, err := os.OpenFile(outputPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	require.NoError(t, err)
	_, err = file.Write(encoded)
	closeErr := file.Close()
	require.NoError(t, err)
	require.NoError(t, closeErr)
	t.Logf("local source/config review: entries=%d projected=%d bytes=%d; no production actions", len(plan.Entries), len(catalog), len(encoded))
}
