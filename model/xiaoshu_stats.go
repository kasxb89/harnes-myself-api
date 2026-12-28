package model

import (
	"database/sql"
	"encoding/json"
	"sort"

	"github.com/QuantumNous/new-api/common"
)

// XiaoshuChannelUsage is one channel's aggregated consume usage in a time
// window. Counts are deduplicated per channel over the whole window.
type XiaoshuChannelUsage struct {
	Channel          string   `json:"channel"`
	Products         []string `json:"products"`
	Calls            int64    `json:"calls"`
	Quota            int64    `json:"quota"`
	PromptTokens     int64    `json:"prompt_tokens"`
	CompletionTokens int64    `json:"completion_tokens"`
	Users            int      `json:"users"`
	Shops            int      `json:"shops"`
}

type xiaoshuLogAttribution struct {
	AdminInfo map[string]any `json:"admin_info"`
}

type xiaoshuChannelAgg struct {
	products   map[string]struct{}
	quota      int64
	calls      int64
	prompt     int64
	completion int64
	users      map[int]struct{}
	shops      map[string]struct{}
}

func xiaoshuString(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

// AggregateXiaoshuChannelUsage aggregates consume logs in [start, end]. Product
// deployments retain actual calls without usable attribution as unattributed;
// other deployments keep the attributed-only view. The JSON
// shape of logs.other differs between SQLite, MySQL and PostgreSQL, so rows
// are decoded in Go instead of relying on dialect-specific JSON SQL.
func AggregateXiaoshuChannelUsage(start, end int64) ([]XiaoshuChannelUsage, error) {
	includeUnattributed := common.WorkbenchProductOnly()
	query := LOG_DB.Model(&Log{}).
		Select("user_id", "quota", "prompt_tokens", "completion_tokens", "other").
		Where("type = ?", LogTypeConsume).
		Where("created_at >= ? AND created_at <= ?", start, end)
	if !includeUnattributed {
		query = query.Where("other LIKE ?", "%"+XiaoshuChannelKey+"%")
	}
	rows, err := query.Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	aggregates := make(map[string]*xiaoshuChannelAgg)
	for rows.Next() {
		var userID, quota, promptTokens, completionTokens int
		var other sql.NullString
		if err := rows.Scan(&userID, &quota, &promptTokens, &completionTokens, &other); err != nil {
			return nil, err
		}
		var parsed xiaoshuLogAttribution
		if json.Unmarshal([]byte(other.String), &parsed) != nil {
			parsed.AdminInfo = nil
		}
		channel := normalizeXiaoshuToken(xiaoshuString(parsed.AdminInfo[XiaoshuChannelKey]), xiaoshuChannels, 24)
		if channel == "" {
			if !includeUnattributed {
				continue
			}
			channel = "unattributed"
		}
		agg := aggregates[channel]
		if agg == nil {
			agg = &xiaoshuChannelAgg{
				products: make(map[string]struct{}),
				users:    make(map[int]struct{}),
				shops:    make(map[string]struct{}),
			}
			aggregates[channel] = agg
		}
		agg.calls++
		agg.quota += int64(quota)
		agg.prompt += int64(promptTokens)
		agg.completion += int64(completionTokens)
		if userID > 0 {
			agg.users[userID] = struct{}{}
		}
		if channel == "unattributed" {
			continue
		}
		if product := normalizeXiaoshuToken(xiaoshuString(parsed.AdminInfo[XiaoshuProductKey]), xiaoshuProducts, 24); product != "" {
			agg.products[product] = struct{}{}
		}
		if shop := normalizeXiaoshuShop(xiaoshuString(parsed.AdminInfo[XiaoshuShopKey])); shop != "" {
			agg.shops[shop] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	items := make([]XiaoshuChannelUsage, 0, len(aggregates))
	for channel, agg := range aggregates {
		products := make([]string, 0, len(agg.products))
		for product := range agg.products {
			products = append(products, product)
		}
		sort.Strings(products)
		items = append(items, XiaoshuChannelUsage{
			Channel:          channel,
			Products:         products,
			Calls:            agg.calls,
			Quota:            agg.quota,
			PromptTokens:     agg.prompt,
			CompletionTokens: agg.completion,
			Users:            len(agg.users),
			Shops:            len(agg.shops),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Channel < items[j].Channel })
	return items, nil
}
