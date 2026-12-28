package model

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRecordXiaoshuAttributionKeepsValidatedAdminValues(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	c.Request.Header.Set(XiaoshuProductHeader, "ECommerce")
	c.Request.Header.Set(XiaoshuChannelHeader, "douyin")
	c.Request.Header.Set(XiaoshuShopHeader, "shop:1001")

	other := NewLogOther()
	RecordXiaoshuAttribution(c, other)
	admin, ok := other.Snapshot()["admin_info"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "ecommerce", admin[XiaoshuProductKey])
	require.Equal(t, "douyin", admin[XiaoshuChannelKey])
	require.Equal(t, "shop:1001", admin[XiaoshuShopKey])
}

func TestRecordXiaoshuAttributionDropsUnknownAndUnsafeValues(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	c.Request.Header.Set(XiaoshuProductHeader, "unknown-product")
	c.Request.Header.Set(XiaoshuChannelHeader, "douyin<script>")
	c.Request.Header.Set(XiaoshuShopHeader, "shop/../../etc")

	other := NewLogOther()
	RecordXiaoshuAttribution(c, other)
	require.Empty(t, other.Snapshot()["admin_info"])
}
