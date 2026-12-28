package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAggregateXiaoshuChannelUsageGroupsAndDeduplicates(t *testing.T) {
	const base int64 = 1000000000 // isolated window, far from other tests
	logs := []Log{
		{UserId: 1, CreatedAt: base + 1, Type: LogTypeConsume, Quota: 100, PromptTokens: 10, CompletionTokens: 5,
			Other: `{"admin_info":{"xiaoshu_product":"ecommerce","xiaoshu_channel":"douyin","xiaoshu_shop":"shop-1"}}`},
		{UserId: 1, CreatedAt: base + 2, Type: LogTypeConsume, Quota: 50, PromptTokens: 4, CompletionTokens: 2,
			Other: `{"admin_info":{"xiaoshu_product":"ecommerce","xiaoshu_channel":"douyin","xiaoshu_shop":"shop-2"}}`},
		{UserId: 2, CreatedAt: base + 3, Type: LogTypeConsume, Quota: 200, PromptTokens: 20, CompletionTokens: 8,
			Other: `{"admin_info":{"xiaoshu_product":"ecommerce","xiaoshu_channel":"pdd","xiaoshu_shop":"shop-1"}}`},
		// Not attributed, must not appear.
		{UserId: 3, CreatedAt: base + 4, Type: LogTypeConsume, Quota: 999, Other: `{}`},
		// Top-ups are not consumption.
		{UserId: 1, CreatedAt: base + 5, Type: LogTypeTopup, Quota: 999,
			Other: `{"admin_info":{"xiaoshu_channel":"douyin"}}`},
	}
	require.NoError(t, DB.Create(&logs).Error)

	items, err := AggregateXiaoshuChannelUsage(base, base+10)
	require.NoError(t, err)
	require.Len(t, items, 2)

	byChannel := make(map[string]XiaoshuChannelUsage, len(items))
	for _, item := range items {
		byChannel[item.Channel] = item
	}

	douyin := byChannel["douyin"]
	require.Equal(t, int64(2), douyin.Calls)
	require.Equal(t, int64(150), douyin.Quota)
	require.Equal(t, 1, douyin.Users, "one user across two calls")
	require.Equal(t, 2, douyin.Shops)
	require.Equal(t, int64(14), douyin.PromptTokens)
	require.Equal(t, int64(7), douyin.CompletionTokens)
	require.Equal(t, []string{"ecommerce"}, douyin.Products)

	pdd := byChannel["pdd"]
	require.Equal(t, int64(1), pdd.Calls)
	require.Equal(t, int64(200), pdd.Quota)
	require.Equal(t, 1, pdd.Users)
	require.Equal(t, 1, pdd.Shops)
}
