package controller

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func workbenchModuleOperator(c *gin.Context) (model.AuthSessionIdentity, bool) {
	setAuthNoStore(c)
	identity, ok := middleware.GetSessionAuthIdentity(c)
	if ok && common.WorkbenchProductOnly() {
		_, operator, err := service.ValidateLoginSession(identity)
		if err == nil && operator.Role == common.RoleRootUser {
			return identity, true
		}
	}
	c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"success": false, "code": "MODULE_ADMIN_REQUIRED", "message": "请使用管理员登录会话管理平台权限"})
	return identity, false
}

func ListWorkbenchUserModules(c *gin.Context) {
	if _, ok := workbenchModuleOperator(c); !ok {
		return
	}
	parts := strings.Split(c.Query("user_ids"), ",")
	if len(parts) > 200 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	items := make([]model.WorkbenchModuleGrant, 0, len(parts))
	for _, part := range parts {
		id, err := strconv.Atoi(part)
		if err != nil || id <= 0 {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return
		}
		grant, err := model.WorkbenchModuleGrants(model.DB, id)
		if err != nil {
			WorkbenchLicenseError(c, err)
			return
		}
		items = append(items, grant)
	}
	common.ApiSuccess(c, gin.H{"items": items})
}

func UpdateWorkbenchUserModules(c *gin.Context) {
	identity, ok := workbenchModuleOperator(c)
	if !ok {
		return
	}
	var request struct {
		UserID   int      `json:"user_id"`
		Modules  []string `json:"modules"`
		Revision *int64   `json:"revision"`
	}
	if c.ShouldBindJSON(&request) != nil || request.Revision == nil || request.Modules == nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	grant, err := model.SetWorkbenchModules(identity, request.UserID, request.Modules, *request.Revision)
	if err != nil {
		status := http.StatusForbidden
		if errors.Is(err, model.ErrWorkbenchModuleConflict) {
			status = http.StatusConflict
		}
		c.JSON(status, gin.H{"success": false, "code": "MODULE_UPDATE_REJECTED", "message": "平台权限已变化或账户不可操作，请刷新后重试"})
		return
	}
	common.ApiSuccess(c, grant)
}

// The complete permission snapshot is signed and bound to this login and nonce.
func GetWorkbenchModules(c *gin.Context) {
	license := c.MustGet("workbench_license").(*model.WorkbenchLicense)
	grant, err := model.WorkbenchModuleGrants(model.DB, license.UserID)
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	key, err := service.WorkbenchSigningKey()
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	origin, err := service.WorkbenchPublicOrigin()
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	sid := ""
	if value, ok := c.Get("workbench_account_session"); ok {
		sid = value.(*model.WorkbenchSession).ParentSID
	}
	now := time.Now().Unix()
	envelope, err := service.SignWorkbenchModuleGrant(key, gin.H{"product": "wechat-service", "purpose": "modules-v1", "origin": origin,
		"user_id": license.UserID, "parent_sid": sid, "modules": grant.Modules, "revision": grant.Revision,
		"issued_at": now, "lease_until": now + 30, "nonce": c.GetHeader("X-Workbench-Nonce")})
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"grant": envelope})
}
