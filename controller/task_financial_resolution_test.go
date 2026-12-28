package controller

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTaskFinancialResolutionProductReadDatabase(t *testing.T) {
	db, dialect := openTaskDialectDatabase(t, &model.Task{}, &model.User{})
	oldDB, oldLog := model.DB, model.LOG_DB
	oldMain, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
	model.DB, model.LOG_DB = db, db
	common.SetDatabaseTypes(dialect, dialect)
	t.Cleanup(func() { model.DB, model.LOG_DB = oldDB, oldLog; common.SetDatabaseTypes(oldMain, oldLogType) })
	task := model.Task{TaskID: "task_original_refunded", UserId: 7, ChannelId: 5, Platform: "document", Status: model.TaskStatusUnknown, CreatedAt: 100,
		Properties:  model.Properties{OriginModelName: "synthetic-video", Input: "original ordered reference bytes"},
		PrivateData: model.TaskPrivateData{Key: "never-public-source-key", TokenId: 8, FundingRequestId: "original-request", BillingSource: "wallet", MediaKind: model.MediaVideo}}
	require.NoError(t, db.Create(&task).Error)
	funding := model.WalletFundingRequest{UserID: 7, IdentityHash: "synthetic-request-identity", RequestID: "original-request", Purpose: "relay", ModelName: "synthetic-video", ChannelID: 5}
	require.NoError(t, db.Create(&funding).Error)
	charged := model.WalletFundingEvent{UserID: 7, FundingRequestID: funding.ID, RequestID: funding.RequestID, Purpose: "relay", DeltaQuota: 100, PaidQuota: 60, GiftQuota: 40, KnownCashRevenueCNY: "1.25", TargetQuota: 100}
	returned := model.WalletFundingEvent{UserID: 7, FundingRequestID: funding.ID, RequestID: funding.RequestID, Purpose: "relay", DeltaQuota: -100, PaidQuota: -60, GiftQuota: -40, KnownCashRevenueCNY: "-1.25"}
	require.NoError(t, db.Create(&charged).Error)
	require.NoError(t, db.Create(&returned).Error)
	receipt := model.MediaPlatformRefund{TaskDBID: task.ID, TaskID: task.TaskID, UserID: 7, TokenID: 8, ChannelID: 5, FundingRequestRowID: funding.ID,
		FundingRequestID: funding.RequestID, Purpose: "relay", Resolution: model.MediaPlatformUndeliveredRefunded, OperationID: "synthetic-return-operator",
		OriginalQuota: 100, OriginalPaidQuota: 60, OriginalGiftQuota: 40, OriginalCashCNY: "1.25", OriginalFundingEventID: charged.ID, RefundEventID: returned.ID, ProviderStatusAtRefund: "UNKNOWN", CreatedAt: 1798408351}
	require.NoError(t, db.Create(&receipt).Error)
	require.NoError(t, db.Model(&funding).Updates(map[string]any{"platform_refund_receipt_id": receipt.ID, "last_event_id": returned.ID}).Error)
	router := gin.New()
	router.GET("/v1/tasks/:key", func(c *gin.Context) { c.Set("id", 7); GetTask(c) })
	router.GET("/other/:key", func(c *gin.Context) { c.Set("id", 8); GetTask(c) })
	var canonical map[string]any
	for range 3 {
		writer := httptest.NewRecorder()
		router.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/v1/tasks/"+task.TaskID, nil))
		require.Equal(t, http.StatusOK, writer.Code)
		require.NoError(t, common.Unmarshal(writer.Body.Bytes(), &canonical))
		assert.Equal(t, "UNKNOWN", canonical["status"])
		assert.NotContains(t, writer.Body.String(), "never-public-source-key")
		assert.NotContains(t, canonical, "submission_receipt")
		assert.NotContains(t, canonical, "provider_terminal_confirmed")
		financial, ok := canonical["financial_resolution"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "refunded", financial["state"])
		assert.Equal(t, false, financial["automatic_retry"])
	}
	wrong := httptest.NewRecorder()
	router.ServeHTTP(wrong, httptest.NewRequest(http.MethodGet, "/other/"+task.TaskID, nil))
	assert.Equal(t, http.StatusNotFound, wrong.Code)
	userTasks := model.TaskGetAllUserTask(7, 0, 20, model.SyncTaskQueryParams{})
	require.Len(t, userTasks, 1)
	assert.Zero(t, userTasks[0].ChannelId)
	userDTO := tasksToDto(t.Context(), userTasks, false, common.RoleCommonUser)
	require.NotNil(t, userDTO[0].FinancialResolution)
	assert.Zero(t, userDTO[0].ChannelId, "the original private channel remains omitted")
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/media-v2/tasks/"+task.TaskID, nil)
	ctx.Set("id", 7)
	quote := model.MediaGenerationQuote{Kind: "video", TaskID: task.TaskID, TaskDBID: task.ID, UserID: 7, TokenID: 8, UsageFactsJSON: "{}"}
	native, err := projectMediaV2TaskForClient(ctx, &task, &quote)
	require.NoError(t, err)
	require.Contains(t, native, "financial_resolution")
	assert.Equal(t, "unknown", native["status"])
	assert.Equal(t, false, native["is_final"])
	var stored model.Task
	require.NoError(t, db.First(&stored, task.ID).Error)
	assert.Equal(t, task, stored, "GETs never rewrite task or reference inputs")
	var count int64
	require.NoError(t, db.Model(&model.WalletFundingEvent{}).Count(&count).Error)
	assert.EqualValues(t, 2, count)
	// Optional Root-owned export is a synthetic actual-controller fixture, not
	// a live or authenticated production request. Never replace prior evidence.
	if prefix := os.Getenv("TEST_TASK_FINANCIAL_FIXTURE_OUTPUT"); prefix != "" {
		require.True(t, filepath.IsAbs(prefix))
		data, err := common.Marshal(map[string]any{"synthetic": true, "dialect": dialect, "canonical": canonical, "native": native, "user_task": userDTO[0]})
		require.NoError(t, err)
		file, err := os.OpenFile(prefix+"-"+string(dialect)+".json", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		require.NoError(t, err)
		_, err = file.Write(data)
		require.NoError(t, err)
		require.NoError(t, file.Sync())
		require.NoError(t, file.Close())
	}
}
