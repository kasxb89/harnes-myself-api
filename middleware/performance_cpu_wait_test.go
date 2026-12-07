package middleware

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type cpuWaitTestClock struct {
	elapsed time.Duration
	pauses  int
	after   func()
}

func (clock *cpuWaitTestClock) policy() *cpuAdmissionWait {
	return &cpuAdmissionWait{
		slots: make(chan struct{}, 8), budget: 6 * time.Second, interval: 250 * time.Millisecond,
		now: func() time.Time { return time.Unix(0, 0).Add(clock.elapsed) },
		pause: func(ctx context.Context, delay time.Duration) bool {
			clock.elapsed += delay
			clock.pauses++
			if clock.after != nil {
				clock.after()
			}
			return ctx.Err() == nil
		},
	}
}

func cpuWaitRefusal(code string) *types.NewAPIError {
	return types.NewErrorWithStatusCode(errors.New("synthetic local admission refusal"), types.ErrorCode(code), http.StatusServiceUnavailable)
}

func TestCPUAdmissionWaitRecoversSameRequest(t *testing.T) {
	clock := &cpuWaitTestClock{}
	wait := clock.policy()
	refusal := cpuWaitRefusal("system_cpu_overloaded")
	checks := 0
	result := wait.admit(context.Background(), func() *types.NewAPIError {
		checks++
		if checks < 3 {
			return refusal
		}
		return nil
	}, refusal)
	require.Nil(t, result)
	require.Equal(t, 750*time.Millisecond, clock.elapsed)
	require.Equal(t, 3, checks)
	require.Empty(t, wait.slots)
}

func TestCPUAdmissionWaitTotalBudgetIsNotReset(t *testing.T) {
	clock := &cpuWaitTestClock{}
	wait := clock.policy()
	refusal := cpuWaitRefusal("system_cpu_overloaded")
	checks := 0
	result := wait.admit(context.Background(), func() *types.NewAPIError {
		checks++
		return refusal
	}, refusal)
	require.Same(t, refusal, result)
	require.Equal(t, 6*time.Second, clock.elapsed)
	require.Equal(t, 23, checks)
	require.Empty(t, wait.slots)
}

func TestCPUAdmissionWaitLateWakeOrCheckNeverDispatches(t *testing.T) {
	for _, phase := range []string{"late wake", "late check"} {
		t.Run(phase, func(t *testing.T) {
			clock := &cpuWaitTestClock{}
			wait := clock.policy()
			if phase == "late wake" {
				clock.after = func() { clock.elapsed = 7 * time.Second }
			}
			checks := 0
			refusal := cpuWaitRefusal("system_cpu_overloaded")
			result := wait.admit(context.Background(), func() *types.NewAPIError {
				checks++
				clock.elapsed = 7 * time.Second
				return nil
			}, refusal)
			require.Same(t, refusal, result, "late healthy sample cannot extend original admission deadline")
			if phase == "late wake" {
				require.Zero(t, checks)
			} else {
				require.Equal(t, 1, checks)
			}
			require.Empty(t, wait.slots)
		})
	}
}

func TestCPUAdmissionWaitOtherRefusalsDoNotWait(t *testing.T) {
	for _, code := range []string{"system_memory_overloaded", "system_disk_overloaded", "unknown", "rate_limited"} {
		t.Run(code, func(t *testing.T) {
			clock := &cpuWaitTestClock{}
			wait := clock.policy()
			refusal := cpuWaitRefusal(code)
			result := wait.admit(context.Background(), func() *types.NewAPIError {
				t.Fatal("non-CPU refusal must not be rechecked or queued")
				return nil
			}, refusal)
			require.Same(t, refusal, result)
			require.Zero(t, clock.pauses)
			require.Empty(t, wait.slots)
		})
	}
	clock := &cpuWaitTestClock{}
	refusal := types.NewErrorWithStatusCode(errors.New("not the supported CPU503"), "system_cpu_overloaded", http.StatusBadRequest)
	require.Same(t, refusal, clock.policy().admit(context.Background(), nil, refusal))
	require.Zero(t, clock.pauses)
}

func TestCPUAdmissionWaitStopsIfMemoryOrDiskBecomesUnsafe(t *testing.T) {
	for _, code := range []string{"system_memory_overloaded", "system_disk_overloaded"} {
		t.Run(code, func(t *testing.T) {
			clock := &cpuWaitTestClock{}
			wait := clock.policy()
			urgent := cpuWaitRefusal(code)
			require.Same(t, urgent, wait.admit(context.Background(), func() *types.NewAPIError { return urgent }, cpuWaitRefusal("system_cpu_overloaded")))
			require.Equal(t, time.Second/4, clock.elapsed)
			require.Empty(t, wait.slots)
		})
	}
}

func TestCPUAdmissionWaitCancelBeforeAndDuringWait(t *testing.T) {
	for _, before := range []bool{true, false} {
		t.Run(map[bool]string{true: "before", false: "during"}[before], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			clock := &cpuWaitTestClock{}
			wait := clock.policy()
			if before {
				cancel()
			} else {
				clock.after = cancel
			}
			refusal := cpuWaitRefusal("system_cpu_overloaded")
			result := wait.admit(ctx, func() *types.NewAPIError {
				t.Fatal("cancelled request must not be rechecked or dispatched")
				return nil
			}, refusal)
			require.Same(t, refusal, result)
			require.Empty(t, wait.slots)
		})
	}
}

func TestCPUAdmissionWaitEightSlotsAndNoBackgroundWork(t *testing.T) {
	entered, wake := make(chan struct{}, 8), make(chan struct{})
	var recovered atomic.Bool
	wait := &cpuAdmissionWait{slots: make(chan struct{}, 8), budget: 6 * time.Second, interval: time.Second / 4,
		now: time.Now, pause: func(ctx context.Context, _ time.Duration) bool {
			entered <- struct{}{}
			select {
			case <-wake:
				return true
			case <-ctx.Done():
				return false
			}
		}}
	refusal := cpuWaitRefusal("system_cpu_overloaded")
	check := func() *types.NewAPIError {
		if recovered.Load() {
			return nil
		}
		return refusal
	}
	done := make(chan *types.NewAPIError, 8)
	for range 8 {
		go func() { done <- wait.admit(context.Background(), check, refusal) }()
	}
	for range 8 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("expected eight original caller goroutines in bounded wait")
		}
	}
	require.Len(t, wait.slots, 8)
	require.Same(t, refusal, wait.admit(context.Background(), check, refusal), "ninth caller must be refused immediately")
	recovered.Store(true)
	close(wake)
	for range 8 {
		select {
		case result := <-done:
			require.Nil(t, result)
		case <-time.After(time.Second):
			t.Fatal("original callers were not released after recovery")
		}
	}
	require.Empty(t, wait.slots)
}

func TestCPUAdmissionWaitHTTPBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	require.NoError(t, i18n.Init())
	const attempt = "b45cc25c-430c-43ef-bc0c-1047635cd3cd"
	for _, tc := range []struct {
		name, method, path string
		recover            bool
		cancel             bool
		status, checks     int
	}{
		{"post recovers once", http.MethodPost, "/v1/chat/completions", true, false, 200, 2},
		{"post remains CPU busy", http.MethodPost, "/v1/chat/completions", false, false, 503, 24},
		{"claude remains CPU busy", http.MethodPost, "/v1/messages", false, false, 503, 24},
		{"get stays immediate", http.MethodGet, "/v1/media-v2/models", false, false, 503, 1},
		{"head stays immediate", http.MethodHead, "/v1/media-v2/tasks/original", false, false, 503, 1},
		{"websocket get stays immediate", http.MethodGet, "/v1/responses", false, false, 503, 1},
		{"cancelled post never dispatches", http.MethodPost, "/v1/chat/completions", true, true, 503, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &cpuWaitTestClock{}
			wait := clock.policy()
			checks, dispatches := 0, 0
			checker := func() *types.NewAPIError {
				checks++
				if checks > 1 && tc.recover {
					return nil
				}
				return cpuWaitRefusal("system_cpu_overloaded")
			}
			router := gin.New()
			router.Use(RequestId(), systemPerformanceCheckWithCPUWait(checker, wait))
			router.Any("/*path", func(c *gin.Context) {
				dispatches++
				raw, err := io.ReadAll(c.Request.Body)
				require.NoError(t, err)
				require.Equal(t, `{"model":"yunshu-flash","original":"same-body"}`, string(raw))
				require.Empty(t, c.GetHeader("X-Yunshu-Text-Retry"))
				require.Empty(t, c.GetHeader("X-Yunshu-Text-Attempt-Id"))
				c.JSON(http.StatusOK, gin.H{"ok": true})
			})
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"model":"yunshu-flash","original":"same-body"}`))
			req.Header.Set("X-Yunshu-Text-Retry", "1")
			req.Header.Set("X-Yunshu-Text-Attempt-Id", attempt)
			if tc.cancel {
				ctx, cancel := context.WithCancel(req.Context())
				cancel()
				req = req.WithContext(ctx)
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			require.Equal(t, tc.status, response.Code, response.Body.String())
			require.Equal(t, tc.checks, checks)
			require.Empty(t, wait.slots)
			if tc.status == 200 {
				require.Equal(t, 1, dispatches)
				require.Empty(t, response.Header().Get("X-Yunshu-Text-Result"))
			} else {
				require.Zero(t, dispatches, "refusal cannot enter auth/dispatch/funding/provider path")
				var body map[string]any
				require.NoError(t, common.Unmarshal(response.Body.Bytes(), &body))
				errorBody := body["error"].(map[string]any)
				if tc.path == "/v1/messages" {
					require.Equal(t, "new_api_error", errorBody["type"], "retain the existing native Claude conversion; no new wire code")
				} else {
					require.Equal(t, "system_cpu_overloaded", errorBody["code"])
				}
				if tc.method == http.MethodPost && tc.path == "/v1/chat/completions" && !tc.cancel {
					require.Equal(t, "rejected-before-dispatch", response.Header().Get("X-Yunshu-Text-Result"))
					receipt := body["text_retry"].(map[string]any)
					require.Equal(t, attempt, receipt["client_attempt_id"])
					require.Equal(t, false, receipt["upstream_submitted"])
					require.Equal(t, false, receipt["billing_reserved"])
				} else {
					require.NotContains(t, body, "text_retry")
				}
			}
			if tc.method != http.MethodPost || tc.cancel {
				require.Zero(t, clock.pauses)
			}
		})
	}
}

func TestCPUAdmissionWaitPublicConstructorHealthy(t *testing.T) {
	old := common.GetPerformanceMonitorConfig()
	common.SetPerformanceMonitorConfig(common.PerformanceMonitorConfig{Enabled: false})
	t.Cleanup(func() { common.SetPerformanceMonitorConfig(old) })
	router := gin.New()
	dispatches := 0
	router.Use(SystemPerformanceCheck())
	router.POST("/v1/chat/completions", func(c *gin.Context) { dispatches++; c.Status(http.StatusOK) })
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, 1, dispatches)
}

func TestCPUAdmissionWaitUrgentResourcePriorityAndThreshold(t *testing.T) {
	config := common.PerformanceMonitorConfig{Enabled: true, CPUThreshold: 90, MemoryThreshold: 90, DiskThreshold: 90}
	for _, tc := range []struct {
		status common.SystemStatus
		code   types.ErrorCode
	}{
		{common.SystemStatus{CPUUsage: 100, MemoryUsage: 100, DiskUsage: 100}, "system_memory_overloaded"},
		{common.SystemStatus{CPUUsage: 100, DiskUsage: 100}, "system_disk_overloaded"},
		{common.SystemStatus{CPUUsage: 91}, "system_cpu_overloaded"},
	} {
		err := systemPerformanceError(config, tc.status)
		require.NotNil(t, err)
		require.Equal(t, tc.code, err.GetErrorCode())
	}
	require.Nil(t, systemPerformanceError(config, common.SystemStatus{CPUUsage: 90.9, MemoryUsage: 90.9, DiskUsage: 90.9}), "retain original integer threshold semantics")
	require.Nil(t, systemPerformanceError(common.PerformanceMonitorConfig{}, common.SystemStatus{CPUUsage: 100}))
}
