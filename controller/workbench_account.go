package controller

import (
	"math"
	"net/http"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
)

func WorkbenchCapabilities(c *gin.Context) {
	setAuthNoStore(c)
	product := common.WorkbenchProductOnly()
	mode := "device"
	phoneMode, codeLength := "sms", 6
	if product {
		mode = "account"
	}
	if common.WorkbenchPhoneWhitelist() {
		phoneMode, codeLength = "whitelist_fixed", model.PhoneLoginFixedCodeLength
	}
	common.ApiSuccess(c, gin.H{"account_required": product, "phone_login_ready": product && common.PhoneLoginReady(),
		"phone_login_mode": phoneMode, "phone_code_length": codeLength,
		"authorization_mode": mode, "single_device": product, "activation_required": true,
		"wechat_pay_ready":             product && isWechatTopUpEnabled(),
		"password_encryption_required": common.PasswordLoginEncryptionEnabled})
}

func GetWorkbenchAccount(c *gin.Context) {
	setAuthNoStore(c)
	identity := c.MustGet("workbench_account").(model.AuthSessionIdentity)
	var user model.User
	if model.DB.First(&user, identity.UserID).Error != nil || (user.PhoneE164 == nil || *user.PhoneE164 == "") {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	var licenses []model.WorkbenchLicense
	if model.DB.Where("user_id = ?", user.Id).Order("id DESC").Limit(100).Find(&licenses).Error != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchUnavailable)
		return
	}
	// Display uses the same configured FX as checkout. Invalid FX stays
	// unavailable, never a fabricated zero balance or default conversion.
	var balance any
	rate := operation_setting.USDExchangeRate
	if rate > 0 && !math.IsNaN(rate) && !math.IsInf(rate, 0) && common.QuotaPerUnit > 0 && !math.IsInf(common.QuotaPerUnit, 0) && !math.IsNaN(common.QuotaPerUnit) {
		balance = decimal.NewFromInt(int64(user.Quota)).Div(decimal.NewFromFloat(common.QuotaPerUnit)).Mul(decimal.NewFromFloat(rate)).StringFixed(2)
	}
	common.ApiSuccess(c, gin.H{"user_id": user.Id, "username": user.Username, "phone_e164": user.PhoneE164,
		"quota": user.Quota, "used_quota": user.UsedQuota, "balance_cny": balance, "licenses": licenses})
}

func SetWorkbenchCredentials(c *gin.Context) {
	setAuthNoStore(c)
	var request struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<10)
	if common.DecodeJson(c.Request.Body, &request) != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	identity := c.MustGet("workbench_account").(model.AuthSessionIdentity)
	if err := model.SetWorkbenchCredentials(identity, request.Username, request.Password, time.Now().Unix()); err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Verify your phone again before setting account credentials."))
		return
	}
	recordManageAudit(c, "workbench_account.credentials", map[string]any{"user_id": identity.UserID})
	common.ApiSuccess(c, gin.H{"login_required": true})
}

func RedeemWorkbenchAccount(c *gin.Context) {
	setAuthNoStore(c)
	var request struct {
		Code string `json:"activation_code"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<10)
	if common.DecodeJson(c.Request.Body, &request) != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	identity := c.MustGet("workbench_account").(model.AuthSessionIdentity)
	license, err := model.RedeemWorkbenchAccount(identity, request.Code, time.Now().Unix())
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	recordManageAudit(c, "workbench_account.redeem", map[string]any{"license_id": license.ID})
	common.ApiSuccess(c, gin.H{"license_id": license.ID, "expires_at": license.ExpiresAt})
}

func OpenWorkbenchAccountSession(c *gin.Context) {
	setAuthNoStore(c)
	if _, err := service.WorkbenchSigningKey(); err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	var proof model.WorkbenchAccountSessionProof
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if common.DecodeJson(c.Request.Body, &proof) != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	identity := c.MustGet("workbench_account").(model.AuthSessionIdentity)
	license, session, token, err := model.OpenWorkbenchAccountSession(identity, proof, time.Now().Unix())
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	lease, err := service.WorkbenchAccountLease(license, session, proof.Nonce, time.Now().Unix())
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"session_token": token, "session_expires_at": session.ExpiresAt, "lease": lease})
}
