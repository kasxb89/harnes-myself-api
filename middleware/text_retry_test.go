package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTextRetryBeforeDispatchHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	require.NoError(t, i18n.Init())
	oldPerformance := common.GetPerformanceMonitorConfig()
	oldRedis := common.RedisEnabled
	oldEnabled, oldDuration := setting.ModelRequestRateLimitEnabled, setting.ModelRequestRateLimitDurationMinutes
	oldTotal, oldSuccess := setting.ModelRequestRateLimitCount, setting.ModelRequestRateLimitSuccessCount
	setting.ModelRequestRateLimitMutex.Lock()
	oldGroups := setting.ModelRequestRateLimitGroup
	setting.ModelRequestRateLimitGroup = nil
	setting.ModelRequestRateLimitMutex.Unlock()
	t.Cleanup(func() {
		common.SetPerformanceMonitorConfig(oldPerformance)
		common.RedisEnabled = oldRedis
		setting.ModelRequestRateLimitEnabled, setting.ModelRequestRateLimitDurationMinutes = oldEnabled, oldDuration
		setting.ModelRequestRateLimitCount, setting.ModelRequestRateLimitSuccessCount = oldTotal, oldSuccess
		setting.ModelRequestRateLimitMutex.Lock()
		setting.ModelRequestRateLimitGroup = oldGroups
		setting.ModelRequestRateLimitMutex.Unlock()
	})
	const attempt = "b45cc25c-430c-43ef-bc0c-1047635cd3cd"
	var fixtures []map[string]any
	for i, tc := range []struct {
		name, path, method, optIn, nonce, mode string
		status                                 int
		proof                                  bool
	}{
		{name: "local performance refusal", mode: "performance", status: 503, proof: true},
		{name: "memory total limit", mode: "memory-total", status: 429, proof: true},
		{name: "memory success limit", mode: "memory-success", status: 429, proof: true},
		{name: "redis total limit", mode: "redis-total", status: 429, proof: true},
		{name: "redis success limit", mode: "redis-success", status: 429, proof: true},
		{name: "legacy performance response", mode: "performance", optIn: "legacy", status: 503},
		{name: "unknown opt in", mode: "performance", optIn: "2", status: 503},
		{name: "bad nonce", mode: "performance", nonce: "bad-attempt", status: 503},
		{name: "noncanonical nonce", mode: "performance", nonce: strings.ToUpper(attempt), status: 503},
		{name: "non v4 nonce", mode: "performance", nonce: "b45cc25c-430c-13ef-bc0c-1047635cd3cd", status: 503},
		{name: "cancelled request", mode: "cancelled", status: 503},
		{name: "responses excluded", mode: "performance", path: "/v1/responses", status: 503},
		{name: "media excluded", mode: "performance", path: "/v1/media-v2/tasks", status: 503},
		{name: "chat query excluded", mode: "performance", path: "/v1/chat/completions?mode=other", status: 503},
		{name: "other method excluded", mode: "performance", method: http.MethodGet, status: 503},
		{name: "ordinary downstream 503", mode: "provider", status: 503},
		{name: "allowed request strips reserved headers", mode: "success", status: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			common.SetPerformanceMonitorConfig(common.PerformanceMonitorConfig{Enabled: false})
			common.RedisEnabled = false
			setting.ModelRequestRateLimitEnabled = strings.HasPrefix(tc.mode, "memory-") || strings.HasPrefix(tc.mode, "redis-")
			setting.ModelRequestRateLimitDurationMinutes = 1
			setting.ModelRequestRateLimitCount, setting.ModelRequestRateLimitSuccessCount = 0, 0
			if strings.HasSuffix(tc.mode, "total") {
				setting.ModelRequestRateLimitCount = 1
			} else if strings.HasSuffix(tc.mode, "success") && tc.mode != "success" {
				setting.ModelRequestRateLimitSuccessCount = 1
			}
			if strings.HasPrefix(tc.mode, "redis") {
				useRateLimitMiniRedis(t)
			}
			checker := func() *types.NewAPIError {
				if tc.mode == "performance" || tc.mode == "cancelled" {
					return types.NewErrorWithStatusCode(errors.New("synthetic cpu admission refusal"), "system_cpu_overloaded", http.StatusServiceUnavailable)
				}
				return nil
			}
			var authCalls, billingCalls, providerCalls int
			router := gin.New()
			router.Use(RequestId(), systemPerformanceCheck(checker), func(c *gin.Context) {
				authCalls++
				c.Set("id", 940000+i)
				c.Next()
			}, ModelRequestRateLimit())
			router.Any("/*path", func(c *gin.Context) {
				billingCalls++
				providerCalls++
				assert.Empty(t, c.GetHeader("X-Yunshu-Text-Retry"))
				assert.Empty(t, c.GetHeader("X-Yunshu-Text-Attempt-Id"))
				assert.Empty(t, c.GetHeader("X-Yunshu-Text-Result"))
				if tc.mode == "provider" {
					c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"code": "synthetic_provider_unavailable"}})
					return
				}
				c.JSON(http.StatusOK, gin.H{"ok": true})
			})
			path, method := tc.path, tc.method
			if path == "" {
				path = "/v1/chat/completions"
			}
			if method == "" {
				method = http.MethodPost
			}
			if setting.ModelRequestRateLimitEnabled {
				warm := httptest.NewRecorder()
				router.ServeHTTP(warm, httptest.NewRequest(method, path, strings.NewReader(`{"model":"yunshu-flash"}`)))
				require.Equal(t, http.StatusOK, warm.Code, warm.Body.String())
				authCalls, billingCalls, providerCalls = 0, 0, 0
			}
			req := httptest.NewRequest(method, path, strings.NewReader(`{"model":"yunshu-flash","messages":[{"role":"user","content":"synthetic"}]}`))
			req.Header.Set("Content-Type", "application/json")
			optIn := tc.optIn
			if optIn == "" {
				optIn = "1"
			}
			if optIn != "legacy" {
				req.Header.Set("X-Yunshu-Text-Retry", optIn)
			}
			nonce := tc.nonce
			if nonce == "" {
				nonce = attempt
			}
			req.Header.Set("X-Yunshu-Text-Attempt-Id", nonce)
			req.Header.Set("X-Yunshu-Text-Result", "rejected-before-dispatch")
			if tc.mode == "cancelled" {
				ctx, cancel := context.WithCancel(req.Context())
				cancel()
				req = req.WithContext(ctx)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			var body map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			if tc.proof {
				reason := "rate_limited"
				if tc.mode == "performance" {
					reason = "system_overloaded"
					assert.Zero(t, authCalls)
				}
				assert.Equal(t, "rejected-before-dispatch", w.Header().Get("X-Yunshu-Text-Result"))
				assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
				assert.Equal(t, map[string]any{"schema_version": float64(1), "client_attempt_id": attempt,
					"request_id": w.Header().Get(common.RequestIdKey), "submission_state": "not_submitted",
					"upstream_submitted": false, "billing_reserved": false, "reason": reason}, body["text_retry"])
				assert.Zero(t, billingCalls)
				assert.Zero(t, providerCalls)
			} else {
				assert.NotContains(t, body, "text_retry")
				assert.Empty(t, w.Header().Get("X-Yunshu-Text-Result"))
			}
			fixtures = append(fixtures, map[string]any{"name": tc.name, "status": w.Code,
				"request": map[string]any{"method": method, "path": path, "opt_in": optIn, "client_attempt_id": nonce},
				"headers": map[string]string{common.RequestIdKey: w.Header().Get(common.RequestIdKey), "Content-Type": w.Header().Get("Content-Type"), "X-Yunshu-Text-Result": w.Header().Get("X-Yunshu-Text-Result"), "Cache-Control": w.Header().Get("Cache-Control")},
				"body":    w.Body.String(), "proof_expected": tc.proof, "auth_calls": authCalls, "billing_calls": billingCalls, "provider_calls": providerCalls})
		})
	}
	if path := os.Getenv("TEST_TEXT_RETRY_FIXTURES"); path != "" && !t.Failed() {
		source := map[string]string{}
		for _, name := range []string{"../service/text_retry.go", "performance.go", "model-rate-limit.go", "utils.go"} {
			data, err := os.ReadFile(name)
			require.NoError(t, err)
			hash := sha256.Sum256(data)
			source[filepath.Clean(name)] = hex.EncodeToString(hash[:])
		}
		data, err := json.MarshalIndent(map[string]any{"schema_version": 1, "synthetic": true,
			"api_source_base": "e7596f6e264dc3e2f15c486be6a651272aa7db8e", "source_sha256": source,
			"runtime": "Go httptest normal middleware with synthetic performance checker and memory/miniredis rate limiters; no auth credentials, actual vendor or wallet", "cases": fixtures}, "", "  ")
		require.NoError(t, err)
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		require.NoError(t, err)
		_, writeErr := file.Write(append(data, '\n'))
		require.NoError(t, file.Close())
		require.NoError(t, writeErr)
	}
}
