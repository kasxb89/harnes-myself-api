package controller

import (
	"crypto/ed25519"
	"encoding/base64"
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

func WorkbenchLicenseError(c *gin.Context, err error) {
	status, code, message := http.StatusServiceUnavailable, "LICENSE_UNAVAILABLE", "Product activation is temporarily unavailable."
	if errors.Is(err, model.ErrWorkbenchDenied) {
		status, code, message = http.StatusUnauthorized, "LICENSE_INVALID", "Activation or device verification failed."
	}
	if errors.Is(err, model.ErrWorkbenchReplaced) {
		status, code, message = http.StatusUnauthorized, "ACCOUNT_SIGNED_IN_ELSEWHERE", "This account was signed in on another device."
	}
	if errors.Is(err, model.ErrUserSessionInactive) {
		status, code, message = http.StatusUnauthorized, "AUTH_SESSION_REVOKED", "Login session has been revoked, please sign in again"
	}
	setAuthNoStore(c)
	c.AbortWithStatusJSON(status, gin.H{"success": false, "code": code, "message": message})
}

func ListWorkbenchLicenses(c *gin.Context) {
	setAuthNoStore(c)
	key, err := service.WorkbenchSigningKey()
	publicKey := ""
	if err == nil {
		publicKey = base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	}
	page := common.GetPageQuery(c)
	var total int64
	var licenses []model.WorkbenchLicense
	if err = model.DB.Model(&model.WorkbenchLicense{}).Count(&total).Error; err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	if err = model.DB.Order("id DESC").Limit(page.GetPageSize()).Offset(page.GetStartIdx()).Find(&licenses).Error; err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"items": licenses, "total": total,
		"account_required":   common.WorkbenchProductOnly(),
		"phone_login_ready":  common.PhoneLoginReady() && !common.PhoneSmsDevBypass,
		"wechat_pay_ready":   isWechatTopUpEnabled(),
		"signing_public_key": publicKey})
}

func IssueWorkbenchLicense(c *gin.Context) {
	setAuthNoStore(c)
	if _, err := service.WorkbenchSigningKey(); err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	if _, err := service.WorkbenchPublicOrigin(); err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	var request service.WorkbenchLicenseIssueContext
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if common.DecodeJson(c.Request.Body, &request) != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	authorization := requireAdminUserProof(c, service.VerificationScopeWorkbenchLicenseIssue, request)
	if authorization == nil {
		return
	}
	var license *model.WorkbenchLicense
	var code string
	var err error
	if request.UserID > 0 {
		license, code, err = model.IssueWorkbenchUserLicense(request.UserID, request.DurationDays, time.Now().Unix(), authorization.AuthSessionIdentity)
	} else {
		license, code, err = model.IssueWorkbenchLicense(request.Name, request.TokenID, request.ExpiresAt, time.Now().Unix(), authorization.AuthSessionIdentity)
	}
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	recordManageAudit(c, "workbench_license.issue", map[string]any{"license_id": license.ID, "token_id": license.TokenID})
	common.ApiSuccess(c, gin.H{"license": license, "activation_code": code})
}

func ListWorkbenchUserLicenses(c *gin.Context) {
	setAuthNoStore(c)
	identity, ok := middleware.GetSessionAuthIdentity(c)
	if !ok || !common.WorkbenchProductOnly() {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}
	_, operator, err := service.ValidateLoginSession(identity)
	if err != nil || operator.Role != common.RoleRootUser {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}
	parts := strings.Split(c.Query("user_ids"), ",")
	if len(parts) == 0 || len(parts) > 200 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	ids := make([]int, 0, len(parts))
	for _, part := range parts {
		id, parseErr := strconv.Atoi(part)
		if parseErr != nil || id <= 0 {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return
		}
		ids = append(ids, id)
	}
	var licenses []model.WorkbenchLicense
	if err := model.DB.Where("user_id IN ?", ids).Order("id DESC").Find(&licenses).Error; err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	type view struct {
		ID           int    `json:"id"`
		UserID       int    `json:"user_id"`
		Code         string `json:"code"`
		Status       string `json:"status"`
		DurationDays int    `json:"duration_days"`
		BoundAt      int64  `json:"bound_at"`
		ExpiresAt    int64  `json:"expires_at"`
	}
	items := make([]view, 0, len(ids))
	seen := make(map[int]bool)
	for _, license := range licenses {
		if seen[license.UserID] {
			continue
		}
		seen[license.UserID] = true
		code, err := license.ActivationCodeForDisplay()
		if err != nil {
			WorkbenchLicenseError(c, err)
			return
		}
		items = append(items, view{ID: license.ID, UserID: license.UserID, Code: code, Status: license.Status, DurationDays: license.DurationDays, BoundAt: license.BoundAt, ExpiresAt: license.ExpiresAt})
	}
	common.ApiSuccess(c, gin.H{"items": items})
}

func ManageWorkbenchLicense(c *gin.Context) {
	setAuthNoStore(c)
	var request service.WorkbenchLicenseManageContext
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if common.DecodeJson(c.Request.Body, &request) != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	authorization := requireAdminUserProof(c, service.VerificationScopeWorkbenchLicenseManage, request)
	if authorization == nil {
		return
	}
	if err := model.ManageWorkbenchLicense(request.ID, request.Action, time.Now().Unix(), authorization.AuthSessionIdentity); err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	recordManageAudit(c, "workbench_license."+request.Action, map[string]any{"license_id": request.ID})
	common.ApiSuccess(c, nil)
}

func WorkbenchActivationChallenge(c *gin.Context) {
	setAuthNoStore(c)
	if _, err := service.WorkbenchSigningKey(); err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	if _, err := service.WorkbenchPublicOrigin(); err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	var request struct {
		PublicKey string                  `json:"public_key"`
		Hardware  model.WorkbenchHardware `json:"hardware"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if common.DecodeJson(c.Request.Body, &request) != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	account, _ := c.Get("workbench_account")
	identity, _ := account.(model.AuthSessionIdentity)
	nonce, expiresAt, err := model.NewWorkbenchChallenge(request.PublicKey, request.Hardware, time.Now().Unix(), identity)
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	hardwareHash, _ := request.Hardware.Fingerprint()
	proof, err := service.WorkbenchChallengeProof(nonce, request.PublicKey, hardwareHash, expiresAt)
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"challenge": nonce, "expires_at": expiresAt, "proof": proof})
}

func WorkbenchActivate(c *gin.Context) {
	setAuthNoStore(c)
	if _, err := service.WorkbenchPublicOrigin(); err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	var request struct {
		Code      string `json:"activation_code"`
		Challenge string `json:"challenge"`
		Signature string `json:"signature"`
		LicenseID int    `json:"license_id"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if common.DecodeJson(c.Request.Body, &request) != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	if _, err := service.WorkbenchSigningKey(); err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	now := time.Now().Unix()
	account, _ := c.Get("workbench_account")
	identity, _ := account.(model.AuthSessionIdentity)
	license, token, expiresAt, err := model.ExchangeWorkbenchLicense(request.Code, request.Challenge, request.Signature, now,
		model.WorkbenchAccountBinding{Identity: identity, ResumeID: request.LicenseID})
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	lease, err := service.WorkbenchLease(license, request.Challenge, now)
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"session_token": token, "session_expires_at": expiresAt, "lease": lease})
}

func CheckWorkbenchLicense(c *gin.Context) {
	license, ok := c.MustGet("workbench_license").(*model.WorkbenchLicense)
	if !ok {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	var lease map[string]string
	var err error
	if value, ok := c.Get("workbench_account_session"); ok {
		lease, err = service.WorkbenchAccountLease(license, value.(*model.WorkbenchSession), c.GetHeader("X-Workbench-Nonce"), time.Now().Unix())
	} else {
		lease, err = service.WorkbenchLease(license, c.GetHeader("X-Workbench-Nonce"), time.Now().Unix())
	}
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	setAuthNoStore(c)
	common.ApiSuccess(c, gin.H{"lease": lease})
}
