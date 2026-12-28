package controller

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type xiaoshuUnattendedPeriod struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

type xiaoshuUnattendedConfig struct {
	Enabled         bool                     `json:"enabled"`
	WaitSeconds     int                      `json:"waitSeconds"`
	MessageText     string                   `json:"messageText"`
	ScopeMode       string                   `json:"scopeMode"`
	SelectedShopIDs []int                    `json:"selectedShopIds"`
	ActivePeriod    *xiaoshuUnattendedPeriod `json:"activePeriod"`
}

func readXiaoshuUnattendedConfig(tx *gorm.DB, company int) (xiaoshuUnattendedConfig, error) {
	config := xiaoshuUnattendedConfig{WaitSeconds: 60, ScopeMode: "ALL", SelectedShopIDs: []int{}}
	var document model.XiaoshuDocument
	err := tx.Where("company_id = ? AND kind = ? AND doc_key = ?", company, "unattended-config", "user").First(&document).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return config, nil
	}
	if err == nil {
		err = common.UnmarshalJsonStr(document.Payload, &config)
	}
	return config, err
}

func (config xiaoshuUnattendedConfig) effective(at int64) bool {
	if !config.Enabled {
		return false
	}
	if config.ActivePeriod == nil {
		return true
	}
	clock := time.UnixMilli(at).In(time.FixedZone("Beijing", 8*60*60)).Format("15:04")
	start, end := config.ActivePeriod.Start, config.ActivePeriod.End
	if start < end {
		return clock >= start && clock < end
	}
	return clock >= start || clock < end
}

func XiaoshuUnattendedConfig(c *gin.Context) {
	company := XiaoshuCompany(c)
	if !strings.HasSuffix(c.Request.URL.Path, "/save") {
		config, err := readXiaoshuUnattendedConfig(model.DB, company)
		if err != nil {
			xiaoshuAuthError(c, http.StatusServiceUnavailable, "无人值守设置读取失败")
			return
		}
		c.JSON(http.StatusOK, config)
		return
	}
	var config xiaoshuUnattendedConfig
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 128<<10)
	if common.DecodeJson(c.Request.Body, &config) != nil || config.WaitSeconds < 5 || config.WaitSeconds > 3600 ||
		(config.ScopeMode != "ALL" && config.ScopeMode != "SELECTED") || len(config.SelectedShopIDs) > 10000 {
		xiaoshuAuthError(c, http.StatusBadRequest, "无人值守设置无效")
		return
	}
	config.MessageText = strings.TrimSpace(config.MessageText)
	if len(utf16.Encode([]rune(config.MessageText))) > 500 || (config.Enabled && config.MessageText == "") {
		xiaoshuAuthError(c, http.StatusBadRequest, "请填写不超过 500 字的话术")
		return
	}
	slices.Sort(config.SelectedShopIDs)
	config.SelectedShopIDs = slices.Compact(config.SelectedShopIDs)
	if config.SelectedShopIDs == nil {
		config.SelectedShopIDs = []int{}
	}
	if (len(config.SelectedShopIDs) > 0 && config.SelectedShopIDs[0] <= 0) ||
		(config.Enabled && config.ScopeMode == "SELECTED" && len(config.SelectedShopIDs) == 0) {
		xiaoshuAuthError(c, http.StatusBadRequest, "请选择要接待的店铺")
		return
	}
	if period := config.ActivePeriod; period != nil {
		_, startErr := time.Parse("15:04", period.Start)
		_, endErr := time.Parse("15:04", period.End)
		if startErr != nil || endErr != nil || period.Start == period.End || len(period.Start) != 5 || len(period.End) != 5 {
			xiaoshuAuthError(c, http.StatusBadRequest, "无人值守生效时段无效")
			return
		}
	}
	encoded, err := common.Marshal(config)
	if err == nil {
		err = model.WithXiaoshuDocuments(company, func(tx *gorm.DB) error {
			var document model.XiaoshuDocument
			err := tx.Where("company_id = ? AND kind = ? AND doc_key = ?", company, "unattended-config", "user").First(&document).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return tx.Create(&model.XiaoshuDocument{CompanyId: company, Kind: "unattended-config", DocKey: "user", Payload: string(encoded), UpdatedAt: time.Now().Unix()}).Error
			}
			if err != nil {
				return err
			}
			return tx.Model(&document).Updates(map[string]any{"payload": string(encoded), "updated_at": time.Now().Unix()}).Error
		})
	}
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "无人值守设置保存失败")
		return
	}
	c.JSON(http.StatusOK, config)
}

type xiaoshuUnattendedTurn struct {
	TaskID                 string `json:"taskId"`
	ShopID                 int    `json:"shopId"`
	ShopAccountID          int    `json:"shopAccountId"`
	BuyerID                string `json:"buyerId"`
	BuyerName              string `json:"buyerName"`
	ConversationID         string `json:"conversationId"`
	BuyerMessageID         string `json:"buyerMessageId"`
	BuyerMessageText       string `json:"buyerMessageText"`
	FirstBuyerAt           int64  `json:"firstBuyerAt"`
	PlatformChatID         string `json:"platformChatId"`
	PlatformConversationID string `json:"platformConversationId"`
	Content                string `json:"content"`
	Status                 string `json:"status"`
	SentAt                 int64  `json:"sentAt"`
	EvidenceType           string `json:"evidenceType"`
	EvidenceRef            string `json:"evidenceRef"`
	PlatformMessageID      string `json:"platformMessageId"`
	Reason                 string `json:"reason"`
	TokenHash              string `json:"tokenHash,omitempty"`
}

func (turn xiaoshuUnattendedTurn) key() string {
	value := fmt.Sprintf("%d\x00%s\x00%s", turn.ShopAccountID, turn.ConversationID, turn.BuyerMessageID)
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func (turn xiaoshuUnattendedTurn) validResult() bool {
	if !slices.Contains([]string{"SENT", "FAILED", "UNKNOWN", "CANCELLED"}, turn.Status) || turn.SentAt <= 0 ||
		turn.SentAt > time.Now().UnixMilli()+5000 || len(turn.EvidenceRef) > 800 || len(turn.PlatformMessageID) > 800 || len([]rune(turn.Reason)) > 300 {
		return false
	}
	return turn.Status != "SENT" || ((turn.EvidenceRef != "" || turn.PlatformMessageID != "") &&
		slices.Contains([]string{"PLATFORM_MESSAGE_ID", "WORKBENCH_RENDERED", "SDK_CONFIRMED"}, turn.EvidenceType))
}

// Claims and offline reconciliation share the same account/message key; a
// timeout, changed task ID or restart never grants a second send attempt.
func XiaoshuUnattendedClaim(c *gin.Context) {
	var turn xiaoshuUnattendedTurn
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	if common.DecodeJson(c.Request.Body, &turn) != nil || turn.TaskID == "" || len(turn.TaskID) > 128 ||
		turn.ShopID <= 0 || turn.ShopAccountID <= 0 || turn.BuyerID == "" || turn.ConversationID == "" ||
		turn.BuyerMessageID == "" || turn.FirstBuyerAt <= 0 {
		xiaoshuAuthError(c, http.StatusBadRequest, "无人值守会话信息不完整")
		return
	}
	company, now := XiaoshuCompany(c), time.Now().UnixMilli()
	offline := strings.HasSuffix(c.Request.URL.Path, "/reconcile")
	if offline && (!turn.validResult() || turn.SentAt < now-7*24*60*60*1000 || turn.Content == "" || len(utf16.Encode([]rune(turn.Content))) > 500) {
		xiaoshuAuthError(c, http.StatusBadRequest, "离线发送回执无效或已超过七天")
		return
	}
	result := gin.H{"allowed": false}
	err := model.WithXiaoshuDocuments(company, func(tx *gorm.DB) error {
		var document model.XiaoshuDocument
		err := tx.Where("company_id = ? AND kind = ? AND doc_key = ?", company, "unattended-record", turn.key()).First(&document).Error
		if err == nil {
			var existing xiaoshuUnattendedTurn
			if err := common.UnmarshalJsonStr(document.Payload, &existing); err != nil {
				return err
			}
			result["status"], result["reason"] = existing.Status, "本条消息已领取，不会重复发送"
			if offline && existing.TaskID == turn.TaskID && existing.Status == turn.Status {
				result["replyRecordId"] = document.Id
				delete(result, "reason")
			}
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		var account, shop model.XiaoshuDocument
		if err := tx.Where("company_id = ? AND kind = ?", company, "account").First(&account, turn.ShopAccountID).Error; err != nil {
			result["status"] = "ACCOUNT_UNAVAILABLE"
			return nil
		}
		if err := tx.Where("company_id = ?", company).First(&shop, turn.ShopID).Error; err != nil {
			result["status"] = "SHOP_UNAVAILABLE"
			return nil
		}
		var identity map[string]any
		if err := common.UnmarshalJsonStr(account.Payload, &identity); err != nil {
			return err
		}
		code := strings.TrimPrefix(shop.Kind, "shop:")
		if err := model.RequireWorkbenchModule(tx, company, model.WorkbenchModuleForPlatform(code)); err != nil {
			if err == model.ErrWorkbenchModuleDenied {
				result["status"] = "MODULE_NOT_GRANTED"
				return nil
			}
			return err
		}
		if shop.Kind == code || xiaoshuText(identity["platformId"]) != fmt.Sprint(xiaoshuPlatformIdByCode[code]) ||
			xiaoshuText(identity["platformShopId"]) != shop.DocKey {
			result["status"] = "SHOP_MISMATCH"
			return nil
		}
		token := ""
		if !offline {
			config, err := readXiaoshuUnattendedConfig(tx, company)
			if err != nil {
				return err
			}
			if !config.effective(now) || !config.effective(turn.FirstBuyerAt) || config.MessageText == "" ||
				(config.ScopeMode == "SELECTED" && !slices.Contains(config.SelectedShopIDs, turn.ShopID)) {
				result["status"] = "DISABLED"
				return nil
			}
			due := turn.FirstBuyerAt + int64(config.WaitSeconds)*1000
			if now < due {
				result["status"] = "EARLY"
				return nil
			}
			if now > due+20000 {
				result["status"] = "EXPIRED"
				return nil
			}
			secret := make([]byte, 32)
			if _, err := rand.Read(secret); err != nil {
				return err
			}
			token = hex.EncodeToString(secret)
			digest := sha256.Sum256([]byte(token))
			turn.TokenHash = hex.EncodeToString(digest[:])
			turn.Content, turn.Status = config.MessageText, "CLAIMED"
			turn.SentAt, turn.EvidenceType, turn.EvidenceRef, turn.PlatformMessageID, turn.Reason = 0, "", "", "", ""
		} else {
			turn.TokenHash = ""
		}
		encoded, err := common.Marshal(turn)
		if err != nil {
			return err
		}
		document = model.XiaoshuDocument{CompanyId: company, Kind: "unattended-record", DocKey: turn.key(), Payload: string(encoded), UpdatedAt: time.Now().Unix()}
		if err := tx.Create(&document).Error; err != nil {
			return err
		}
		result["status"] = turn.Status
		if offline {
			result["replyRecordId"] = document.Id
		} else {
			result["allowed"], result["recordId"], result["token"], result["content"] = true, document.Id, token, turn.Content
		}
		return nil
	})
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "无人值守记录保存失败")
		return
	}
	c.JSON(http.StatusOK, result)
}

func XiaoshuUnattendedResult(c *gin.Context) {
	var input struct {
		xiaoshuUnattendedTurn
		RecordID int    `json:"recordId"`
		Token    string `json:"token"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	if common.DecodeJson(c.Request.Body, &input) != nil || input.RecordID <= 0 || len(input.Token) != 64 || !input.validResult() {
		xiaoshuAuthError(c, http.StatusBadRequest, "发送回执无效")
		return
	}
	result := gin.H{}
	err := model.WithXiaoshuDocuments(XiaoshuCompany(c), func(tx *gorm.DB) error {
		var document model.XiaoshuDocument
		if err := tx.Where("company_id = ? AND kind = ?", XiaoshuCompany(c), "unattended-record").First(&document, input.RecordID).Error; err != nil {
			return err
		}
		var turn xiaoshuUnattendedTurn
		if err := common.UnmarshalJsonStr(document.Payload, &turn); err != nil {
			return err
		}
		digest := sha256.Sum256([]byte(input.Token))
		if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(digest[:])), []byte(turn.TokenHash)) != 1 {
			return gorm.ErrRecordNotFound
		}
		if turn.Status == "CLAIMED" {
			turn.Status, turn.SentAt = input.Status, input.SentAt
			turn.EvidenceType, turn.EvidenceRef = input.EvidenceType, input.EvidenceRef
			turn.PlatformMessageID, turn.Reason = input.PlatformMessageID, input.Reason
			encoded, err := common.Marshal(turn)
			if err != nil {
				return err
			}
			if err := tx.Model(&document).Updates(map[string]any{"payload": string(encoded), "updated_at": time.Now().Unix()}).Error; err != nil {
				return err
			}
		}
		result["status"] = turn.Status
		if turn.Status == "SENT" {
			result["replyRecordId"] = document.Id
		}
		return nil
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		xiaoshuAuthError(c, http.StatusNotFound, "发送领取凭据无效")
		return
	}
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "发送回执保存失败")
		return
	}
	c.JSON(http.StatusOK, result)
}
