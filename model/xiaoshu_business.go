package model

import (
	"encoding/json"
	"strings"
	"time"
)

// XiaoshuDocument stores platform-collected payloads (shops, chats, products,
// scores, staff records) before they are projected into queryable views.
type XiaoshuDocument struct {
	Id        int    `json:"id"`
	CompanyId int    `json:"company_id" gorm:"index:idx_xiaoshu_doc_company_kind"`
	Kind      string `json:"kind" gorm:"type:varchar(64);index:idx_xiaoshu_doc_company_kind"`
	DocKey    string `json:"doc_key" gorm:"type:varchar(128);index"`
	Payload   string `json:"payload" gorm:"type:text"`
	UpdatedAt int64  `json:"updated_at"`
}

// XiaoshuUpload records uploaded media so the client can fetch it back.
type XiaoshuUpload struct {
	Id          int    `json:"id"`
	CompanyId   int    `json:"company_id" gorm:"index"`
	Name        string `json:"name" gorm:"type:varchar(80);uniqueIndex"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type" gorm:"type:varchar(120)"`
	CreatedAt   int64  `json:"created_at"`
}

// XiaoshuBlacklist is the server-side buyer gate used before AI replies.
type XiaoshuBlacklist struct {
	Id            int    `json:"id"`
	CompanyId     int    `json:"company_id" gorm:"index:idx_xiaoshu_blacklist"`
	ShopAccountId string `json:"shop_account_id" gorm:"type:varchar(128);index:idx_xiaoshu_blacklist"`
	BuyerId       string `json:"buyer_id" gorm:"type:varchar(128);index:idx_xiaoshu_blacklist"`
	ExpiresAt     int64  `json:"expires_at"`
	CreatedAt     int64  `json:"created_at"`
}

func SaveXiaoshuDocument(companyId int, kind, key, payload string) error {
	now := time.Now().Unix()
	var existing XiaoshuDocument
	err := DB.Where("company_id = ? AND kind = ? AND doc_key = ?", companyId, kind, key).First(&existing).Error
	if err == nil {
		return DB.Model(&XiaoshuDocument{}).Where("id = ?", existing.Id).
			Updates(map[string]any{"payload": payload, "updated_at": now}).Error
	}
	return DB.Create(&XiaoshuDocument{CompanyId: companyId, Kind: kind, DocKey: key, Payload: payload, UpdatedAt: now}).Error
}

func ListXiaoshuDocuments(companyId int, kind string) ([]XiaoshuDocument, error) {
	var documents []XiaoshuDocument
	err := DB.Where("company_id = ? AND kind = ?", companyId, kind).Order("id").Find(&documents).Error
	return documents, err
}

// SaveXiaoshuShopBatch upserts the minimal {id,name} shop rows the desktop
// uploads for a platform (for example /admin/ddShop/batchSave).
func SaveXiaoshuShopBatch(companyId int, platform, payload string) error {
	var rows []map[string]any
	if err := json.Unmarshal([]byte(payload), &rows); err != nil {
		// Not a list: keep the payload verbatim under a timestamp key.
		return SaveXiaoshuDocument(companyId, "shop:"+platform, time.Now().Format("20060102150405.000"), payload)
	}
	for _, row := range rows {
		key := ""
		if id, ok := row["id"]; ok {
			key = strings.TrimSpace(strings.Trim(fmtAny(id), "\""))
		}
		if key == "" {
			key = strings.TrimSpace(fmtAny(row["name"]))
		}
		if key == "" {
			continue
		}
		encoded, err := json.Marshal(row)
		if err != nil {
			return err
		}
		if err := SaveXiaoshuDocument(companyId, "shop:"+platform, key, string(encoded)); err != nil {
			return err
		}
	}
	return nil
}

func fmtAny(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func AddXiaoshuBlacklist(companyId int, shopAccountId, buyerId string, expiresAt int64) error {
	return DB.Create(&XiaoshuBlacklist{CompanyId: companyId, ShopAccountId: shopAccountId,
		BuyerId: buyerId, ExpiresAt: expiresAt, CreatedAt: time.Now().Unix()}).Error
}

func RemoveXiaoshuBlacklist(companyId int, shopAccountId, buyerId string) error {
	return DB.Where("company_id = ? AND shop_account_id = ? AND buyer_id = ?", companyId, shopAccountId, buyerId).
		Delete(&XiaoshuBlacklist{}).Error
}
