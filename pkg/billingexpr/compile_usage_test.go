package billingexpr_test

import (
	"testing"

	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/stretchr/testify/assert"
)

func TestUsedUsageKeysExtractsLiteralCallsAndSkipsDynamicArguments(t *testing.T) {
	expression := `tier("base", u(" seconds ") * 0.4 + (u("clips") > 0 ? u("clips") * 0.1 : 0)) + (u(header("usage-key")) == nil ? 0 : 0)`

	keys := billingexpr.UsedUsageKeys(expression)

	assert.Equal(t, map[string]bool{"seconds": true, "clips": true}, keys)
}

func TestMayReadUsageKeyRejectsUnprovenIndependence(t *testing.T) {
	const key = "vendor_credits"
	assert.True(t, billingexpr.MayReadUsageKey(`tier("base", u(" vendor_credits ") * 0.1)`, key))
	assert.True(t, billingexpr.MayReadUsageKey(`tier("base", u(header("usage-key")) * 0.1)`, key))
	assert.True(t, billingexpr.MayReadUsageKey(`tier("broken",`, key))
	assert.False(t, billingexpr.MayReadUsageKey(`tier("base", u("seconds") * 0.1)`, key))
}

func TestUsedUsageKeysReturnsNilForEmptyOrInvalidExpressions(t *testing.T) {
	assert.Nil(t, billingexpr.UsedUsageKeys(""))
	assert.Nil(t, billingexpr.UsedUsageKeys(`tier("broken",`))
}
