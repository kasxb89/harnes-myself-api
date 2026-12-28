package relay

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFinancialResolutionLegacyTaskReadDatabase(t *testing.T) {
	db := setupRelayChannelDB(t)
	models := append([]any{&model.Task{}}, model.WalletFundingModels()...)
	require.NoError(t, db.AutoMigrate(models...))
	task := model.Task{TaskID: "task_original_financial_legacy", UserId: 7, ChannelId: 5, Platform: "document", Status: model.TaskStatusUnknown,
		Properties:  model.Properties{OriginModelName: "synthetic-video"},
		PrivateData: model.TaskPrivateData{Key: "never-public-source-key", TokenId: 8, FundingRequestId: "original-request", BillingSource: "wallet", MediaKind: model.MediaVideo}}
	require.NoError(t, db.Create(&task).Error)
	funding := model.WalletFundingRequest{UserID: 7, IdentityHash: "original-identity", RequestID: "original-request", Purpose: "relay", ModelName: "synthetic-video", ChannelID: 5}
	require.NoError(t, db.Create(&funding).Error)
	charged := model.WalletFundingEvent{UserID: 7, FundingRequestID: funding.ID, RequestID: funding.RequestID, Purpose: "relay", DeltaQuota: 100, GiftQuota: 100, KnownCashRevenueCNY: "0", TargetQuota: 100}
	returned := model.WalletFundingEvent{UserID: 7, FundingRequestID: funding.ID, RequestID: funding.RequestID, Purpose: "relay", DeltaQuota: -100, GiftQuota: -100, KnownCashRevenueCNY: "0"}
	require.NoError(t, db.Create(&charged).Error)
	require.NoError(t, db.Create(&returned).Error)
	receipt := model.MediaPlatformRefund{TaskDBID: task.ID, TaskID: task.TaskID, UserID: 7, TokenID: 8, ChannelID: 5, FundingRequestRowID: funding.ID,
		FundingRequestID: funding.RequestID, Purpose: "relay", Resolution: model.MediaPlatformUndeliveredRefunded, OperationID: "synthetic-return-operator",
		OriginalQuota: 100, OriginalGiftQuota: 100, OriginalCashCNY: "0", OriginalFundingEventID: charged.ID, RefundEventID: returned.ID, ProviderStatusAtRefund: "UNKNOWN", CreatedAt: 1798408351}
	require.NoError(t, db.Create(&receipt).Error)
	require.NoError(t, db.Model(&funding).Updates(map[string]any{"platform_refund_receipt_id": receipt.ID, "last_event_id": returned.ID}).Error)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/video/generations/"+task.TaskID, nil)
	ctx.Params = gin.Params{{Key: "task_id", Value: task.TaskID}}
	ctx.Set("id", 7)
	body, taskError := videoFetchByIDRespBodyBuilder(ctx)
	require.Nil(t, taskError)
	var wire map[string]any
	require.NoError(t, common.Unmarshal(body, &wire))
	require.Contains(t, wire, "financial_resolution")
	data, ok := wire["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, wire["financial_resolution"], data["financial_resolution"], "both normal envelope readers retain the same owned result")
	assert.Equal(t, "UNKNOWN", data["status"])
	assert.NotContains(t, string(body), "never-public-source-key")
	assert.NotContains(t, wire, "submission_receipt")
	assert.NotContains(t, wire, "provider_terminal_confirmed")
	var count int64
	require.NoError(t, db.Model(&model.WalletFundingEvent{}).Count(&count).Error)
	assert.EqualValues(t, 2, count)
}
