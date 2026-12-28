package controller

import (
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func RegisterWorkbenchContext(c *gin.Context) {
	license := c.MustGet("workbench_license").(*model.WorkbenchLicense)
	var request struct {
		WechatHash string `json:"wechat_hash"`
		Platform   string `json:"platform"`
		Alias      string `json:"alias"`
	}
	if common.DecodeJson(c.Request.Body, &request) != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	if !middleware.RequireWorkbenchModule(c, license.UserID, request.Platform) {
		return
	}
	context, err := model.RegisterWorkbenchContext(license, request.WechatHash, request.Platform, request.Alias, time.Now().Unix())
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	common.ApiSuccess(c, context)
}

func ListWorkbenchContexts(c *gin.Context) {
	setAuthNoStore(c)
	var contexts []model.WorkbenchContext
	query := model.DB.Order("user_id ASC, id DESC").Limit(500)
	if raw := c.Query("user_id"); raw != "" {
		id, err := strconv.Atoi(raw)
		if err != nil || id <= 0 {
			WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
			return
		}
		query = query.Where("user_id = ?", id)
	}
	if query.Find(&contexts).Error != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchUnavailable)
		return
	}
	common.ApiSuccess(c, gin.H{"items": contexts})
}

func PrepareWorkbenchPackage(c *gin.Context) {
	setAuthNoStore(c)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2_100_000)
	var content model.WorkbenchPackageContent
	if common.DecodeJson(c.Request.Body, &content) != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	data, err := content.Encode()
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"content_hash": model.WorkbenchDigest(string(data)), "bytes": len(data)})
}

func PublishWorkbenchPackage(c *gin.Context) {
	setAuthNoStore(c)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2_100_000)
	var request struct {
		Binding service.WorkbenchPackagePublishContext `json:"binding"`
		Content model.WorkbenchPackageContent          `json:"content"`
	}
	if common.DecodeJson(c.Request.Body, &request) != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	data, err := request.Content.Encode()
	if err != nil || request.Binding.ContentHash != model.WorkbenchDigest(string(data)) {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	if _, err := service.WorkbenchSigningKey(); err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	identity := requireAdminUserProof(c, service.VerificationScopeWorkbenchPackagePublish, request.Binding)
	if identity == nil {
		return
	}
	version, err := model.PublishWorkbenchPackage(request.Binding.ContextID, request.Binding.SeriesID, request.Binding.ExpectedRevision, request.Content, identity.AuthSessionIdentity, time.Now().Unix())
	if err != nil {
		WorkbenchLicenseError(c, err)
		return
	}
	recordManageAudit(c, "workbench_package.publish", map[string]any{"context_id": version.ContextID, "package_id": version.ID, "revision": version.Revision, "document_count": len(request.Content.Documents)})
	common.ApiSuccess(c, version)
}

func ListWorkbenchPackages(c *gin.Context) {
	setAuthNoStore(c)
	id, err := strconv.Atoi(c.Param("context_id"))
	if err != nil || id <= 0 {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	rows, err := model.CurrentWorkbenchPackages(id)
	if err != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchUnavailable)
		return
	}
	common.ApiSuccess(c, gin.H{"items": rows})
}

func ReadWorkbenchPackage(c *gin.Context) {
	setAuthNoStore(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	var row model.WorkbenchPackage
	if model.DB.First(&row, id).Error != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	var content model.WorkbenchPackageContent
	if common.Unmarshal([]byte(row.Payload), &content) != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchUnavailable)
		return
	}
	common.ApiSuccess(c, gin.H{"package": row, "content": content})
}

func WorkbenchPackageCatalog(c *gin.Context) {
	license := c.MustGet("workbench_license").(*model.WorkbenchLicense)
	var request struct {
		ContextID int `json:"context_id"`
	}
	var context model.WorkbenchContext
	if common.DecodeJson(c.Request.Body, &request) != nil || request.ContextID <= 0 || license.UserID <= 0 ||
		model.DB.Where("id = ? AND user_id = ?", request.ContextID, license.UserID).First(&context).Error != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	if !middleware.RequireWorkbenchModule(c, license.UserID, context.Platform) {
		return
	}
	rows, err := model.CurrentWorkbenchPackages(context.ID)
	if err != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchUnavailable)
		return
	}
	common.ApiSuccess(c, gin.H{"context": context, "items": rows})
}

func DownloadWorkbenchPackage(c *gin.Context) {
	license := c.MustGet("workbench_license").(*model.WorkbenchLicense)
	var request struct {
		ContextID int `json:"context_id"`
		PackageID int `json:"package_id"`
	}
	var context model.WorkbenchContext
	var version model.WorkbenchPackage
	if common.DecodeJson(c.Request.Body, &request) != nil || license.UserID <= 0 || request.ContextID <= 0 || request.PackageID <= 0 ||
		model.DB.Where("id = ? AND user_id = ?", request.ContextID, license.UserID).First(&context).Error != nil ||
		model.DB.Where("id = ? AND context_id = ?", request.PackageID, context.ID).First(&version).Error != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchDenied)
		return
	}
	if !middleware.RequireWorkbenchModule(c, license.UserID, context.Platform) {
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
	payload, err := common.Marshal(gin.H{"product": "wechat-service", "purpose": "local-business-package", "origin": origin, "user_id": license.UserID,
		"context_id": context.ID, "wechat_hash": context.WechatHash, "package_id": version.ID, "series_id": version.SeriesID, "revision": version.Revision,
		"content_hash": version.ContentHash, "content_json": string(version.Payload), "published_at": version.PublishedAt, "nonce": c.GetHeader("X-Workbench-Nonce")})
	if err != nil {
		WorkbenchLicenseError(c, model.ErrWorkbenchUnavailable)
		return
	}
	common.ApiSuccess(c, gin.H{"package": gin.H{"payload": base64.StdEncoding.EncodeToString(payload), "signature": base64.StdEncoding.EncodeToString(ed25519.Sign(key, payload))}})
}
