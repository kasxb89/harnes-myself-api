package plugins

import (
	"embed"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/MoeForge/moego/base64"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/codebloom"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/ycapi"
)

//go:embed tasks
var taskPlugins embed.FS

//go:embed image_input.js
var imageInputSource string

func init() {
	entries, err := fs.ReadDir(taskPlugins, "tasks")
	if err != nil {
		panic(fmt.Sprintf("read embedded task plugins: %v", err))
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		key := entry.Name()
		source, sourceErr := Source(key)
		if sourceErr != nil {
			panic(fmt.Sprintf("read embedded task plugin %s: %v", key, sourceErr))
		}
		if _, registerErr := jsplugin.DefaultRegistry.RegisterFactory(source, jsplugin.Options{Key: key}); registerErr != nil {
			panic(fmt.Sprintf("register embedded task plugin %s: %v", key, registerErr))
		}
		if mediaType, data, ok := Icon(key); ok {
			if iconErr := jsplugin.ValidateIconImage(mediaType, data); iconErr != nil {
				panic(fmt.Sprintf("embedded task plugin %s icon: %v", key, iconErr))
			}
		}
	}
}

// Source returns the embedded factory source for a task plugin key.
func Source(key string) (string, error) {
	source, err := taskPlugins.ReadFile("tasks/" + key + "/plugin.js")
	if err != nil {
		return "", err
	}
	if key == "ycapi" {
		catalog, err := ycapi.PluginCatalog()
		if err != nil {
			return "", err
		}
		// Keep the released factory producer unchanged during a staged
		// contract migration. Current metadata is an explicit reviewed upload.
		contracts, err := ycapi.PreviousMediaContracts()
		if err != nil {
			return "", err
		}
		media, err := common.Marshal(contracts)
		if err != nil {
			return "", err
		}
		return "globalThis.ycapiApprovedCatalog = " + string(catalog) + ";\n" +
			"globalThis.ycapiMediaContracts = " + string(media) + ";\n" + imageInputSource + "\n" + string(source), nil
	}
	if key == "codebloom-image" {
		models, err := common.Marshal(codebloom.ImageEditModels())
		if err != nil {
			return "", err
		}
		return "globalThis.codebloomImageEditModels = " + string(models) + ";\n" + imageInputSource + "\n" + string(source), nil
	}
	return string(source), nil
}

// CurrentMediaSource generates a separately reviewed producer artifact. Its
// billing menus include released and current enum values during the catalog
// migration. This is server-only usage vocabulary, never a public execution
// contract: exact parameter admission remains in the resolved Go contract.
// It does not register, replace or activate a plugin.
func CurrentMediaSource() (string, error) {
	source, err := taskPlugins.ReadFile("tasks/ycapi/plugin.js")
	if err != nil {
		return "", err
	}
	const previousManifestVersion = `version: "1.0.6"`
	if strings.Count(string(source), previousManifestVersion) != 1 {
		return "", fmt.Errorf("current YCAPI artifact manifest baseline changed")
	}
	// A distinct immutable producer version preserves any historical task that
	// used the released factory1.0.6, even if no database override stored it.
	currentSource := strings.Replace(string(source), previousManifestVersion, `version: "1.0.10"`, 1)
	catalog, err := ycapi.PluginCatalog()
	if err != nil {
		return "", err
	}
	contracts, err := currentMediaProducerContracts()
	if err != nil {
		return "", err
	}
	media, err := common.Marshal(contracts)
	if err != nil {
		return "", err
	}
	return "globalThis.ycapiApprovedCatalog = " + string(catalog) + ";\n" +
		"globalThis.ycapiMediaContracts = " + string(media) + ";\n" + imageInputSource + "\n" + currentSource, nil
}

func currentMediaProducerContracts() ([]ycapi.MediaContract, error) {
	current, err := ycapi.MediaContracts()
	if err != nil {
		return nil, err
	}
	previous, err := ycapi.PreviousMediaContracts()
	if err != nil {
		return nil, err
	}
	old := map[string]ycapi.MediaContract{}
	for _, contract := range previous {
		old[contract.ID] = contract
	}
	for i, contract := range current {
		for _, name := range []string{"resolution", "quality", "mode", "aspect_ratio", "size"} {
			before, present := old[contract.ID].Parameters[name]
			if !present {
				continue
			}
			after, present := contract.Parameters[name]
			if !present {
				after = before
			}
			values := slices.Clone(after.Enum)
			candidates := slices.Clone(before.Enum)
			for _, option := range before.Options {
				candidates = append(candidates, option.Value)
			}
			for _, quality := range slices.Sorted(maps.Keys(before.EnumValuesByQuality)) {
				candidates = append(candidates, before.EnumValuesByQuality[quality]...)
			}
			for _, raw := range candidates {
				text, valid := raw.(string)
				if valid && text != "" && !slices.Contains(values, any(text)) {
					values = append(values, text)
				}
			}
			if len(values) > 0 {
				after.Enum, after.Native["enum"] = values, values
				current[i].Parameters[name] = after
			}
		}
	}
	return current, nil
}

// Icon returns the embedded sidecar logo for a factory plugin, if the plugin
// directory ships an icon.svg or icon.png next to plugin.js.
func Icon(key string) (mediaType string, data []byte, ok bool) {
	if data, err := taskPlugins.ReadFile("tasks/" + key + "/icon.svg"); err == nil {
		return "image/svg+xml", data, true
	}
	if data, err := taskPlugins.ReadFile("tasks/" + key + "/icon.png"); err == nil {
		return "image/png", data, true
	}
	return "", nil, false
}

// IconDataURI returns the embedded factory logo in the same data URI form the
// task_plugins.icon column stores, so factory and override logos share one
// read path.
func IconDataURI(key string) string {
	mediaType, data, ok := Icon(key)
	if !ok {
		return ""
	}
	return base64.EncodeDataURL(mediaType, data)
}
