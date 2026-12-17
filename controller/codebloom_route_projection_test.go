package controller

import (
	"fmt"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/codebloom"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	builtinplugins "github.com/QuantumNous/new-api/plugins"
	"github.com/QuantumNous/new-api/setting/operation_setting"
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
