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

func TestSystemMonitorFirstFollowupRetainsMeasuredCPUAndPeriodicCadence(t *testing.T) {
	previousStatus, previousConfig := GetSystemStatus(), GetPerformanceMonitorConfig()
	t.Cleanup(func() {
		latestSystemStatus.Store(previousStatus)
		SetPerformanceMonitorConfig(previousConfig)
	})
	SetPerformanceMonitorConfig(PerformanceMonitorConfig{Enabled: true, CPUThreshold: 90})
	for _, first := range []float64{99.7, 18.5} {
		t.Run(map[bool]string{true: "still_busy", false: "startup_finished"}[first > 90], func(t *testing.T) {
			latestSystemStatus.Store(SystemStatus{CPUUsage: 99.7, MemoryUsage: 12, DiskUsage: 34})
			initial := GetSystemStatus()
			calls, samples := 0, 0
			const finished = "bounded monitor test finished"
			require.PanicsWithValue(t, finished, func() {
				monitorSystemStatus(true, func(delay time.Duration) {
					calls++
					if calls == 1 {
						assert.Equal(t, time.Second, delay, "first warm resample must not wait for the regular five-second cadence")
						assert.Equal(t, initial, GetSystemStatus(), "waiting never publishes a baseline or artificial zero")
						assert.Zero(t, samples)
						return
					}
					assert.Equal(t, 5*time.Second, delay, "all later intervals retain the original cadence")
					assert.Equal(t, first, GetSystemStatus().CPUUsage, "a measured high warm CPU remains high")
					assert.Equal(t, calls-1, samples)
					if calls == 3 {
						panic(finished)
					}
				}, func() {
					require.NoError(t, updateSystemStatusWithCPU(func(interval time.Duration, perCPU bool) ([]float64, error) {
						samples++
						assert.Zero(t, interval, "the elapsed warm interval uses the original nonblocking sampler")
						assert.False(t, perCPU)
						return []float64{first}, nil
					}, 0, false))
				})
			})
			assert.Equal(t, 2, samples)
		})
	}
}

func TestSystemMonitorDisabledStateRetainsThirtySecondCadence(t *testing.T) {
	previousStatus, previousConfig := GetSystemStatus(), GetPerformanceMonitorConfig()
	t.Cleanup(func() {
		latestSystemStatus.Store(previousStatus)
		SetPerformanceMonitorConfig(previousConfig)
	})
	SetPerformanceMonitorConfig(PerformanceMonitorConfig{Enabled: false, CPUThreshold: 0})
	initial := SystemStatus{CPUUsage: 95, MemoryUsage: 12, DiskUsage: 34}
	latestSystemStatus.Store(initial)
	calls := 0
	const finished = "disabled monitor test finished"
	require.PanicsWithValue(t, finished, func() {
		monitorSystemStatus(false, func(delay time.Duration) {
			calls++
			assert.Equal(t, 30*time.Second, delay)
			assert.Equal(t, initial, GetSystemStatus(), "disabled monitoring never overwrites the last measured status")
			panic(finished)
		}, func() { t.Fatal("disabled monitoring must not sample") })
	})
	assert.Equal(t, 1, calls)
}
