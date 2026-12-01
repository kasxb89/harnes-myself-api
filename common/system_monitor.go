package common

import (
	"fmt"
	"math"
	"sync/atomic"
	"time"

	"github.com/shirou/gopsutil/cpu"
	"github.com/shirou/gopsutil/mem"
)

// DiskSpaceInfo 磁盘空间信息
type DiskSpaceInfo struct {
	// 总空间（字节）
	Total uint64 `json:"total"`
	// 可用空间（字节）
	Free uint64 `json:"free"`
	// 已用空间（字节）
	Used uint64 `json:"used"`
	// 使用百分比
	UsedPercent float64 `json:"used_percent"`
}

// SystemStatus 系统状态信息
type SystemStatus struct {
	CPUUsage    float64
	MemoryUsage float64
	DiskUsage   float64
}

var latestSystemStatus atomic.Value

func init() {
	latestSystemStatus.Store(SystemStatus{})
}

// StartSystemMonitor 启动系统监控
func StartSystemMonitor() error {
	config := GetPerformanceMonitorConfig()
	if config.Enabled {
		if err := initializeSystemStatus(cpu.Percent, config.CPUThreshold > 0); err != nil {
			return err
		}
	}
	go monitorSystemStatus(config.Enabled, time.Sleep, updateSystemStatus)
	return nil
}

func monitorSystemStatus(initiallyEnabled bool, sleep func(time.Duration), update func()) {
	if initiallyEnabled {
		// Keep the measured startup status for a full second, then refresh it
		// promptly. Subsequent samples retain the regular five-second cadence.
		sleep(time.Second)
	}
	for {
		config := GetPerformanceMonitorConfig()
		if !config.Enabled {
			sleep(30 * time.Second)
			continue
		}

		update()
		sleep(5 * time.Second)
	}
}

func initializeSystemStatus(sample func(time.Duration, bool) ([]float64, error), requireCPU bool) error {
	// gopsutil initializes its nonblocking baseline during package init,
	// before database migrations and the rest of application startup. Prime
	// that baseline now, then publish only a fresh bounded measurement.
	if _, err := sample(0, false); err != nil && requireCPU {
		return fmt.Errorf("initialize cpu baseline: %w", err)
	}
	return updateSystemStatusWithCPU(sample, 200*time.Millisecond, requireCPU)
}

func updateSystemStatus() {
	_ = updateSystemStatusWithCPU(cpu.Percent, 0, false)
}

func updateSystemStatusWithCPU(sample func(time.Duration, bool) ([]float64, error), interval time.Duration, requireCPU bool) error {
	var status SystemStatus

	// CPU
	percents, err := sample(interval, false)
	if requireCPU {
		if err != nil {
			return fmt.Errorf("initialize cpu sample: %w", err)
		}
		if len(percents) == 0 || math.IsNaN(percents[0]) || math.IsInf(percents[0], 0) || percents[0] < 0 || percents[0] > 100 {
			return fmt.Errorf("initialize cpu sample: invalid percentage")
		}
	}
	if err == nil && len(percents) > 0 {
		status.CPUUsage = percents[0]
	}

	// Memory
	memInfo, err := mem.VirtualMemory()
	if err == nil {
		status.MemoryUsage = memInfo.UsedPercent
	}

	// Disk
	diskInfo := GetDiskSpaceInfo()
	if diskInfo.Total > 0 {
		status.DiskUsage = diskInfo.UsedPercent
	}

	latestSystemStatus.Store(status)
	return nil
}

// GetSystemStatus 获取当前系统状态
func GetSystemStatus() SystemStatus {
	return latestSystemStatus.Load().(SystemStatus)
}
