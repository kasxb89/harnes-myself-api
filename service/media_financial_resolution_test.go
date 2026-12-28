package service

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFinancialResolutionVendorFieldsAreNotProof(t *testing.T) {
	original := map[string]any{
		"status": "UNKNOWN", "task_id": "task_original",
		"financial_resolution": map[string]any{"state": "refunded"},
		"data":                 []any{map[string]any{"financial_resolution": map[string]any{"refund_confirmed": true}, "keep": "original"}},
	}
	owned, err := SanitizeMediaProofFields(original)
	require.NoError(t, err)
	encoded, err := common.Marshal(owned)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "financial_resolution")
	assert.Contains(t, string(encoded), "original")
	assert.Contains(t, original, "financial_resolution", "sanitizing does not mutate the original stored response")
}
