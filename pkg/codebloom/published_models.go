package codebloom

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
)

// A normal model-catalog publication is an availability decision, independent
// of the retained paid capability observations in Lookup. Read only the
// published records; drafts must never make a model selectable.
const publishedConfigurationKey = "DynamicModelConfiguration"
const maxPublishedConfigurationBytes = 4 << 20

var publishedModelCache struct {
	sync.RWMutex
	raw   string
	kinds map[string]string
}

// PublishedModelKind reports an explicitly enabled, published CodeBloom model
// with a matching enabled route. It does not confer paid, tool, vision or edit
// qualification, and does not replace the ordinary channel/admission checks.
func PublishedModelKind(id string) (string, bool) {
	if catalogError != nil || textQualificationError != nil || imageQualificationError != nil || strings.HasPrefix(id, "codebloom-") {
		return "", false
	}
	common.OptionMapRWMutex.RLock()
	raw := common.OptionMap[publishedConfigurationKey]
	common.OptionMapRWMutex.RUnlock()

	publishedModelCache.RLock()
	if publishedModelCache.raw == raw {
		kind, ok := publishedModelCache.kinds[id]
		publishedModelCache.RUnlock()
		return kind, ok
	}
	publishedModelCache.RUnlock()

	publishedModelCache.Lock()
	defer publishedModelCache.Unlock()
	if publishedModelCache.raw != raw {
		publishedModelCache.raw = raw
		publishedModelCache.kinds = publishedModelKinds(raw)
	}
	kind, ok := publishedModelCache.kinds[id]
	return kind, ok
}

func publishedModelKinds(raw string) map[string]string {
	if len(raw) == 0 || len(raw) > maxPublishedConfigurationBytes {
		return nil
	}
	var doc struct {
		SchemaVersion int `json:"schema_version"`
		Published     map[string]struct {
			Definition struct {
				ModelName string `json:"model_name"`
				Kind      string `json:"kind"`
				Enabled   bool   `json:"enabled"`
				Routes    []struct {
					ChannelID     int    `json:"channel_id"`
					Group         string `json:"group"`
					UpstreamModel string `json:"upstream_model"`
					Enabled       bool   `json:"enabled"`
				} `json:"routes"`
			} `json:"definition"`
		} `json:"published"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil || doc.SchemaVersion != 1 {
		return nil
	}
	kinds := make(map[string]string)
	for id, record := range doc.Published {
		kind := ""
		for _, candidate := range approved.Models {
			if candidate.ID == id {
				kind = candidate.Kind
				break
			}
		}
		if kind == "" && slices.Contains(liveText.ReviewedModelIDs, id) {
			kind = "text"
		}
		definition := record.Definition
		if kind == "" || definition.ModelName != id || definition.Kind != kind || !definition.Enabled {
			continue
		}
		upstream := strings.TrimPrefix(id, "ys-")
		for _, route := range definition.Routes {
			if route.Enabled && route.ChannelID > 0 && strings.TrimSpace(route.Group) != "" && (route.UpstreamModel == upstream || route.UpstreamModel == id) {
				kinds[id] = kind
				break
			}
		}
	}
	return kinds
}
