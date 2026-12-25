package controller

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// serveCatalogJSON runs only after the caller has produced its current,
// authorized projection. It stores no response or capacity evidence on the
// server: no-cache requires every reuse to pass those checks again.
func serveCatalogJSON(c *gin.Context, response any) {
	c.Header("Cache-Control", "private, no-store")
	body, err := common.Marshal(response)
	if err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	var path, limitsVersion, batchVersion, pricingVersion, anthropicVersion string
	if c.Request != nil {
		path = c.Request.URL.Path
		limitsVersion = c.GetHeader(service.ModelLimitsVersionHeader)
		batchVersion = c.GetHeader(service.MediaGenerationBatchClientVersionHeader)
		pricingVersion = c.GetHeader("X-Yunshu-Media-Pricing-Version")
		anthropicVersion = c.GetHeader("Anthropic-Version")
	}
	// Bind validators to established non-secret account context, never a raw
	// credential. A token/account or negotiated projection cannot reuse a
	// different partition's validator even when the JSON happens to be equal.
	partition, err := common.Marshal([]any{path, c.GetInt("id"), c.GetInt("token_id"),
		c.GetInt64("auth_version"), c.GetInt64("session_version"),
		common.GetContextKeyString(c, constant.ContextKeyUserGroup),
		common.GetContextKeyString(c, constant.ContextKeyUsingGroup),
		common.GetContextKeyString(c, constant.ContextKeyTokenGroup),
		limitsVersion, batchVersion, pricingVersion, anthropicVersion})
	if err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	etag := common.ETagFor("catalog-response:v1:"+string(partition), string(body))
	c.Header("ETag", etag)
	c.Header("Cache-Control", "private, no-cache")
	for _, name := range []string{"Authorization", "Cookie", "Accept-Encoding", "X-Api-Key", "Anthropic-Version", "X-Goog-Api-Key", service.ModelLimitsVersionHeader, service.MediaGenerationBatchClientVersionHeader, "X-Yunshu-Media-Pricing-Version"} {
		found := false
		for _, value := range c.Writer.Header().Values("Vary") {
			for field := range strings.SplitSeq(value, ",") {
				if strings.EqualFold(strings.TrimSpace(field), name) {
					found = true
				}
			}
		}
		if !found {
			c.Writer.Header().Add("Vary", name)
		}
	}
	if c.Request != nil && c.Request.Method == http.MethodGet && common.ETagMatches(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}
