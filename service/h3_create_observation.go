package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
)

var h3ObservedID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)

// H3CreateObservationEnabled leaves other H3 adapters on their original parser
// path. It does not grant a new route, capacity slot or billing permission.
func H3CreateObservationEnabled(info *relaycommon.RelayInfo) bool {
	if info == nil || info.ChannelMeta == nil {
		return false
	}
	u, err := url.Parse(info.ChannelBaseUrl)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.Port() != "" && u.Port() != "443" || u.Path != "/api/minimax" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "metaso.cn", "www.metaso.cn", "api.metaso.cn":
		return true
	default:
		return false
	}
}

// h3OriginalCreateResponse binds observations to the actual authenticated POST,
// not a query, a current channel lookup, or an adjacent supplier log line.
func h3OriginalCreateResponse(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) bool {
	submission := H3SubmissionFromContext(c)
	if submission == nil || submission.Task == nil || !submission.MayHaveSent || submission.Unknown ||
		submission.SlotReleased || submission.BillingUncertain || info == nil || info.ChannelMeta == nil ||
		resp == nil || resp.Request == nil || resp.Request.URL == nil {
		return false
	}
	task, req := submission.Task, resp.Request
	if task.TaskID == "" || task.PrivateData.H3AdmissionID != task.TaskID || task.UserId != info.UserId || task.ChannelId != info.ChannelId ||
		task.Properties.UpstreamModelName != info.UpstreamModelName || info.ApiKey == "" || info.ApiKey != task.PrivateData.Key ||
		task.PrivateData.Execution == nil || task.PrivateData.Execution.TaskPlugin == nil ||
		info.ChannelSetting.TLSInsecureSkipVerify || (info.ChannelType != constant.ChannelTypeMiniMax && info.ChannelType != constant.ChannelTypeTaskPlugin) ||
		req.Method != http.MethodPost || req.Response != nil || req.Host != "" && req.Host != req.URL.Host {
		return false
	}
	base, err := url.Parse(info.ChannelBaseUrl)
	if err != nil || !H3CreateObservationEnabled(info) ||
		req.URL.Scheme != "https" || req.URL.Host != base.Host || req.URL.User != nil || req.URL.Path != "/api/minimax/v2/video_generation" ||
		req.URL.RawPath != "" || req.URL.RawQuery != "" || req.URL.ForceQuery || req.URL.Fragment != "" {
		return false
	}
	authorization := req.Header.Values("Authorization")
	if len(authorization) != 1 || authorization[0] != "Bearer "+task.PrivateData.Key {
		return false
	}
	value, _ := c.Get(jsplugin.ContextKeyPinnedPlugin)
	pinned, _ := value.(jsplugin.PinnedPlugin)
	execution, plugin := task.PrivateData.Execution, task.PrivateData.Execution.TaskPlugin
	return pinned.Plugin != nil && pinned.Generation != nil && plugin.Key == "hailuo" && plugin.Generation > 0 &&
		plugin.Generation == pinned.Generation.Number && plugin.Key == pinned.Plugin.Meta.Key && plugin.Version == pinned.Plugin.Meta.Version &&
		plugin.APIVersion == pinned.Plugin.Meta.APIVersion && plugin.SourceHash == pinned.Plugin.SourceHash &&
		execution.RequestID != "" && execution.RequestID == c.GetString(common.RequestIdKey) &&
		task.PrivateData.RouteDigest != "" && task.PrivateData.RouteDigest == mediaSubmissionRouteDigest(c, info)
}

// h3ResponseMembers counts actual JSON members as well as decoded keys. These
// finite envelopes contain no object-valued fields except their error object.
func h3ResponseMembers(body []byte) int {
	count := 0
	quoted, escaped := false, false
	for _, ch := range body {
		if quoted {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				quoted = false
			}
		} else if ch == '"' {
			quoted = true
		} else if ch == ':' {
			count++
		}
	}
	return count
}

// Comparing decoded members with actual JSON members rejects duplicate keys,
// including escaped aliases and duplicates inside a supplier error object.
func h3DecodedResponseMembers(value any, depth int, nodes *int) (int, bool) {
	*nodes++
	if depth > 32 || *nodes > 32768 {
		return 0, false
	}
	count := 0
	switch value := value.(type) {
	case map[string]any:
		count = len(value)
		for _, child := range value {
			n, valid := h3DecodedResponseMembers(child, depth+1, nodes)
			if !valid {
				return 0, false
			}
			count += n
		}
	case []any:
		for _, child := range value {
			n, valid := h3DecodedResponseMembers(child, depth+1, nodes)
			if !valid {
				return 0, false
			}
			count += n
		}
	}
	return count, true
}

// ObserveH3CreateResponse saves safe facts before plugin parsing can fail or the
// client can disconnect. No arbitrary supplier text, prompt or media URL is saved.
func ObserveH3CreateResponse(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response, body []byte, readErr error) *dto.TaskError {
	submission := H3SubmissionFromContext(c)
	if submission == nil {
		return nil
	}
	if !h3OriginalCreateResponse(c, info, resp) {
		return TaskErrorWrapperLocal(errors.New("H3 response is not bound to its original create request"), H3UnknownCode, http.StatusBadGateway)
	}
	task := submission.Task
	hash := sha256.Sum256(body)
	plugin := task.PrivateData.Execution.TaskPlugin
	observation := &model.H3CreateObservation{
		SchemaVersion: 1, TaskID: task.TaskID, RequestID: task.PrivateData.Execution.RequestID, ChannelID: task.ChannelId,
		RouteDigest: task.PrivateData.RouteDigest, CredentialDigest: task.PrivateData.H3IdentityDigest,
		PluginVersion: plugin.Version, PluginSourceHash: plugin.SourceHash, PluginGeneration: plugin.Generation,
		URL: resp.Request.URL.String(), Method: http.MethodPost, HTTPStatus: resp.StatusCode, ReceivedAt: time.Now().Unix(),
		BodyBytes: int64(len(body)), BodySHA256: hex.EncodeToString(hash[:]),
		BodyComplete: readErr == nil && len(body) <= 1<<20 && (resp.ContentLength < 0 || resp.ContentLength == int64(len(body))),
	}
	contentType, _, contentErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	jsonResponse := observation.BodyComplete && contentErr == nil && contentType == "application/json" && len(resp.Header.Values("Content-Type")) == 1 &&
		utf8.Valid(body) && !strings.Contains(string(body), task.PrivateData.Key)
	var envelope map[string]any
	validObject := false
	ambiguousReceipt := false
	if jsonResponse && common.Unmarshal(body, &envelope) == nil && envelope != nil {
		members := h3ResponseMembers(body)
		nodes := 0
		decodedMembers, bounded := h3DecodedResponseMembers(envelope, 0, &nodes)
		validObject = bounded && decodedMembers == members
		if id, present := envelope["task_id"]; present {
			text, valid := id.(string)
			ambiguousReceipt = !valid || !h3ObservedID.MatchString(text) || envelope["error"] != nil || envelope["type"] == "error"
		}
		// The documented H3 create success is a bare string task_id. Additional
		// success shapes remain the responsibility of the pinned plugin parser.
		if validObject && !ambiguousReceipt && resp.StatusCode/100 == 2 && len(envelope) >= 1 && len(envelope) <= 2 && members == len(envelope) &&
			!hasMediaReceiptHeader(resp.Header) && !hasMediaReceiptHeader(resp.Trailer) {
			id, valid := envelope["task_id"].(string)
			providerID, hasRequestID := envelope["request_id"]
			requestID, validRequestID := providerID.(string)
			if valid && h3ObservedID.MatchString(id) && (len(envelope) == 1 || hasRequestID && validRequestID && h3ObservedID.MatchString(requestID)) {
				observation.UpstreamTaskID = id
				if hasRequestID {
					observation.ProviderRequestID = requestID
				}
			}
		}
		if validObject && len(envelope) == 3 && members == 6 && envelope["type"] == "error" {
			requestID, validID := envelope["request_id"].(string)
			errorValue, validError := envelope["error"].(map[string]any)
			if validID && h3ObservedID.MatchString(requestID) && validError && len(errorValue) == 3 {
				observation.ProviderRequestID = requestID
			}
		}
	}
	task.PrivateData.H3CreateObservation = observation
	if jsonResponse && validObject {
		if ClassifyH3SubmitMaterialRejection(c, info, resp, body) {
			observation.RejectionCode = submission.RejectedCode
		} else if !hasMediaReceiptHeader(resp.Header) && !hasMediaReceiptHeader(resp.Trailer) && ClassifyH3SubmitAccountRejection(c, resp.StatusCode, body) {
			observation.RejectionCode = submission.RejectedCode
		}
	}
	if observation.UpstreamTaskID != "" {
		task.PrivateData.UpstreamTaskID = observation.UpstreamTaskID
		task.SubmitTime = observation.ReceivedAt
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()
	if err := model.SaveH3CreateObservation(ctx, task); err != nil {
		// A failed acknowledgement may have committed. Never resolve a refund
		// from this in-memory flag or permit a second create attempt.
		submission.Rejected = false
		return TaskErrorWrapperLocal(errors.New("H3 response evidence could not be confirmed"), H3UnknownCode, http.StatusServiceUnavailable)
	}
	if observation.ProviderRequestID != "" {
		c.Set(common.UpstreamRequestIdKey, observation.ProviderRequestID)
	}
	if resp.StatusCode/100 == 2 && (!validObject || ambiguousReceipt) {
		return TaskErrorWrapperLocal(errors.New("H3 create response contains no unambiguous provider receipt"), H3UnknownCode, http.StatusBadGateway)
	}
	return nil
}
