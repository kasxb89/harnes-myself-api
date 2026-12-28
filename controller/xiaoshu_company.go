package controller

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

// The independent workbench maps a company workspace to the signed-in account.
// Caller-supplied company ids never select another account or grant a plan.
func XiaoshuGetCompany(c *gin.Context) {
	userID := XiaoshuCompany(c)
	if userID <= 0 {
		xiaoshuAuthError(c, http.StatusUnauthorized, "请先登录工作台账户")
		return
	}
	if raw := c.Query("companyId"); raw != "" {
		requested, err := strconv.Atoi(raw)
		if err != nil || requested != userID {
			xiaoshuAuthError(c, http.StatusForbidden, "公司不属于当前账户")
			return
		}
	}
	user, err := model.GetUserById(userID, false)
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "公司资料暂时不可用，请稍后重试")
		return
	}
	if user.Status != common.UserStatusEnabled {
		xiaoshuAuthError(c, http.StatusForbidden, "账户已停用")
		return
	}
	name := strings.TrimSpace(user.DisplayName)
	if name == "" {
		name = user.Username
		if user.PhoneE164 != nil {
			digits := strings.Map(func(r rune) rune {
				if r >= '0' && r <= '9' {
					return r
				}
				return -1
			}, *user.PhoneE164)
			if user.Username == "ys"+digits {
				name = strings.TrimPrefix(*user.PhoneE164, "+86")
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"id": userID, "name": name, "canceled": 0})
}
