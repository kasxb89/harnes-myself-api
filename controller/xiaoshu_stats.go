package controller

import (
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
)

const xiaoshuStatsMaxRangeSeconds = int64(90 * 24 * 60 * 60)

type xiaoshuChannelStatItem struct {
	Channel          string   `json:"channel"`
	Products         []string `json:"products"`
	Calls            int64    `json:"calls"`
	Quota            int64    `json:"quota"`
	CostCNY          string   `json:"cost_cny"`
	PromptTokens     int64    `json:"prompt_tokens"`
	CompletionTokens int64    `json:"completion_tokens"`
	TotalTokens      int64    `json:"total_tokens"`
	Users            int      `json:"users"`
	Shops            int      `json:"shops"`
}

func xiaoshuQuotaToCNY(quota int64) string {
	rate := operation_setting.USDExchangeRate
	if quota <= 0 || rate <= 0 || common.QuotaPerUnit <= 0 {
		return "0.00"
	}
	return decimal.NewFromInt(quota).
		Div(decimal.NewFromFloat(common.QuotaPerUnit)).
		Mul(decimal.NewFromFloat(rate)).
		StringFixed(2)
}

// GetXiaoshuChannelStats reports per-channel usage attributed by relay
// requests carrying the X-Xiaoshu-* headers. Only root may read it, matching
// the license console.
func GetXiaoshuChannelStats(c *gin.Context) {
	setAuthNoStore(c)
	now := time.Now().Unix()
	start, end := now-xiaoshuStatsMaxRangeSeconds, now
	if raw := c.Query("start"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return
		}
		start = value
	}
	if raw := c.Query("end"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return
		}
		end = value
	}
	if start < 0 || end < start || end-start > xiaoshuStatsMaxRangeSeconds || start > now+300 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	usage, err := model.AggregateXiaoshuChannelUsage(start, end)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	items := make([]xiaoshuChannelStatItem, 0, len(usage))
	var totalCalls, totalQuota, totalPrompt, totalCompletion int64
	for _, row := range usage {
		items = append(items, xiaoshuChannelStatItem{
			Channel:          row.Channel,
			Products:         row.Products,
			Calls:            row.Calls,
			Quota:            row.Quota,
			CostCNY:          xiaoshuQuotaToCNY(row.Quota),
			PromptTokens:     row.PromptTokens,
			CompletionTokens: row.CompletionTokens,
			TotalTokens:      row.PromptTokens + row.CompletionTokens,
			Users:            row.Users,
			Shops:            row.Shops,
		})
		totalCalls += row.Calls
		totalQuota += row.Quota
		totalPrompt += row.PromptTokens
		totalCompletion += row.CompletionTokens
	}
	common.ApiSuccess(c, gin.H{
		"range":             gin.H{"start": start, "end": end},
		"currency":          "CNY",
		"quota_per_unit":    common.QuotaPerUnit,
		"usd_exchange_rate": operation_setting.USDExchangeRate,
		"items":             items,
		"total": gin.H{
			"calls":             totalCalls,
			"quota":             totalQuota,
			"cost_cny":          xiaoshuQuotaToCNY(totalQuota),
			"prompt_tokens":     totalPrompt,
			"completion_tokens": totalCompletion,
			"total_tokens":      totalPrompt + totalCompletion,
		},
	})
}
