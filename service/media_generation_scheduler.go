package service

import (
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/ycapi"
)

func mediaGenerationUsesScheduler(def model.ModelConfiguration) bool {
	return def.MediaExecution != nil && def.MediaExecution.ParameterPolicy == "reviewed_contract" && def.MediaExecution.LanePolicy == "reviewed_model_scheduler"
}

func mediaGenerationVerifyPinnedEstimate(contract ycapi.MediaContract, expected string, estimate map[string]any) error {
	lane, err := mediaGenerationSchedulerLane(contract, estimate)
	if data, ok := estimate["data"].(map[string]any); ok {
		estimate = data
	}
	channels, _ := estimate["channels"].([]any)
	if err != nil || lane != expected || len(channels) != 1 {
		return errors.New("native exact-lane quote changed")
	}
	return nil
}

// Selection is a free, pre-admission decision within the fixed YC model API.
// Only the selected exact lane may enter dry-run, a frozen quote or task POST.
func mediaGenerationSchedulerLane(contract ycapi.MediaContract, estimate map[string]any) (string, error) {
	if data, ok := estimate["data"].(map[string]any); ok {
		estimate = data
	}
	for _, key := range []string{"model", "model_id", "native_id"} {
		if value, present := estimate[key]; present {
			if detail, ok := value.(map[string]any); ok && key == "model" {
				value = detail["public_model"]
				if kind, present := detail["category"]; present && kind != contract.Kind {
					return "", errors.New("native quote model changed")
				}
			}
			if !slices.Contains([]any{contract.ID, contract.NativeID, contract.UpstreamPublicID}, value) {
				return "", errors.New("native quote model changed")
			}
		}
	}
	if kind, present := estimate["modality"]; present && kind != contract.Kind {
		return "", errors.New("native quote modality changed")
	}
	channels, ok := estimate["channels"].([]any)
	if !ok || len(channels) == 0 || len(channels) > 256 {
		return "", errors.New("native scheduler unavailable")
	}
	lane, seen := "", map[string]bool{}
	for _, raw := range channels {
		entry, ok := raw.(map[string]any)
		if !ok {
			return "", errors.New("native scheduler unavailable")
		}
		candidate, ok := entry["lane"].(string)
		if !ok || !strings.HasPrefix(candidate, contract.NativeID+"@") || len(candidate) <= len(contract.NativeID)+1 || len(candidate) > 512 || strings.ContainsFunc(candidate, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) || seen[candidate] {
			return "", errors.New("native scheduler lane unavailable")
		}
		seen[candidate] = true
		if head, present := entry["is_delivery_head"]; present {
			isHead, valid := head.(bool)
			if !valid || isHead && lane != "" {
				return "", errors.New("native scheduler head unavailable")
			}
			if isHead {
				lane = candidate
			}
		}
	}
	if lane == "" {
		return "", errors.New("native scheduler head unavailable")
	}
	return lane, nil
}
