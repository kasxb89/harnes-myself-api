package model

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func financialResolutionValues() (Task, MediaPlatformRefund, WalletFundingRequest, []WalletFundingEvent) {
	task := Task{ID: 14, TaskID: "task_original_public", UserId: 7, ChannelId: 5, Platform: "35", Status: TaskStatusUnknown,
		Properties:  Properties{OriginModelName: "MiniMax-H3", UpstreamModelName: "MiniMax-H3", Input: "ordered original references"},
		PrivateData: TaskPrivateData{TokenId: 8, FundingRequestId: "original-request", BillingSource: "wallet", Key: "never-public-original-secret"}}
	receipt := MediaPlatformRefund{ID: 20, TaskDBID: task.ID, TaskID: task.TaskID, UserID: 7, TokenID: 8, ChannelID: 5,
		FundingRequestRowID: 30, FundingRequestID: "original-request", Purpose: "relay", Resolution: MediaPlatformUndeliveredRefunded,
		OriginalQuota: 100, OriginalPaidQuota: 60, OriginalGiftQuota: 40, OriginalCashCNY: "1.2345678901234567890123456789",
		OriginalFundingEventID: 40, RefundEventID: 41, ProviderStatusAtRefund: "UNKNOWN", CreatedAt: 1798408351}
	request := WalletFundingRequest{ID: 30, UserID: 7, RequestID: "original-request", Purpose: "relay", ModelName: "MiniMax-H3", ChannelID: 5,
		LastEventID: 41, PlatformRefundReceiptID: 20}
	events := []WalletFundingEvent{
		{ID: 40, UserID: 7, FundingRequestID: 30, RequestID: "original-request", Purpose: "relay", DeltaQuota: 100, PaidQuota: 60, GiftQuota: 40, KnownCashRevenueCNY: receipt.OriginalCashCNY, TargetQuota: 100},
		{ID: 41, UserID: 7, FundingRequestID: 30, RequestID: "original-request", Purpose: "relay", DeltaQuota: -100, PaidQuota: -60, GiftQuota: -40, KnownCashRevenueCNY: "-" + receipt.OriginalCashCNY},
	}
	return task, receipt, request, events
}

func TestTaskFinancialResolutionValidation(t *testing.T) {
	task, receipt, request, events := financialResolutionValues()
	view := taskFinancialResolution(&task, &receipt, &request, events, nil)
	require.NotNil(t, view)
	assert.Equal(t, []string{"paid", "gift"}, view.FundingSources)
	assert.Equal(t, "video", view.MediaKind)
	assert.Equal(t, "refunded", view.State)
	assert.False(t, view.AutomaticRetry)
	assert.True(t, view.OriginalOperationClosed)
	assert.Equal(t, TaskStatus(TaskStatusUnknown), task.Status)
	encoded, err := common.Marshal(view)
	require.NoError(t, err)
	for _, forbidden := range []string{"never-public", "cash", "quota", "funding_request", "lot_id", "token_id", "channel_id", "manifest", "submission_state", "upstream_submitted"} {
		assert.NotContains(t, string(encoded), forbidden)
	}
	for _, test := range []struct {
		name string
		edit func(*Task, *MediaPlatformRefund, *WalletFundingRequest, *[]WalletFundingEvent, *[]WalletFundingAllocation)
	}{
		{"wrong owner", func(t *Task, _ *MediaPlatformRefund, _ *WalletFundingRequest, _ *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			t.UserId++
		}},
		{"wrong task", func(_ *Task, r *MediaPlatformRefund, _ *WalletFundingRequest, _ *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			r.TaskID = "another"
		}},
		{"wrong token", func(t *Task, _ *MediaPlatformRefund, _ *WalletFundingRequest, _ *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			t.PrivateData.TokenId++
		}},
		{"wrong channel", func(_ *Task, r *MediaPlatformRefund, _ *WalletFundingRequest, _ *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			r.ChannelID++
		}},
		{"original still charged", func(t *Task, _ *MediaPlatformRefund, _ *WalletFundingRequest, _ *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			t.Quota = 100
		}},
		{"missing permanent marker", func(_ *Task, _ *MediaPlatformRefund, f *WalletFundingRequest, _ *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			f.PlatformRefundReceiptID = 0
		}},
		{"wrong last event", func(_ *Task, _ *MediaPlatformRefund, f *WalletFundingRequest, _ *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			f.LastEventID++
		}},
		{"missing negative event", func(_ *Task, _ *MediaPlatformRefund, _ *WalletFundingRequest, e *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			*e = (*e)[:1]
		}},
		{"wrong negative cash", func(_ *Task, _ *MediaPlatformRefund, _ *WalletFundingRequest, e *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			(*e)[1].KnownCashRevenueCNY = "-1"
		}},
		{"gift converted to paid", func(_ *Task, _ *MediaPlatformRefund, _ *WalletFundingRequest, e *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			(*e)[1].PaidQuota = -100
			(*e)[1].GiftQuota = 0
		}},
		{"unknown source", func(_ *Task, r *MediaPlatformRefund, _ *WalletFundingRequest, _ *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			r.OriginalUnknownQuota = 1
		}},
		{"another request event", func(_ *Task, _ *MediaPlatformRefund, _ *WalletFundingRequest, e *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			(*e)[1].RequestID = "other"
		}},
		{"nonzero allocation", func(_ *Task, _ *MediaPlatformRefund, _ *WalletFundingRequest, _ *[]WalletFundingEvent, a *[]WalletFundingAllocation) {
			*a = []WalletFundingAllocation{{FundingRequestID: 30, Quota: 1, CashCNY: "0"}}
		}},
		{"zero quota nonzero reserved cash", func(_ *Task, _ *MediaPlatformRefund, _ *WalletFundingRequest, _ *[]WalletFundingEvent, a *[]WalletFundingAllocation) {
			*a = []WalletFundingAllocation{{FundingRequestID: 30, CashCNY: "0.1"}}
		}},
		{"supplier status forged", func(_ *Task, r *MediaPlatformRefund, _ *WalletFundingRequest, _ *[]WalletFundingEvent, _ *[]WalletFundingAllocation) {
			r.ProviderStatusAtRefund = "FAILURE"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			task, receipt, request, events := financialResolutionValues()
			var allocations []WalletFundingAllocation
			test.edit(&task, &receipt, &request, &events, &allocations)
			assert.Nil(t, taskFinancialResolution(&task, &receipt, &request, events, allocations))
		})
	}
	t.Run("gift only original cash zero", func(t *testing.T) {
		task, receipt, request, events := financialResolutionValues()
		receipt.OriginalPaidQuota, receipt.OriginalGiftQuota, receipt.OriginalCashCNY = 0, 100, "0"
		events[0].PaidQuota, events[0].GiftQuota, events[0].KnownCashRevenueCNY = 0, 100, "0"
		events[1].PaidQuota, events[1].GiftQuota, events[1].KnownCashRevenueCNY = 0, -100, "0"
		task.Platform, task.PrivateData.MediaKind = "codebloom-image", MediaImage
		view := taskFinancialResolution(&task, &receipt, &request, events, nil)
		require.NotNil(t, view)
		assert.Equal(t, []string{"gift"}, view.FundingSources)
		assert.Equal(t, MediaImage, view.MediaKind)
	})
	t.Run("late provider result does not erase original return", func(t *testing.T) {
		task, receipt, request, events := financialResolutionValues()
		task.Status = TaskStatusSuccess
		view := taskFinancialResolution(&task, &receipt, &request, events, nil)
		require.NotNil(t, view)
		assert.Equal(t, "UNKNOWN", view.ProviderStatusAtRefund)
		assert.Equal(t, TaskStatus(TaskStatusSuccess), task.Status)
	})
}

// Root runs this case through the normal disposable three-database harness.
func TestTaskFinancialResolutionDatabase(t *testing.T) {
	for _, gift := range []bool{false, true} {
		t.Run(map[bool]string{false: "paid", true: "gift"}[gift], func(t *testing.T) {
			f := newPlatformRefundSourceFixture(t, 100, gift)
			before, err := TaskFinancialResolutions(t.Context(), []*Task{&f.old})
			require.NoError(t, err)
			assert.Empty(t, before, "quota alone cannot create a financial resolution")
			returned, err := ApplyMediaPlatformRefund(t.Context(), f.input)
			require.NoError(t, err)
			require.True(t, returned.Applied)
			var original Task
			require.NoError(t, f.db.First(&original, f.old.ID).Error)
			var eventCount int64
			require.NoError(t, f.db.Model(&WalletFundingEvent{}).Count(&eventCount).Error)
			for range 3 {
				// A task list intentionally omits channel_id. The loader must
				// validate its own original channel without exposing that ID.
				selected := Task{ID: original.ID, TaskID: original.TaskID, UserId: original.UserId}
				views, err := TaskFinancialResolutions(t.Context(), []*Task{&selected})
				require.NoError(t, err)
				require.Len(t, views, 1)
				assert.Equal(t, original.TaskID, views[original.ID].TaskID)
				assert.Equal(t, "refunded", views[original.ID].State)
				assert.Equal(t, TaskStatus(TaskStatusUnknown), original.Status)
			}
			var afterCount int64
			require.NoError(t, f.db.Model(&WalletFundingEvent{}).Count(&afterCount).Error)
			assert.Equal(t, eventCount, afterCount, "repeated reads append no money events")
			var after Task
			require.NoError(t, f.db.First(&after, original.ID).Error)
			assert.Equal(t, original, after, "read never rewrites task, parameters or references")
			wrong := original
			wrong.UserId++
			views, err := TaskFinancialResolutions(t.Context(), []*Task{&wrong})
			require.NoError(t, err)
			assert.Empty(t, views)
			require.NoError(t, f.db.Model(&WalletFundingRequest{}).Where("id = ?", returned.Receipt.FundingRequestRowID).UpdateColumn("platform_refund_receipt_id", 0).Error)
			views, err = TaskFinancialResolutions(t.Context(), []*Task{&original})
			require.NoError(t, err)
			assert.Empty(t, views, "missing financial marker cannot be replaced by a receipt row")
			assert.NotEmpty(t, strings.TrimSpace(string(returned.Receipt.OriginalAllocationsJSON)))
		})
	}
}
