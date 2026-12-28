package middleware

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

// Explicit customer surface for the independent product instance. All other
// management features remain available to administrators, not customer JWTs.
func workbenchCustomerRoute(c *gin.Context) bool {
	path := c.FullPath()
	if strings.HasPrefix(path, "/api/wechat-service/") && !strings.Contains(path, "/licenses") {
		return true
	}
	switch c.Request.Method + " " + path {
	case "GET /api/user/self", "GET /api/user/topup/info", "GET /api/user/topup/self",
		"POST /api/user/wechat/native", "GET /api/user/wechat/order",
		"GET /api/user/sessions", "DELETE /api/user/sessions/:sid", "POST /api/user/sessions/revoke-others":
		return true
	}
	return false
}

func WorkbenchAccountAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		identity, ok := GetSessionAuthIdentity(c)
		if !common.WorkbenchProductOnly() || !ok || c.GetInt("role") != common.RoleCommonUser {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"success": false, "code": "ACCOUNT_REQUIRED"})
			return
		}
		c.Set("workbench_account", model.AuthSessionIdentity{UserID: identity.UserID, SessionID: identity.SessionID,
			UserAuthVersion: identity.UserAuthVersion, SessionVersion: identity.SessionVersion})
		c.Next()
	}
}

func WorkbenchActivationAccount() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !common.WorkbenchProductOnly() {
			c.Next()
			return
		}
		if !ensureDashboardAuth(c, common.RoleCommonUser, nil) {
			return
		}
		WorkbenchAccountAuth()(c)
	}
}

// Signed product routes cannot choose a relay credential, dashboard action or
// arbitrary destination. The existing token/billing middleware runs afterward.
func WorkbenchLicenseAuth(resource string, relay bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if c.Request.URL.RawQuery != "" {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"success": false, "code": "LICENSE_INVALID", "message": "Activation or device verification failed."})
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20))
		if err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"success": false, "code": "LICENSE_INVALID", "message": "Activation or device verification failed."})
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(body))
		timestamp, err := strconv.ParseInt(c.GetHeader("X-Workbench-Timestamp"), 10, 64)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"success": false, "code": "LICENSE_INVALID", "message": "Activation or device verification failed."})
			return
		}
		proof := model.WorkbenchRequestProof{
			Token:  strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer "),
			Method: c.Request.Method, Resource: resource, Timestamp: timestamp,
			HardwareHash: c.GetHeader("X-Workbench-Hardware"), Nonce: c.GetHeader("X-Workbench-Nonce"),
			BodyHash: model.WorkbenchDigest(string(body)), Signature: c.GetHeader("X-Workbench-Signature"),
		}
		var license *model.WorkbenchLicense
		var token *model.Token
		if common.WorkbenchProductOnly() && strings.HasPrefix(proof.Token, "wca_") {
			var session *model.WorkbenchSession
			license, token, session, err = model.AuthenticateWorkbenchAccount(proof, time.Now().Unix())
			if err == nil {
				c.Set("workbench_account_session", session)
			}
		} else {
			license, token, err = model.AuthenticateWorkbench(proof, time.Now().Unix())
		}
		if err != nil {
			status, code := http.StatusUnauthorized, "LICENSE_INVALID"
			if err == model.ErrWorkbenchReplaced {
				code = "ACCOUNT_SIGNED_IN_ELSEWHERE"
			} else if err == model.ErrUserSessionInactive {
				code = "AUTH_SESSION_REVOKED"
			} else if err != model.ErrWorkbenchDenied {
				status, code = http.StatusServiceUnavailable, "LICENSE_UNAVAILABLE"
			}
			c.AbortWithStatusJSON(status, gin.H{"success": false, "code": code, "message": "Activation or device verification failed."})
			return
		}
		c.Set("workbench_license", license)
		if relay {
			upstream := resource
			if strings.HasPrefix(resource, "/modules/") {
				parts := strings.SplitN(strings.TrimPrefix(resource, "/modules/"), "/", 2)
				if len(parts) != 2 || !RequireWorkbenchModule(c, license.UserID, parts[0]) {
					return
				}
				model.SetWorkbenchAttributionHeaders(c.Request.Header, parts[0])
				upstream = "/" + parts[1]
			} else if common.WorkbenchProductOnly() && resource != "/v1/models" {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"success": false, "code": "MODULE_REQUIRED", "message": "请更新工作台并选择独立客服平台"})
				return
			}
			for _, header := range []string{"x-api-key", "x-goog-api-key", "mj-api-secret", "Sec-WebSocket-Protocol",
				"X-Workbench-Timestamp", "X-Workbench-Nonce", "X-Workbench-Hardware", "X-Workbench-Signature"} {
				c.Request.Header.Del(header)
			}
			c.Request.Header.Set("Authorization", "Bearer "+token.Key)
			c.Request.URL.Path = upstream
			if upstream == "/v1/chat/completions" {
				// The desktop owns its single submission. Reuse the gateway's
				// existing no-retry/no-cross-model-fallback request contract.
				c.Request.Header.Set("X-Yunshu-Text-Reselection", "1")
			}
		}
		c.Next()
	}
}
