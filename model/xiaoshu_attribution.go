package model

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// Xiaoshu product attribution.
//
// The desktop e-commerce client, the WeChat/WeCom workbench and any future
// client share this gateway. Relay requests may carry:
//
//	X-Xiaoshu-Product: ecommerce | wechat | wecom | boss
//	X-Xiaoshu-Channel: douyin | pdd | qn | ks | wx | xhs | jd | ali1688 | wechat | wecom | boss
//	X-Xiaoshu-Shop:    opaque shop/account identifier chosen by the client
//
// Values are validated before they are written to the consume log. They live
// in the admin scope so ordinary users never see another shop's identifiers.
const (
	XiaoshuProductHeader = "X-Xiaoshu-Product"
	XiaoshuChannelHeader = "X-Xiaoshu-Channel"
	XiaoshuShopHeader    = "X-Xiaoshu-Shop"

	XiaoshuProductKey = "xiaoshu_product"
	XiaoshuChannelKey = "xiaoshu_channel"
	XiaoshuShopKey    = "xiaoshu_shop"
)

var xiaoshuProducts = map[string]bool{
	"ecommerce": true,
	"wechat":    true,
	"wecom":     true,
	"boss":      true,
}

var xiaoshuChannels = map[string]bool{
	"douyin":  true, // 抖店
	"pdd":     true, // 拼多多
	"qn":      true, // 淘宝/千牛
	"ks":      true, // 快手
	"wx":      true, // 视频号
	"xhs":     true, // 小红书
	"jd":      true, // 京东
	"ali1688": true, // 1688
	"wechat":  true, // 微信客服
	"wecom":   true, // 企业微信
	"boss":    true, // BOSS直聘
}

// SetWorkbenchAttributionHeaders binds attribution to an already authorized
// platform, rather than trusting optional client attribution headers.
func SetWorkbenchAttributionHeaders(headers http.Header, module string) {
	channel := map[string]string{"wechat": "wechat", "wecom": "wecom", "douyin": "douyin", "taobao": "qn", "shipinhao": "wx", "kuaishou": "ks", "xiaohongshu": "xhs", "pinduoduo": "pdd", "jingdong": "jd", "ali1688": "ali1688", "boss": "boss"}[module]
	if channel == "" {
		headers.Del(XiaoshuProductHeader)
		headers.Del(XiaoshuChannelHeader)
		return
	}
	product := module
	if product != "wechat" && product != "wecom" && product != "boss" {
		product = "ecommerce"
	}
	headers.Set(XiaoshuProductHeader, product)
	headers.Set(XiaoshuChannelHeader, channel)
	if module == "boss" {
		headers.Del(XiaoshuShopHeader)
	}
}

func normalizeXiaoshuToken(value string, allowed map[string]bool, maxLen int) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || len(value) > maxLen || !allowed[value] {
		return ""
	}
	return value
}

func normalizeXiaoshuShop(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 128 {
		return ""
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '-' || r == '_' || r == '.' || r == ':':
		default:
			return ""
		}
	}
	return value
}

// RecordXiaoshuAttribution copies validated attribution headers into the log's
// admin scope. It never fails a request: malformed or missing headers are
// simply not attributed.
func RecordXiaoshuAttribution(c *gin.Context, other *LogOther) {
	if c == nil || c.Request == nil || other == nil {
		return
	}
	product := normalizeXiaoshuToken(c.GetHeader(XiaoshuProductHeader), xiaoshuProducts, 24)
	channel := normalizeXiaoshuToken(c.GetHeader(XiaoshuChannelHeader), xiaoshuChannels, 24)
	shop := normalizeXiaoshuShop(c.GetHeader(XiaoshuShopHeader))
	if product != "" {
		other.SetAdmin(XiaoshuProductKey, product)
	}
	if channel != "" {
		other.SetAdmin(XiaoshuChannelKey, channel)
	}
	if shop != "" {
		other.SetAdmin(XiaoshuShopKey, shop)
	}
}
