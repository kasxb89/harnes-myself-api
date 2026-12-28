package middleware

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestXiaoshuSortedQueryDecodesAndSorts(t *testing.T) {
	require.Equal(t, "", XiaoshuSortedQuery(""))
	require.Equal(t, "a=1&b=2", XiaoshuSortedQuery("b=2&a=1"))
	require.Equal(t, "a=中文&b=x", XiaoshuSortedQuery("b=x&a=%E4%B8%AD%E6%96%87"))
}

func TestXiaoshuAuthMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	original := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = original })
	require.NoError(t, db.AutoMigrate(&model.XiaoshuSession{}, &model.User{}))

	user := model.User{
		Username: "xsmw-user",
		Password: "unused",
		Role:     common.RoleCommonUser,
		Status:   common.UserStatusEnabled,
		Group:    "default",
		AffCode:  "xsmw-aff",
	}
	require.NoError(t, db.Create(&user).Error)
	access, _, err := model.CreateXiaoshuSession(&user, "+8613800000000")
	require.NoError(t, err)

	router := gin.New()
	router.Use(XiaoshuAuth())
	router.GET("/admin/ping", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true, "user": c.GetInt("xiaoshu_user_id")})
	})

	call := func(timestamp, rawQuery, token, sign string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/admin/ping?"+rawQuery, nil)
		request.Header.Set("token", token)
		request.Header.Set("timestamp", timestamp)
		request.Header.Set("sign", sign)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	now := strconv.FormatInt(time.Now().Unix(), 10)
	query := "b=2&a=1"
	sign := XiaoshuSign(access, now, "/admin/ping", "a=1&b=2")
	require.Equal(t, http.StatusOK, call(now, query, access, sign).Code)

	require.Equal(t, http.StatusUnauthorized, call(now, query, access, "deadbeef").Code)
	require.Equal(t, http.StatusUnauthorized, call(now, query, "short", sign).Code)

	stale := strconv.FormatInt(time.Now().Unix()-3600, 10)
	staleSign := XiaoshuSign(access, stale, "/admin/ping", "a=1&b=2")
	require.Equal(t, http.StatusUnauthorized, call(stale, query, access, staleSign).Code)
}
