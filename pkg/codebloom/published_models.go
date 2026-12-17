package codebloom

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// A normal model-catalog publication is an availability decision, independent
// of the retained paid capability observations in Lookup. Read only the
// published records; drafts must never make a model selectable.
const publishedConfigurationKey = "DynamicModelConfiguration"
const maxPublishedConfigurationBytes = 4 << 20

var publishedModelCache struct {
	sync.RWMutex
	raw    string
	models map[string]publishedModel
}

type publishedModel struct {
	Kind      string
	Version   string
	CheckedAt string
}

// PublishedModelKind reports an explicitly enabled, published CodeBloom model
// with a matching enabled route. It does not confer paid, tool, vision or edit
// qualification, and does not replace the ordinary channel/admission checks.
func PublishedModelKind(id string) (string, bool) {
	metadata, ok := publishedModelMetadata(id)
	return metadata.Kind, ok
}

func publishedModelMetadata(id string) (publishedModel, bool) {
	if catalogError != nil || textQualificationError != nil || imageQualificationError != nil || strings.HasPrefix(id, "codebloom-") {
		return publishedModel{}, false
	}
	common.OptionMapRWMutex.RLock()
	raw := common.OptionMap[publishedConfigurationKey]
	common.OptionMapRWMutex.RUnlock()

	publishedModelCache.RLock()
	if publishedModelCache.raw == raw {
		metadata, ok := publishedModelCache.models[id]
		publishedModelCache.RUnlock()
		return metadata, ok
	}
	publishedModelCache.RUnlock()

	publishedModelCache.Lock()
	defer publishedModelCache.Unlock()
	if publishedModelCache.raw != raw {
		publishedModelCache.raw = raw
		publishedModelCache.models = publishedModelMetadataByID(raw)
	}
	metadata, ok := publishedModelCache.models[id]
	return metadata, ok
}

func publishedModelMetadataByID(raw string) map[string]publishedModel {
	if len(raw) == 0 || len(raw) > maxPublishedConfigurationBytes {
		return nil
	}
	var doc struct {
		SchemaVersion int `json:"schema_version"`
		Published     map[string]struct {
			Version     string `json:"version"`
			PublishedAt int64  `json:"published_at"`
			Definition  struct {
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
	models := make(map[string]publishedModel)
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
		if kind == "" || definition.ModelName != id || definition.Kind != kind || !definition.Enabled || len(record.Version) != 64 || strings.Trim(record.Version, "0123456789abcdef") != "" || record.PublishedAt <= 0 || record.PublishedAt > 253402300799 {
			continue
		}
		upstream := strings.TrimPrefix(id, "ys-")
		for _, route := range definition.Routes {
			if route.Enabled && route.ChannelID > 0 && strings.TrimSpace(route.Group) != "" && (route.UpstreamModel == upstream || route.UpstreamModel == id) {
				models[id] = publishedModel{Kind: kind, Version: record.Version, CheckedAt: time.Unix(record.PublishedAt, 0).UTC().Format(time.RFC3339)}
				break
			}
		}
	}
	return models
}
