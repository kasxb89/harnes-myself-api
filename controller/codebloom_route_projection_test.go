package controller

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/codebloom"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	builtinplugins "github.com/QuantumNous/new-api/plugins"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestCodeBloomPublishedImageRouteRetailProjection(t *testing.T) {
	// Only two synthetic in-memory tables: no account, wallet, task, HTTP or
	// vendor operation is created by this catalog decode/meter regression.
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	oldDB, oldLogDB := model.DB, model.LOG_DB
	oldMain, oldLog := common.MainDatabaseType(), common.LogDatabaseType()
	oldMaster, oldCache, oldRegistry := common.IsMasterNode, common.MemoryCacheEnabled, jsplugin.DefaultRegistry
	oldQuota, oldFX := common.QuotaPerUnit, operation_setting.USDExchangeRate
	t.Cleanup(func() {
		model.DB, model.LOG_DB = oldDB, oldLogDB
		common.SetDatabaseTypes(oldMain, oldLog)
		common.IsMasterNode, common.MemoryCacheEnabled, jsplugin.DefaultRegistry = oldMaster, oldCache, oldRegistry
		common.QuotaPerUnit, operation_setting.USDExchangeRate = oldQuota, oldFX
		sqlDB, err := db.DB()
		require.NoError(t, err)
		require.NoError(t, sqlDB.Close())
	})
	model.DB = db
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	common.IsMasterNode, common.MemoryCacheEnabled = false, false
	common.QuotaPerUnit, operation_setting.USDExchangeRate = 500000, 7.3
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitLogDB())
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}))
	jsplugin.DefaultRegistry = jsplugin.NewRegistry()
	source, err := builtinplugins.Source("codebloom-image")
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.RegisterFactory(source, jsplugin.Options{Key: "codebloom-image"})
	require.NoError(t, err)
	base, setting := "https://fixture.invalid", `{"task_plugin_key":"codebloom-image"}`
	channel := model.Channel{Id: 47, Name: "Synthetic CodeBloom catalog route", Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled, Group: "default", Setting: &setting, BaseURL: &base}
	require.NoError(t, db.Create(&channel).Error)
	ids := []string{
		"ys-gemini-3-pro-image-preview", "ys-gemini-nano-banana-2.1",
		"ys-gpt-image-2.5", "ys-gpt-image-2.5-flare", "ys-gpt-image-2.5-sunburst",
		"ys-gpt-image-2k", "ys-nano-banana-2", "ys-nano-banana-pro",
	}
	modes, expressions := map[string]string{}, map[string]string{}
	for _, id := range ids {
		modes[id] = "tiered_expr"
		expressions[id] = `tier("synthetic", u("image_count") * (0.25 / 7.3))`
		require.NoError(t, db.Create(&model.Ability{Model: id, Group: "default", ChannelId: channel.Id, Enabled: true}).Error)
	}
	withTieredBillingConfig(t, modes, expressions)
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			bare := strings.TrimPrefix(id, "ys-")
			generation := jsplugin.DefaultRegistry.Generation()
			require.Empty(t, generation.LookupEndpointCandidates("POST", "/v1/images/generations", bare))
			require.NotEmpty(t, generation.LookupEndpointCandidates("POST", "/v1/images/generations", id))
			parameters := codebloom.ClientParameters(id)
			require.NotNil(t, parameters)
			record := model.PublishedModelConfiguration{Definition: model.ModelConfiguration{ModelName: id, Kind: "image", Enabled: true, Routes: []model.ModelConfigurationRoute{{ChannelID: channel.Id, Group: "default", UpstreamModel: bare, Enabled: true}}}}
			assert.Empty(t, unifiedModelRetailRows(t.Context(), id, record, parameters, []string{"default"}, t.Name()+"/bare"), "a bare native name misses the declared protocol endpoint and removes its public price rows")
			record.Definition.Routes[0].UpstreamModel = id
			rows := unifiedModelRetailRows(t.Context(), id, record, parameters, []string{"default"}, t.Name()+"/declared")
			require.Len(t, rows, 1, "the same enabled route under its declared ID has a real decode/meter retail row")
			assert.Equal(t, "CNY / image", rows[0]["unit"])
			price, err := decimal.NewFromString(rows[0]["retail_cny"].(string))
			require.NoError(t, err)
			assert.True(t, price.IsPositive())
		})
	}
}

func TestPublishedCodeBloomTextCatalogBothEndpoints(t *testing.T) {
	// Exercise the real handlers against an isolated in-memory catalog. No
	// HTTP client, login, provider submission or financial table is involved.
	oldDB, oldLogDB := model.DB, model.LOG_DB
	oldMain, oldLog := common.MainDatabaseType(), common.LogDatabaseType()
	oldCache := common.MemoryCacheEnabled
	common.OptionMapRWMutex.Lock()
	previousOptions := common.OptionMap
	common.OptionMap = maps.Clone(previousOptions)
	if common.OptionMap == nil {
		common.OptionMap = map[string]string{}
	}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		model.DB, model.LOG_DB = oldDB, oldLogDB
		common.SetDatabaseTypes(oldMain, oldLog)
		common.MemoryCacheEnabled = oldCache
		common.OptionMapRWMutex.Lock()
		common.OptionMap = previousOptions
		common.OptionMapRWMutex.Unlock()
		model.InvalidatePricingCache()
	})
	db := setupModelListControllerTestDB(t)
	common.MemoryCacheEnabled = false
	require.NoError(t, db.AutoMigrate(&model.Option{}, &model.TaskPlugin{}))
	ids := []string{"ys-kimi-k2.7-code", "ys-mimo-v2.5"}
	base := "https://fixture.invalid"
	channel := model.Channel{Id: 48, Type: constant.ChannelTypeOpenAI, Name: "Synthetic declared text", Status: common.ChannelStatusEnabled, Group: "default", Models: strings.Join(ids, ","), BaseURL: &base}
	require.NoError(t, db.Create(&channel).Error)
	require.NoError(t, db.First(&channel, channel.Id).Error)
	channelHash := model.CapacityChannelConfigHash(&channel)
	publications := map[string]model.PublishedModelConfiguration{}
	capacityConfig := model.ModelCapacityConfig{Schema: 1, Routes: []model.CapacityRoute{}}
	modes, expressions := map[string]string{}, map[string]string{}
	for index, id := range ids {
		version := strings.Repeat(string(rune('d'+index)), 64)
		publications[id] = model.PublishedModelConfiguration{Version: version, PublishedAt: 1797465600, Definition: model.ModelConfiguration{
			ModelName: id, DisplayName: id, Kind: "text", Enabled: true,
			Routes:        []model.ModelConfigurationRoute{{ChannelID: channel.Id, Group: "default", UpstreamModel: strings.TrimPrefix(id, "ys-"), Enabled: true}},
			ContextWindow: common.GetPointer(32768), MaxOutputTokens: common.GetPointer(8192), DefaultOutputTokens: common.GetPointer(8192), BudgetField: "max_tokens", Source: "Synthetic gateway policy, native limits unverified",
		}}
		capacityConfig.Routes = append(capacityConfig.Routes, model.CapacityRoute{Model: id, Group: "default", ChannelID: channel.Id, RouteModel: id, ContextWindow: common.GetPointer(32768), MaxOutputTokens: common.GetPointer(8192), DefaultOutputTokens: common.GetPointer(8192), BudgetField: "max_tokens", Source: "Synthetic gateway policy, native limits unverified", VerifiedAt: "2026-12-17", ChannelConfigHash: channelHash})
		require.NoError(t, db.Create(&model.Ability{Model: id, Group: "default", ChannelId: channel.Id, Enabled: true}).Error)
		modes[id], expressions[id] = "tiered_expr", `tier("synthetic", p * 1 + c * 2)`
	}
	withTieredBillingConfig(t, modes, expressions)
	document, err := common.Marshal(model.ModelConfigurationDocument{SchemaVersion: 1, Published: publications, Drafts: map[string]model.ModelConfigurationDraft{}, History: []model.ModelConfigurationHistory{}})
	require.NoError(t, err)
	capacityRaw, err := common.Marshal(capacityConfig)
	require.NoError(t, err)
	require.NoError(t, db.Create(&model.Option{Key: model.ModelCapacityOptionKey, Value: string(capacityRaw)}).Error)
	common.OptionMapRWMutex.Lock()
	common.OptionMap[model.ModelConfigurationKey] = string(document)
	common.OptionMap[model.ModelCapacityOptionKey] = string(capacityRaw)
	common.OptionMapRWMutex.Unlock()
	model.InvalidatePricingCache()
	responses := map[string]any{}
	for _, endpoint := range []struct {
		name, path, idKey string
		handler           gin.HandlerFunc
	}{
		{"models", "/v1/models", "id", func(c *gin.Context) { ListModels(c, constant.ChannelTypeOpenAI) }},
		{"pricing", "/api/pricing", "model_name", GetPricing},
	} {
		t.Run(endpoint.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			ctx.Request = httptest.NewRequest(http.MethodGet, endpoint.path, nil)
			ctx.Request.Header.Set(service.ModelLimitsVersionHeader, "2")
			common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
			common.SetContextKey(ctx, constant.ContextKeyTokenGroup, "default")
			endpoint.handler(ctx)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			var body map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &body))
			require.Equal(t, true, body["success"])
			rows, ok := body["data"].([]any)
			require.True(t, ok)
			require.Len(t, rows, 2)
			for _, raw := range rows {
				row := raw.(map[string]any)
				id := row[endpoint.idKey].(string)
				require.Contains(t, ids, id)
				assert.EqualValues(t, 32768, row["context_window"])
				assert.EqualValues(t, 8192, row["max_output_tokens"])
				assert.EqualValues(t, 8192, row["default_output_tokens"])
				caps := row["parameters"].(map[string]any)["x-text-capabilities"].(map[string]any)
				assert.EqualValues(t, 32768, caps["max_input_tokens"])
				assert.Equal(t, publications[id].Version, caps["revision"])
				assert.Equal(t, "2026-12-17T00:00:00Z", caps["checked_at"])
				assert.Equal(t, "available", caps["operational_status"])
				assert.Equal(t, "unverified", caps["verification"].(map[string]any)["tools"])
				assert.Equal(t, false, caps["tools"])
				assert.Nil(t, caps["native_max_input_tokens"])
			}
			responses[endpoint.name] = body
		})
	}
	if path := os.Getenv("TEST_CODEBLOOM_PUBLISHED_TEXT_CATALOG_OUTPUT"); path != "" {
		raw, err := common.Marshal(map[string]any{"synthetic": true, "producer": "TestPublishedCodeBloomTextCatalogBothEndpoints", "transport": "in-process httptest, no external HTTP", "responses": responses})
		require.NoError(t, err)
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		require.NoError(t, err)
		_, err = file.Write(raw)
		require.NoError(t, err)
		require.NoError(t, file.Close())
	}
}
