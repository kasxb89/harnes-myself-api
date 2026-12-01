package common

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInitializeSystemStatusPublishesFreshCPUWindow(t *testing.T) {
	previous := GetSystemStatus()
	t.Cleanup(func() { latestSystemStatus.Store(previous) })
	for _, fresh := range []float64{18.5, 99.7} {
		t.Run(map[bool]string{true: "still_busy", false: "startup_finished"}[fresh > 90], func(t *testing.T) {
			initial := SystemStatus{CPUUsage: 87, MemoryUsage: 12, DiskUsage: 34}
			latestSystemStatus.Store(initial)
			calls := 0
			err := initializeSystemStatus(func(interval time.Duration, perCPU bool) ([]float64, error) {
				calls++
				assert.False(t, perCPU)
				assert.Equal(t, initial, GetSystemStatus(), "baseline must not be published as an admission sample")
				if calls == 1 {
					assert.Zero(t, interval)
					return []float64{99.7}, nil
				}
				require.Equal(t, 2, calls, "initialization must not retry sampling")
				assert.Positive(t, interval)
				assert.LessOrEqual(t, interval, 250*time.Millisecond, "initial measurement must stay bounded")
				return []float64{fresh}, nil
			}, true)
			require.NoError(t, err)
			assert.Equal(t, 2, calls)
			assert.Equal(t, fresh, GetSystemStatus().CPUUsage, "fresh high CPU must stay high")
		})
	}
}

func TestInitializeSystemStatusRejectsUnmeasuredCPU(t *testing.T) {
	previous := GetSystemStatus()
	t.Cleanup(func() { latestSystemStatus.Store(previous) })
	probeErr := errors.New("cpu sample unavailable")
	for _, tc := range []struct {
		name      string
		primeErr  error
		values    []float64
		sampleErr error
		calls     int
	}{
		{name: "baseline_error", primeErr: probeErr, calls: 1},
		{name: "sample_error", sampleErr: probeErr, calls: 2},
		{name: "empty_sample", calls: 2},
		{name: "nan", values: []float64{math.NaN()}, calls: 2},
		{name: "infinite", values: []float64{math.Inf(1)}, calls: 2},
		{name: "negative", values: []float64{-1}, calls: 2},
		{name: "above_percentage_range", values: []float64{101}, calls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initial := SystemStatus{CPUUsage: 95, MemoryUsage: 12, DiskUsage: 34}
			latestSystemStatus.Store(initial)
			calls := 0
			err := initializeSystemStatus(func(interval time.Duration, _ bool) ([]float64, error) {
				calls++
				if interval == 0 {
					return []float64{99.7}, tc.primeErr
				}
				return tc.values, tc.sampleErr
			}, true)
			require.Error(t, err)
			assert.Equal(t, tc.calls, calls)
			assert.Equal(t, initial, GetSystemStatus(), "failure must not publish an artificial zero CPU")
			if tc.primeErr != nil || tc.sampleErr != nil {
				assert.ErrorIs(t, err, probeErr)
			}
		})
	}
}

func TestInitializeSystemStatusHonorsDisabledCPUAdmission(t *testing.T) {
	previous := GetSystemStatus()
	t.Cleanup(func() { latestSystemStatus.Store(previous) })
	calls := 0
	err := initializeSystemStatus(func(time.Duration, bool) ([]float64, error) {
		calls++
		return nil, errors.New("cpu sample unavailable")
	}, false)
	require.NoError(t, err, "an explicitly disabled CPU threshold must retain its existing behavior")
	assert.Equal(t, 2, calls)
	assert.Zero(t, GetSystemStatus().CPUUsage)
}

func TestPeriodicSystemStatusKeepsNonblockingSamplingAndErrorBehavior(t *testing.T) {
	previous := GetSystemStatus()
	t.Cleanup(func() { latestSystemStatus.Store(previous) })
	for _, tc := range []struct {
		name   string
		values []float64
		err    error
		want   float64
	}{
		{name: "sample", values: []float64{42}, want: 42},
		{name: "error", err: errors.New("cpu sample unavailable")},
		{name: "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			latestSystemStatus.Store(SystemStatus{CPUUsage: 95})
			calls := 0
			err := updateSystemStatusWithCPU(func(interval time.Duration, perCPU bool) ([]float64, error) {
				calls++
				assert.Zero(t, interval)
				assert.False(t, perCPU)
				return tc.values, tc.err
			}, 0, false)
			require.NoError(t, err)
			assert.Equal(t, 1, calls)
			assert.Equal(t, tc.want, GetSystemStatus().CPUUsage)
		})
	}
}
