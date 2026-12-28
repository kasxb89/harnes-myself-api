package middleware

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

const xiaoshuTimestampSkewSeconds = int64(300)

// XiaoshuSortedQuery rebuilds the client's signing string: keys sorted
// ascending, values decoded and never re-encoded.
func XiaoshuSortedQuery(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	type pair struct{ key, value string }
	pairs := make([]pair, 0, strings.Count(rawQuery, "&")+1)
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			continue
		}
		key, value, _ := strings.Cut(part, "=")
		decodedKey, errKey := url.QueryUnescape(key)
		decodedValue, errValue := url.QueryUnescape(value)
		if errKey != nil || errValue != nil {
			decodedKey, decodedValue = key, value
		}
		pairs = append(pairs, pair{decodedKey, decodedValue})
	}
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].key < pairs[j].key })
	parts := make([]string, 0, len(pairs))
	for _, item := range pairs {
		parts = append(parts, item.key+"="+item.value)
	}
	return strings.Join(parts, "&")
}

// XiaoshuSign mirrors the desktop client's admin signature:
// MD5(token + timestamp + path + optional "?" + sortedQuery).
func XiaoshuSign(token, timestamp, path, sortedQuery string) string {
	raw := token + timestamp + path
	if sortedQuery != "" {
		raw += "?" + sortedQuery
	}
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func xiaoshuTimestampValid(raw string) bool {
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return false
	}
	// The desktop client sends Date.now() (milliseconds); accept seconds too.
	if value > 1_000_000_000_000 {
		value /= 1000
	}
	now := time.Now().Unix()
	skew := now - value
	if skew < 0 {
		skew = -skew
	}
	return skew <= xiaoshuTimestampSkewSeconds
}

func xiaoshuReject(c *gin.Context, status int, message string) {
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatusJSON(status, gin.H{"message": message, "success": false})
}

// XiaoshuAuth verifies the desktop signature and resolves its session.
func XiaoshuAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		token := c.GetHeader("token")
		if token == "" {
			if auth := c.GetHeader("Authorization"); strings.HasPrefix(auth, "Bearer ") {
				token = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
			}
		}
		timestamp := c.GetHeader("timestamp")
		signature := strings.ToLower(strings.TrimSpace(c.GetHeader("sign")))
		if token == "" || timestamp == "" || signature == "" {
			xiaoshuReject(c, http.StatusUnauthorized, "登录已失效，请重新登录")
			return
		}
		if !xiaoshuTimestampValid(timestamp) {
			xiaoshuReject(c, http.StatusUnauthorized, "请求已过期，请重新登录")
			return
		}
		expected := XiaoshuSign(token, timestamp, c.Request.URL.Path, XiaoshuSortedQuery(c.Request.URL.RawQuery))
		if subtle.ConstantTimeCompare([]byte(signature), []byte(expected)) != 1 {
			xiaoshuReject(c, http.StatusUnauthorized, "登录签名无效，请重新登录")
			return
		}
		session, err := model.LookupXiaoshuSession(token)
		if err != nil {
			xiaoshuReject(c, http.StatusUnauthorized, "登录已失效，请重新登录")
			return
		}
		c.Set("xiaoshu_user_id", session.UserId)
		c.Set("xiaoshu_company_id", session.CompanyId)
		c.Set("xiaoshu_phone", session.Phone)
		c.Next()
	}
}

// XiaoshuTokenOwner keeps the relay credential on the same account as the
// signed desktop session, so one user cannot spend another user's token.
func XiaoshuTokenOwner() gin.HandlerFunc {
	return func(c *gin.Context) {
		userId := c.GetInt("xiaoshu_user_id")
		if userId <= 0 || c.GetInt("id") != userId {
			xiaoshuReject(c, http.StatusForbidden, "中转凭证与登录账户不一致")
			return
		}
		c.Next()
	}
}
