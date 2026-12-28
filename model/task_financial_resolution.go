package model

import (
	"context"
	"database/sql"
	"errors"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

// TaskFinancialResolutions reads the permanent financial closure independently
// of provider acceptance or completion. Callers supply tasks already selected
// by their existing owner/admin query; no supplied task metadata is trusted in
// place of the original main-database row.
func TaskFinancialResolutions(ctx context.Context, selected []*Task) (map[int64]*dto.TaskFinancialResolution, error) {
	result := make(map[int64]*dto.TaskFinancialResolution)
	if len(selected) == 0 {
		return result, nil
	}
	if DB == nil {
		return result, errors.New("task financial resolution database unavailable")
	}
	allowed := make(map[int64]*Task, len(selected))
	inconsistent := false
	ids := make([]int64, 0, len(selected))
	for _, task := range selected {
		if task == nil || task.ID <= 0 || task.UserId <= 0 || task.TaskID == "" {
			continue
		}
		if prior := allowed[task.ID]; prior != nil {
			if prior.UserId != task.UserId || prior.TaskID != task.TaskID {
				return result, errors.New("task financial resolution selection mismatch")
			}
			continue
		}
		allowed[task.ID] = task
		ids = append(ids, task.ID)
	}
	read := func(tx *gorm.DB) error {
		// This also bounds SQLite bind counts without changing page limits.
		for start := 0; start < len(ids); start += 400 {
			part := ids[start:min(start+400, len(ids))]
			var receipts []MediaPlatformRefund
			if err := tx.Where("task_db_id IN ?", part).Find(&receipts).Error; err != nil {
				return err
			}
			if len(receipts) == 0 {
				continue
			}
			taskIDs, requestIDs := make([]int64, 0, len(receipts)), make([]int64, 0, len(receipts))
			for _, receipt := range receipts {
				taskIDs = append(taskIDs, receipt.TaskDBID)
				requestIDs = append(requestIDs, receipt.FundingRequestRowID)
			}
			var tasks []Task
			var requests []WalletFundingRequest
			var events []WalletFundingEvent
			var allocations []WalletFundingAllocation
			if err := tx.Omit("data").Where("id IN ?", taskIDs).Find(&tasks).Error; err != nil {
				return err
			}
			if err := tx.Where("id IN ?", requestIDs).Find(&requests).Error; err != nil {
				return err
			}
			if err := tx.Where("funding_request_id IN ?", requestIDs).Find(&events).Error; err != nil {
				return err
			}
			if err := tx.Where("funding_request_id IN ?", requestIDs).Find(&allocations).Error; err != nil {
				return err
			}
			byTask := make(map[int64]*Task, len(tasks))
			byRequest := make(map[int64]*WalletFundingRequest, len(requests))
			byEvents := make(map[int64][]WalletFundingEvent)
			byAllocations := make(map[int64][]WalletFundingAllocation)
			for i := range tasks {
				byTask[tasks[i].ID] = &tasks[i]
			}
			for i := range requests {
				byRequest[requests[i].ID] = &requests[i]
			}
			for _, event := range events {
				byEvents[event.FundingRequestID] = append(byEvents[event.FundingRequestID], event)
			}
			for _, allocation := range allocations {
				byAllocations[allocation.FundingRequestID] = append(byAllocations[allocation.FundingRequestID], allocation)
			}
			for _, receipt := range receipts {
				task := byTask[receipt.TaskDBID]
				selection := allowed[receipt.TaskDBID]
				if task == nil || selection == nil || selection.UserId != task.UserId || selection.TaskID != task.TaskID {
					continue
				}
				view := taskFinancialResolution(task, &receipt, byRequest[receipt.FundingRequestRowID], byEvents[receipt.FundingRequestRowID], byAllocations[receipt.FundingRequestRowID])
				if view != nil {
					result[task.ID] = view
				} else {
					inconsistent = true
				}
			}
		}
		return nil
	}
	var err error
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		// The normal SQLite DSN uses BEGIN IMMEDIATE. These committed receipt
		// facts are permanent; plain reads avoid taking an empty writer lock.
		err = read(DB.WithContext(ctx))
	} else {
		err = DB.WithContext(ctx).Transaction(read, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	}
	if err != nil {
		return nil, err
	}
	if inconsistent {
		common.SysError(common.LogText("Ignored inconsistent task financial resolution"))
	}
	return result, nil
}

// taskFinancialResolution verifies only financial facts. It neither changes
// generation status nor interprets an expired capacity slot as vendor failure.
func taskFinancialResolution(task *Task, receipt *MediaPlatformRefund, request *WalletFundingRequest, events []WalletFundingEvent, allocations []WalletFundingAllocation) *dto.TaskFinancialResolution {
	if task == nil || receipt == nil || request == nil || task.ID <= 0 || task.Quota != 0 || task.UserId <= 0 ||
		receipt.ID <= 0 || receipt.TaskDBID != task.ID || receipt.TaskID != task.TaskID || receipt.UserID != task.UserId ||
		receipt.TokenID != task.PrivateData.TokenId || receipt.ChannelID != task.ChannelId || receipt.FundingRequestID == "" ||
		receipt.FundingRequestID != task.PrivateData.FundingRequestId || task.PrivateData.BillingSource != "wallet" || task.PrivateData.SubscriptionId != 0 ||
		receipt.Resolution != MediaPlatformUndeliveredRefunded || receipt.ProviderStatusAtRefund != string(TaskStatusUnknown) || receipt.CreatedAt <= 0 ||
		receipt.OriginalQuota <= 0 || receipt.OriginalQuota > common.MaxWalletQuota || receipt.OriginalPaidQuota < 0 || receipt.OriginalPaidQuota > receipt.OriginalQuota ||
		receipt.OriginalGiftQuota != receipt.OriginalQuota-receipt.OriginalPaidQuota || receipt.OriginalUnknownQuota != 0 ||
		request.ID != receipt.FundingRequestRowID || request.UserID != task.UserId || request.RequestID != receipt.FundingRequestID ||
		request.Purpose != receipt.Purpose || request.ChannelID != task.ChannelId || request.ModelName != task.Properties.OriginModelName ||
		request.Quota != 0 || request.PlatformRefundReceiptID != receipt.ID || request.LastEventID != receipt.RefundEventID ||
		receipt.OriginalFundingEventID <= 0 || receipt.RefundEventID <= 0 || receipt.OriginalFundingEventID == receipt.RefundEventID || len(events) != 2 {
		return nil
	}
	amount, err := decimal.NewFromString(receipt.OriginalCashCNY)
	if err != nil || amount.IsNegative() || receipt.OriginalPaidQuota == 0 && !amount.IsZero() {
		return nil
	}
	var original, returned *WalletFundingEvent
	for i := range events {
		event := &events[i]
		if event.UserID != task.UserId || event.FundingRequestID != request.ID || event.RequestID != request.RequestID || event.Purpose != request.Purpose || event.UnknownQuota != 0 || event.CashUnknownQuota != 0 {
			return nil
		}
		switch event.ID {
		case receipt.OriginalFundingEventID:
			original = event
		case receipt.RefundEventID:
			returned = event
		default:
			return nil
		}
	}
	if original == nil || returned == nil || original.DeltaQuota != receipt.OriginalQuota || original.TargetQuota != receipt.OriginalQuota ||
		original.PaidQuota != receipt.OriginalPaidQuota || original.GiftQuota != receipt.OriginalGiftQuota ||
		returned.DeltaQuota != -receipt.OriginalQuota || returned.TargetQuota != 0 || returned.PaidQuota != -receipt.OriginalPaidQuota || returned.GiftQuota != -receipt.OriginalGiftQuota {
		return nil
	}
	chargedCash, chargeErr := decimal.NewFromString(original.KnownCashRevenueCNY)
	returnedCash, returnErr := decimal.NewFromString(returned.KnownCashRevenueCNY)
	if chargeErr != nil || returnErr != nil || !chargedCash.Equal(amount) || !returnedCash.Equal(amount.Neg()) {
		return nil
	}
	for _, allocation := range allocations {
		cash, err := decimal.NewFromString(allocation.CashCNY)
		if allocation.FundingRequestID != request.ID || allocation.Quota != 0 || err != nil || !cash.IsZero() {
			return nil
		}
	}
	kind := task.PrivateData.MediaKind
	if kind == "" && IsH3Task(task) {
		kind = MediaVideo
	}
	if task.TaskID == "" || task.Properties.OriginModelName == "" || kind != MediaVideo && kind != MediaImage && kind != MediaAudio {
		return nil
	}
	sources := make([]string, 0, 2)
	if receipt.OriginalPaidQuota > 0 {
		sources = append(sources, "paid")
	}
	if receipt.OriginalGiftQuota > 0 {
		sources = append(sources, "gift")
	}
	return &dto.TaskFinancialResolution{SchemaVersion: 1, TaskID: task.TaskID, Model: task.Properties.OriginModelName, MediaKind: kind,
		State: "refunded", Resolution: receipt.Resolution, RefundConfirmed: true, RefundedAt: receipt.CreatedAt,
		FundingSources: sources, ProviderStatusAtRefund: receipt.ProviderStatusAtRefund, OriginalOperationClosed: true}
}
