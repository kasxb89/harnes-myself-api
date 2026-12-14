package middleware

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// SystemPerformanceCheck 检查系统性能中间件
func SystemPerformanceCheck() gin.HandlerFunc {
	return systemPerformanceCheckWithCPUWait(checkSystemPerformance, &relayCPUAdmissionWait)
}

func systemPerformanceCheck(check func() *types.NewAPIError) gin.HandlerFunc {
	return systemPerformanceCheckWithCPUWait(check, nil)
}

type cpuAdmissionWait struct {
	slots    chan struct{}
	budget   time.Duration
	interval time.Duration
	now      func() time.Time
	pause    func(context.Context, time.Duration) bool
}

// Performance admission precedes authentication. Bound the entire pre-auth
// waiting set, not just each request's duration; no request body is read here.
var relayCPUAdmissionWait = cpuAdmissionWait{
	slots: make(chan struct{}, 8), budget: 6 * time.Second, interval: 250 * time.Millisecond,
	now: time.Now, pause: pauseCPUAdmission,
}

func pauseCPUAdmission(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (wait *cpuAdmissionWait) admit(ctx context.Context, check func() *types.NewAPIError, refusal *types.NewAPIError) *types.NewAPIError {
	if wait == nil || refusal == nil || refusal.StatusCode != http.StatusServiceUnavailable || refusal.GetErrorCode() != "system_cpu_overloaded" || ctx.Err() != nil {
		return refusal
	}
	select {
	case wait.slots <- struct{}{}:
		defer func() { <-wait.slots }()
	default:
		return refusal
	}
	started := wait.now()
	for {
		remaining := wait.budget - wait.now().Sub(started)
		if remaining <= 0 || !wait.pause(ctx, min(wait.interval, remaining)) || ctx.Err() != nil || wait.now().Sub(started) >= wait.budget {
			return refusal
		}
		next := check()
		if ctx.Err() != nil || wait.now().Sub(started) >= wait.budget {
			return refusal
		}
		if next == nil || next.StatusCode != http.StatusServiceUnavailable || next.GetErrorCode() != "system_cpu_overloaded" {
			return next
		}
		refusal = next
	}
}

func systemPerformanceCheckWithCPUWait(check func() *types.NewAPIError, wait *cpuAdmissionWait) gin.HandlerFunc {
	return func(c *gin.Context) {
		service.CaptureTextRetryAttempt(c)
		refusal := check()
		if wait != nil && c.Request.Method == http.MethodPost {
			refusal = wait.admit(c.Request.Context(), check, refusal)
		}
		// 仅检查 Relay 接口 (/v1, /v1beta 等)
		// 这里简单判断路径前缀，可以根据实际路由调整
		path := c.Request.URL.Path
		if strings.HasPrefix(path, "/v1/messages") {
			if err := refusal; err != nil {
				c.JSON(err.StatusCode, gin.H{
					"error": err.ToClaudeError(),
				})
				c.Abort()
				return
			}
		} else {
			if err := refusal; err != nil {
				service.MarkTextRetryBeforeDispatch(c, "system_overloaded")
				body := gin.H{
					"error": err.ToOpenAIError(),
				}
				if receipt := service.TextRetryBeforeDispatch(c); receipt != nil {
					body["text_retry"] = receipt
				}
				c.JSON(err.StatusCode, body)
				c.Abort()
				return
			}
		}
		c.Next()
	}
}

// checkSystemPerformance 检查系统性能是否超过阈值
func checkSystemPerformance() *types.NewAPIError {
	// Yunshu waits only on CPU peaks. Disk and memory are immediate refusals,
	// even before the consecutive samples used for overload diagnostics.
	config := common.GetPerformanceMonitorConfig()
	return systemPerformanceError(config, common.GetSystemStatus())
}

func systemPerformanceError(config common.PerformanceMonitorConfig, status common.SystemStatus) *types.NewAPIError {
	if !config.Enabled {
		return nil
	}

	// Memory and disk refusals must not be hidden behind a simultaneous CPU
	// spike, otherwise CPU waiting would delay these immediate protections.
	if config.MemoryThreshold > 0 && int(status.MemoryUsage) > config.MemoryThreshold {
		return types.NewErrorWithStatusCode(
			fmt.Errorf("system memory overloaded (current: %.1f%%, threshold: %d%%)", status.MemoryUsage, config.MemoryThreshold),
			"system_memory_overloaded", http.StatusServiceUnavailable)
	}

	// 检查磁盘
	if config.DiskThreshold > 0 && int(status.DiskUsage) > config.DiskThreshold {
		return types.NewErrorWithStatusCode(
			fmt.Errorf("system disk overloaded (current: %.1f%%, threshold: %d%%)", status.DiskUsage, config.DiskThreshold),
			"system_disk_overloaded", http.StatusServiceUnavailable)
	}
	if config.CPUThreshold > 0 && int(status.CPUUsage) > config.CPUThreshold {
		return types.NewErrorWithStatusCode(
			fmt.Errorf("system cpu overloaded (current: %.1f%%, threshold: %d%%)", status.CPUUsage, config.CPUThreshold),
			"system_cpu_overloaded", http.StatusServiceUnavailable)
	}

	return nil
}
