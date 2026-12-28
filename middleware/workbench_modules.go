package middleware

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

func RequireWorkbenchModule(c *gin.Context, userID int, module string) bool {
	err := model.RequireWorkbenchModule(model.DB, userID, module)
	if err == nil {
		return true
	}
	status, code, message := http.StatusForbidden, "MODULE_NOT_GRANTED", "当前账户未开通此客服平台"
	if !errors.Is(err, model.ErrWorkbenchModuleDenied) {
		status, code, message = http.StatusServiceUnavailable, "MODULE_UNAVAILABLE", "平台权限暂时无法核对"
	}
	c.AbortWithStatusJSON(status, gin.H{"success": false, "code": code, "message": message})
	return false
}

func WorkbenchModuleRelayAuth(endpoint string) gin.HandlerFunc {
	return func(c *gin.Context) { WorkbenchLicenseAuth("/modules/"+c.Param("module")+endpoint, true)(c) }
}

// Platform-specific commerce requests share this gate. Account-wide lists
// are separately filtered by the controller, leaving account settings usable.
func XiaoshuModuleAccess() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !common.WorkbenchProductOnly() {
			c.Next()
			return
		}
		path := strings.TrimPrefix(c.Request.URL.Path, "/admin/")
		if strings.HasPrefix(c.Request.URL.Path, "/xiaoshu-relay/") {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"success": false, "code": "MODULE_REQUIRED", "message": "请使用工作台分平台中转"})
			return
		}
		module := ""
		for _, code := range []string{"dd", "pigeon", "qn", "wx", "ks", "xhs", "pdd", "jd", "ali1688"} {
			if strings.HasPrefix(path, code+"/") || strings.HasPrefix(path, code+"Shop") || strings.HasPrefix(path, code+"Chat") || strings.HasPrefix(path, code+"Product") || strings.HasPrefix(path, code+"Material") || strings.HasPrefix(path, code+"Staff") {
				module = model.WorkbenchModuleForPlatform(code)
				break
			}
		}
		if module == "" && c.Request.Method == http.MethodPost && strings.Contains(c.GetHeader("Content-Type"), "application/json") {
			data, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20))
			if err != nil {
				c.AbortWithStatus(http.StatusRequestEntityTooLarge)
				return
			}
			c.Request.Body = io.NopCloser(bytes.NewReader(data))
			var body map[string]any
			if common.Unmarshal(data, &body) == nil {
				if value, ok := body["platform"].(string); ok {
					module = model.WorkbenchModuleForPlatform(value)
					if module == "" && model.WorkbenchModuleValid(value) {
						module = value
					}
				}
				if value, ok := body["platformId"].(float64); ok {
					module = map[float64]string{1: "douyin", 2: "taobao", 3: "shipinhao", 4: "kuaishou", 5: "xiaohongshu", 6: "pinduoduo", 8: "jingdong", 9: "ali1688"}[value]
				}
			}
		}
		if module != "" && !RequireWorkbenchModule(c, c.GetInt("xiaoshu_user_id"), module) {
			return
		}
		c.Next()
	}
}
