package model

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

// Only the reviewed create routes of the pinned plugins qualify. An unknown
// version, error from a poll, or generic transport failure cannot release funds.
const (
	ToAPIsImageRejectionSourceHash         = "813fb3a9cf0d2b2bc237d0970607de2cabf936ea585675724873e286752afea7"
	YCAPIRejectionSourceHash               = "9adb6aa272a7ef595b8e985775d9c3971a94ceb4528b0d05a13be6e615271031"
	YCAPIParameterRejectionSourceHash      = "ea9596976c8b354afc5d5a4b61d28bf4abb4f4ae1b85f1acf5d67d054611d651"
	YCAPISixParameterRejectionSourceHash   = "b4dd05f7e7716c09280f348a3a5eacb59e6ec90abd0950482d110503ca47cf8c"
	YCAPIThreeParameterRejectionSourceHash = "a649e02c79973ce5d8b78c6c8bf170c18cd3e2973e615dcc4471278f2e5734d6"
	YCAPIFiveImageRejectionSourceHash      = "76b9f0edc7948457f9ad77847b661ad4a8486ac00744d4e057d1deb833335a98"
)

// MediaCreateRejectionReason verifies the provider-specific part of the
// evidence. The HTTP caller checks the authenticated transport. Persistence
// and recovery additionally bind task, route, account and funding identity.
func MediaCreateRejectionReason(task *Task, proof MediaCreateRejection) string {
	if task == nil || task.PrivateData.Execution == nil || task.PrivateData.Execution.TaskPlugin == nil || proof.Method != "POST" {
		return ""
	}
	p := task.PrivateData.Execution.TaskPlugin
	if p.APIVersion != 1 || p.Key != string(task.Platform) || p.Version != proof.PluginVersion || p.SourceHash != proof.PluginSourceHash || p.Generation == 0 || p.Generation != proof.PluginGeneration {
		return ""
	}
	kind := task.PrivateData.MediaKind
	switch p.Key {
	case "blackrxai-video":
		if proof.SchemaVersion == 1 && kind == MediaVideo && p.Version == "1.0.2" && p.SourceHash == BlackrxCreateRejectionSourceHash && proof.URL == "https://hi.blackrxai.com/v1/videos" && proof.HTTPStatus == 404 && IsBlackrxModelMissingCreateBody([]byte(proof.Body), proof.UpstreamModel) {
			return "upstream_model_not_available"
		}
		return ""
	case "toapis-image":
		if p.Version != "1.2.2" || p.SourceHash != ToAPIsImageRejectionSourceHash || kind != MediaImage || proof.URL != "https://toapis.cn/v1/images/generations" || proof.HTTPStatus != 403 {
			return ""
		}
	case "ycapi":
		// The parameter-only producer retains the reviewed create hooks and
		// refusal grammar. Neither its version nor its source alone is a grant.
		reviewed := p.Version == "1.0.5" && p.SourceHash == YCAPIRejectionSourceHash ||
			p.Version == "1.0.7" && p.SourceHash == YCAPIParameterRejectionSourceHash ||
			p.Version == "1.0.8" && p.SourceHash == YCAPIThreeParameterRejectionSourceHash ||
			p.Version == "1.0.9" && p.SourceHash == YCAPISixParameterRejectionSourceHash ||
			p.Version == "1.0.10" && p.SourceHash == YCAPIFiveImageRejectionSourceHash
		if !reviewed || (kind != MediaImage && kind != MediaAudio && kind != MediaVideo) {
			return ""
		}
		switch proof.URL {
		case "https://ycapi.token6688.com/api/v1/model-runtime/invoke":
		case "https://ycapi.token6688.com/v1/videos/generations":
			if kind != MediaVideo {
				return ""
			}
		default:
			return ""
		}
	default:
		return ""
	}
	if proof.SchemaVersion != 2 || task.PrivateData.ResultURL != "" || task.PrivateData.ResultDiscarded || task.PrivateData.UpstreamTaskID != "" || task.PrivateData.H3AdmissionID != "" || !noCreatePayload(task.Data) || !noCreatePayload(task.PrivateData.PluginState) || !isConfirmedCreateRefusal(p.Key, kind, proof.HTTPStatus, proof.Body) {
		return ""
	}
	return "upstream_create_rejected"
}

func noCreatePayload(data []byte) bool {
	switch strings.TrimSpace(string(data)) {
	case "", "null", "{}":
		return true
	}
	return false
}

// The only nested object allowed below is the single YC error. Count the
// actual members in validated JSON as well as decoded keys: a last-key-wins
// decoder alone would allow a duplicate or escaped key to hide a receipt.
func refusalMembers(s string) int {
	n := 0
	quoted, escape := false, false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quoted {
			if escape {
				escape = false
			} else if ch == '\\' {
				escape = true
			} else if ch == '"' {
				quoted = false
			}
		} else if ch == '"' {
			quoted = true
		} else if ch == ':' {
			n++
		}
	}
	return n
}

// Refuse unexpected prose even for a known HTTP code. These patterns carry
// only a provider model slug and a displayed amount, never an artifact or ID.
var (
	ycInsufficientMessage = regexp.MustCompile(`^wallet balance insufficient for (image|video|audio) [a-zA-Z0-9][a-zA-Z0-9._-]{0,127} \(本次需预留约 ⚡[0-9]{1,15}(\.[0-9]{1,12})?\)$`)
	ycUnavailableMessage  = regexp.MustCompile(`^指定渠道已下架或不适用当前模型 [a-zA-Z0-9][a-zA-Z0-9._-]{0,127}, 本次未生成未扣费, 请重新选择渠道$`)
)

func isConfirmedCreateRefusal(key, kind string, status int, body string) bool {
	if len(body) == 0 || len(body) > 4096 || !utf8.ValidString(body) {
		return false
	}
	var obj map[string]any
	if common.UnmarshalJsonStr(body, &obj) != nil || obj == nil {
		return false
	}
	members := refusalMembers(body)
	switch key {
	case "toapis-image":
		data, found := obj["data"]
		if status != 403 || len(obj) != 3 || members != 3 || obj["code"] != "quota_not_enough" || !found || data != nil {
			return false
		}
	case "ycapi":
		inner, ok := obj["error"].(map[string]any)
		if !ok || len(obj) != 1 || len(inner)+1 != members {
			return false
		}
		obj = inner
		code, ok := obj["code"].(string)
		if !ok || obj["type"] != code || !(status == 402 && code == "insufficient_funds" || status == 422 && code == "pinned_channel_unavailable") {
			return false
		}
		for k, v := range obj {
			switch k {
			case "message", "code", "type":
			case "param":
				if v != nil {
					return false
				}
			case "reason", "transient":
				if status != 422 || obj["reason"] != "graylisted" || obj["transient"] != true {
					return false
				}
			default:
				return false
			}
		}
	default:
		return false
	}
	msg, ok := obj["message"].(string)
	if !ok {
		return false
	}
	switch status {
	case 403:
		return msg == "账户余额不足. 请充值后重试."
	case 402:
		return strings.HasPrefix(msg, "wallet balance insufficient for "+kind+" ") && ycInsufficientMessage.MatchString(msg)
	case 422:
		return ycUnavailableMessage.MatchString(msg)
	default:
		return false
	}
}
