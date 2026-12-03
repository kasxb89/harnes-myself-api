package service

import (
	"net/http"
	"regexp"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const (
	textRetryAttemptKey = "text_retry_attempt_before_dispatch"
	textRetryReceiptKey = "text_retry_receipt_before_dispatch"
)

var textRetryRequestID = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// TextRetryReceipt binds a local admission refusal to one client HTTP attempt.
// It does not authorize retrying upstream errors or uncertain submissions.
type TextRetryReceipt struct {
	SchemaVersion   int    `json:"schema_version"`
	ClientAttemptID string `json:"client_attempt_id"`
	RequestID       string `json:"request_id"`
	SubmissionState string `json:"submission_state"`
	UpstreamSent    bool   `json:"upstream_submitted"`
	BillingReserved bool   `json:"billing_reserved"`
	Reason          string `json:"reason"`
}

// CaptureTextRetryAttempt reserves the opt-in nonce before relay middleware.
// These host-only request headers are removed before any provider/header override.
func CaptureTextRetryAttempt(c *gin.Context) {
	if c == nil || c.Request == nil {
		return
	}
	header := c.Request.Header
	optIn, attempt := header.Get("X-Yunshu-Text-Retry"), header.Get("X-Yunshu-Text-Attempt-Id")
	header.Del("X-Yunshu-Text-Retry")
	header.Del("X-Yunshu-Text-Attempt-Id")
	header.Del("X-Yunshu-Text-Result")
	if optIn != "1" || c.Request.Method != http.MethodPost ||
		c.Request.URL.Path != "/v1/chat/completions" || c.Request.URL.RawQuery != "" ||
		c.Request.Context().Err() != nil {
		return
	}
	id, err := uuid.Parse(attempt)
	if err != nil || id.String() != attempt || id.Version() != 4 || id.Variant() != uuid.RFC4122 {
		return
	}
	c.Set(textRetryAttemptKey, attempt)
}

// MarkTextRetryBeforeDispatch may only be called by concrete local performance
// or model-rate-limit refusals, before channel dispatch and request billing.
func MarkTextRetryBeforeDispatch(c *gin.Context, reason string) {
	if c == nil || c.Request == nil || c.Request.Context().Err() != nil || c.Writer.Written() ||
		(reason != "system_overloaded" && reason != "rate_limited") {
		return
	}
	attempt := c.GetString(textRetryAttemptKey)
	requestID := c.GetString(common.RequestIdKey)
	if attempt == "" || !textRetryRequestID.MatchString(requestID) {
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("X-Yunshu-Text-Result", "rejected-before-dispatch")
	c.Set(textRetryReceiptKey, &TextRetryReceipt{
		SchemaVersion: 1, ClientAttemptID: attempt, RequestID: requestID,
		SubmissionState: "not_submitted", Reason: reason,
	})
}

// TextRetryBeforeDispatch returns only a receipt issued by a local refusal.
func TextRetryBeforeDispatch(c *gin.Context) *TextRetryReceipt {
	value, _ := c.Get(textRetryReceiptKey)
	receipt, _ := value.(*TextRetryReceipt)
	return receipt
}
