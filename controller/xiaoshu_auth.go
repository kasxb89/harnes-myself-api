package controller

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

// Desktop compatibility auth for the Xiaoshu client. The client signs /auth
// requests with MD5(timestamp+path?query) and /admin requests with
// MD5(token+timestamp+path?query); this layer issues its own opaque session
// pair and keeps the workbench account identity.

var xiaoshuPhonePattern = regexp.MustCompile(`^[0-9]{6,15}$`)

func xiaoshuNormalizePhone(raw string) string {
	phone := strings.TrimSpace(raw)
	if strings.HasPrefix(phone, "+") {
		return phone
	}
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, phone)
	if len(digits) == 11 && strings.HasPrefix(digits, "1") {
		return "+86" + digits
	}
	if len(digits) >= 6 && len(digits) <= 15 {
		return "+" + digits
	}
	return ""
}

func xiaoshuAuthError(c *gin.Context, status int, message string) {
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatusJSON(status, gin.H{"success": false, "message": message})
}

func xiaoshuLoginPayload(user *model.User, phone, access, refresh string) gin.H {
	now := time.Now().Unix()
	companyId := user.Id
	display := user.DisplayName
	if display == "" {
		display = user.Username
	}
	return gin.H{
		"token":              access,
		"refreshToken":       refresh,
		"tokenExpire":        now + model.XiaoshuAccessTTL,
		"refreshTokenExpire": now + model.XiaoshuRefreshTTL,
		"loginUserVo": gin.H{
			"user": gin.H{
				"id":         user.Id,
				"name":       display,
				"username":   user.Username,
				"phone":      phone,
				"phone_e164": phone,
				"companyId":  companyId,
				"role":       user.Role,
			},
			"company": gin.H{"id": companyId, "name": display},
		},
	}
}

// XiaoshuSendVerifyCode is a no-op in fixed-code mode: the workbench whitelist
// owns the reusable code, so there is nothing to send.
func XiaoshuSendVerifyCode(c *gin.Context) {
	var request struct {
		Phone string `json:"phone"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if common.DecodeJson(c.Request.Body, &request) != nil {
		xiaoshuAuthError(c, http.StatusBadRequest, "请输入正确的手机号")
		return
	}
	phone := xiaoshuNormalizePhone(request.Phone)
	if phone == "" {
		xiaoshuAuthError(c, http.StatusBadRequest, "请输入正确的手机号")
		return
	}
	c.JSON(http.StatusOK, gin.H{"sent": true, "phone": phone, "mode": "fixed"})
}

// XiaoshuSignIn verifies the whitelist fixed code and issues the desktop session.
func XiaoshuSignIn(c *gin.Context) {
	var request struct {
		Phone      string `json:"phone"`
		VerifyCode string `json:"verifyCode"`
		CompanyId  int    `json:"companyId"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	if common.DecodeJson(c.Request.Body, &request) != nil {
		xiaoshuAuthError(c, http.StatusBadRequest, "登录参数无效")
		return
	}
	phone := xiaoshuNormalizePhone(request.Phone)
	code := strings.TrimSpace(request.VerifyCode)
	if phone == "" || !xiaoshuPhonePattern.MatchString(strings.TrimPrefix(phone, "+")) {
		xiaoshuAuthError(c, http.StatusBadRequest, "请输入正确的手机号")
		return
	}
	if code == "" {
		xiaoshuAuthError(c, http.StatusBadRequest, "请输入验证码")
		return
	}
	user, err := model.VerifyXiaoshuFixedCode(phone, code)
	if err != nil {
		if errors.Is(err, model.ErrPhoneCodeInvalid) {
			xiaoshuAuthError(c, http.StatusUnauthorized, "验证码不正确或已过期")
			return
		}
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "登录服务暂时不可用，请稍后重试")
		return
	}
	access, refresh, err := model.CreateXiaoshuSession(user, phone)
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "登录服务暂时不可用，请稍后重试")
		return
	}
	model.UpdateUserLastLoginAt(user.Id)
	c.JSON(http.StatusOK, xiaoshuLoginPayload(user, phone, access, refresh))
}

// XiaoshuSignInWithPassword verifies the digest the desktop hashes before
// sending. Accounts without a desktop password must use the fixed code first.
func XiaoshuSignInWithPassword(c *gin.Context) {
	var request struct {
		Phone     string `json:"phone"`
		Password  string `json:"password"`
		CompanyId int    `json:"companyId"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	if common.DecodeJson(c.Request.Body, &request) != nil {
		xiaoshuAuthError(c, http.StatusBadRequest, "登录参数无效")
		return
	}
	phone := xiaoshuNormalizePhone(request.Phone)
	password := strings.TrimSpace(request.Password)
	if phone == "" || len(password) != 64 {
		xiaoshuAuthError(c, http.StatusBadRequest, "请输入正确的手机号和密码")
		return
	}
	user, err := model.FindXiaoshuUserByPhone(phone)
	if err != nil {
		xiaoshuAuthError(c, http.StatusUnauthorized, "手机号或密码错误")
		return
	}
	err = model.CheckXiaoshuPassword(user.Id, password)
	if errors.Is(err, model.ErrXiaoshuCredentialAbsent) {
		xiaoshuAuthError(c, http.StatusBadRequest, "该账号尚未设置桌面密码，请使用验证码登录")
		return
	}
	if err != nil {
		xiaoshuAuthError(c, http.StatusUnauthorized, "手机号或密码错误")
		return
	}
	access, refresh, err := model.CreateXiaoshuSession(user, phone)
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "登录服务暂时不可用，请稍后重试")
		return
	}
	model.UpdateUserLastLoginAt(user.Id)
	c.JSON(http.StatusOK, xiaoshuLoginPayload(user, phone, access, refresh))
}

// XiaoshuRefreshToken rotates the desktop pair.
func XiaoshuRefreshToken(c *gin.Context) {
	var request struct {
		RefreshToken string `json:"refreshToken"`
		UserId       int    `json:"userId"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if common.DecodeJson(c.Request.Body, &request) != nil {
		xiaoshuAuthError(c, http.StatusBadRequest, "登录参数无效")
		return
	}
	access, refresh, session, err := model.RotateXiaoshuSession(strings.TrimSpace(request.RefreshToken), request.UserId)
	if err != nil {
		xiaoshuAuthError(c, http.StatusUnauthorized, "登录已失效，请重新登录")
		return
	}
	now := time.Now().Unix()
	c.JSON(http.StatusOK, gin.H{
		"token":              access,
		"refreshToken":       refresh,
		"tokenExpire":        now + model.XiaoshuAccessTTL,
		"refreshTokenExpire": now + model.XiaoshuRefreshTTL,
		"userId":             session.UserId,
	})
}

// XiaoshuUpdatePassword stores a desktop password (already SHA-256 hashed by
// the client). Requires an authenticated /admin session.
func XiaoshuUpdatePassword(c *gin.Context) {
	var request struct {
		Password string `json:"password"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if common.DecodeJson(c.Request.Body, &request) != nil {
		xiaoshuAuthError(c, http.StatusBadRequest, "密码参数无效")
		return
	}
	userId := c.GetInt("xiaoshu_user_id")
	if userId <= 0 || len(strings.TrimSpace(request.Password)) != 64 {
		xiaoshuAuthError(c, http.StatusBadRequest, "密码参数无效")
		return
	}
	if err := model.SetXiaoshuPassword(userId, strings.TrimSpace(request.Password)); err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "密码保存失败，请稍后重试")
		return
	}
	c.JSON(http.StatusOK, gin.H{"updated": true})
}

// XiaoshuHandoff issues a desktop session for the currently signed-in
// workbench account. It lets the embedded client skip its own login page once
// the user has authenticated in the workbench.
func XiaoshuHandoff(c *gin.Context) {
	identity, ok := c.Get("workbench_account")
	if !ok {
		xiaoshuAuthError(c, http.StatusForbidden, "请先登录小澍账号")
		return
	}
	sessionIdentity, ok := identity.(model.AuthSessionIdentity)
	if !ok || sessionIdentity.UserID <= 0 {
		xiaoshuAuthError(c, http.StatusForbidden, "请先登录小澍账号")
		return
	}
	user, err := model.GetSelfUserById(sessionIdentity.UserID)
	if err != nil || user.PhoneE164 == nil || *user.PhoneE164 == "" {
		xiaoshuAuthError(c, http.StatusBadRequest, "当前账户未绑定手机号")
		return
	}
	access, refresh, err := model.CreateXiaoshuSession(user, *user.PhoneE164)
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "登录服务暂时不可用，请稍后重试")
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": xiaoshuLoginPayload(user, *user.PhoneE164, access, refresh)})
}
