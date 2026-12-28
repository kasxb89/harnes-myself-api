package controller

import (
	"errors"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func ListPhoneLoginGrants(c *gin.Context) {
	setAuthNoStore(c)
	if common.WorkbenchProductOnly() {
		identity, ok := middleware.GetSessionAuthIdentity(c)
		if !ok {
			common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
			return
		}
		_, user, err := service.ValidateLoginSession(identity)
		if err != nil || user.Role != common.RoleRootUser {
			common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
			return
		}
	}
	page := common.GetPageQuery(c)
	query := model.DB.Model(&model.PhoneLoginGrant{})
	if phone := c.Query("phone_e164"); phone != "" {
		query = query.Where("phone_e164 = ?", phone)
	}
	var total int64
	var grants []model.PhoneLoginGrant
	if err := query.Count(&total).Error; err != nil {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Please try again later."))
		return
	}
	if err := query.Order("issued_at DESC, phone_e164").Offset(page.GetStartIdx()).Limit(page.GetPageSize()).Find(&grants).Error; err != nil {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Please try again later."))
		return
	}
	page.SetTotal(int(total))
	views := make([]struct {
		model.PhoneLoginGrant
		Code string `json:"code,omitempty"`
	}, len(grants))
	for i := range grants {
		code, err := grants[i].FixedCodeForDisplay()
		if err != nil {
			common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Please try again later."))
			return
		}
		views[i].PhoneLoginGrant, views[i].Code = grants[i], code
	}
	page.SetItems(views)
	common.ApiSuccess(c, struct {
		*common.PageInfo
		WorkbenchProductOnly bool `json:"workbench_product_only"`
	}{page, common.WorkbenchProductOnly()})
}

func ManagePhoneLoginGrant(c *gin.Context) {
	setAuthNoStore(c)
	var request service.PhoneLoginGrantContext
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if common.DecodeJson(c.Request.Body, &request) != nil || !common.IsManualLoginPhone(request.PhoneE164) || (request.Action != "issue" && request.Action != "issue_fixed" && request.Action != "revoke") || common.WorkbenchProductOnly() && request.Action == "issue" {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	authorization := requireAdminUserProof(c, service.VerificationScopeAdminPhoneGrant, request)
	if authorization == nil {
		return
	}
	if request.Action == "revoke" {
		if err := model.RevokePhoneLoginGrant(request.PhoneE164, authorization.AuthSessionIdentity); err != nil {
			common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Please try again later."))
			return
		}
		recordManageAudit(c, "phone_login_grant.revoke", map[string]any{"phone_e164": request.PhoneE164})
		common.ApiSuccess(c, nil)
		return
	}
	var grant *model.PhoneLoginGrant
	var code string
	var err error
	if request.Action == "issue_fixed" {
		grant, code, err = model.IssueFixedPhoneLoginGrant(request.PhoneE164, authorization.AuthSessionIdentity)
	} else {
		grant, code, err = model.IssuePhoneLoginGrant(request.PhoneE164, authorization.AuthSessionIdentity)
	}
	if errors.Is(err, model.ErrPhoneGrantNotAllowed) {
		message := "Manual phone login is restricted to ordinary international accounts"
		if common.WorkbenchProductOnly() {
			message = "Manual phone login is restricted to ordinary whitelisted accounts"
		}
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage(message))
		return
	}
	if err != nil {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Please try again later."))
		return
	}
	// Issuance requires step-up. Product codes may subsequently be read through
	// the live-root list; generic audits never store response bodies or codes.
	recordManageAudit(c, "phone_login_grant.issue", map[string]any{"phone_e164": request.PhoneE164, "expires_at": grant.ExpiresAt, "code_kind": grant.CodeKind})
	common.ApiSuccess(c, gin.H{"grant": grant, "code": code})
}
