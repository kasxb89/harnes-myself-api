package model

import (
	"encoding/hex"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// No messaging IDs or customer conversations are uploaded. The desktop sends
// an account-scoped digest of the locally verified public messaging identity.
type WorkbenchContext struct {
	ID         int    `json:"id"`
	UserID     int    `json:"user_id" gorm:"uniqueIndex:workbench_context_owner,priority:1"`
	WechatHash string `json:"wechat_hash" gorm:"type:char(64);uniqueIndex:workbench_context_owner,priority:2"`
	Platform   string `json:"platform" gorm:"type:varchar(16)"`
	Alias      string `json:"alias" gorm:"type:varchar(120)"`
	LicenseID  int    `json:"license_id"`
	UpdatedAt  int64  `json:"updated_at"`
}

type WorkbenchPackage struct {
	ID          int      `json:"id"`
	ContextID   int      `json:"context_id" gorm:"index"`
	SeriesID    string   `json:"series_id" gorm:"type:char(32);uniqueIndex:workbench_package_version,priority:1"`
	Revision    int      `json:"revision" gorm:"uniqueIndex:workbench_package_version,priority:2"`
	Name        string   `json:"name" gorm:"type:varchar(120)"`
	ContentHash string   `json:"content_hash" gorm:"type:char(64)"`
	Payload     LongText `json:"-"`
	PublishedAt int64    `json:"published_at"`
}

type WorkbenchDocument struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	SHA256 string `json:"sha256"`
}
type WorkbenchPackageContent struct {
	Name      string              `json:"name"`
	Prompt    string              `json:"prompt"`
	Documents []WorkbenchDocument `json:"documents"`
}

func (content *WorkbenchPackageContent) Encode() ([]byte, error) {
	content.Name = strings.TrimSpace(content.Name)
	if !utf8.ValidString(content.Name) || len([]rune(content.Name)) < 1 || len([]rune(content.Name)) > 40 ||
		!utf8.ValidString(content.Prompt) || len([]rune(strings.TrimSpace(content.Prompt))) < 1 || len([]rune(content.Prompt)) > 30000 || len(content.Documents) > 20 {
		return nil, ErrWorkbenchDenied
	}
	names := map[string]bool{}
	for i := range content.Documents {
		doc := &content.Documents[i]
		doc.Name = strings.TrimSpace(doc.Name)
		doc.Text = strings.ReplaceAll(strings.ReplaceAll(doc.Text, "\r\n", "\n"), "\r", "\n")
		name := strings.ToLower(doc.Name)
		if !utf8.ValidString(doc.Text) || strings.TrimSpace(doc.Text) == "" || len([]rune(doc.Text)) > 200000 || strings.ContainsRune(doc.Text, 0) || len([]rune(doc.Name)) < 1 || len([]rune(doc.Name)) > 120 || strings.ContainsAny(doc.Name, "/\\\r\n\x00") || names[name] || (!strings.HasSuffix(name, ".md") && !strings.HasSuffix(name, ".txt")) {
			return nil, ErrWorkbenchDenied
		}
		names[name] = true
		doc.SHA256 = WorkbenchDigest(doc.Text)
	}
	data, err := common.Marshal(content)
	if err != nil || len(data) > 2_000_000 {
		return nil, ErrWorkbenchDenied
	}
	return data, nil
}

func RegisterWorkbenchContext(license *WorkbenchLicense, hash, platform, alias string, now int64) (*WorkbenchContext, error) {
	alias = strings.TrimSpace(alias)
	if license == nil || license.UserID <= 0 || !workbenchHex.MatchString(hash) || (platform != "wechat" && platform != "wecom") || len([]rune(alias)) < 1 || len([]rune(alias)) > 40 || strings.ContainsAny(alias, "\r\n\x00") {
		return nil, ErrWorkbenchDenied
	}
	var context WorkbenchContext
	err := DB.Transaction(func(tx *gorm.DB) error {
		var current WorkbenchLicense
		if err := lockForUpdate(tx).First(&current, license.ID).Error; err != nil {
			return err
		}
		if current.Status != "enabled" || current.Version != license.Version || current.UserID != license.UserID {
			return ErrWorkbenchDenied
		}
		err := tx.Where("user_id = ? AND wechat_hash = ?", license.UserID, hash).First(&context).Error
		if err == nil {
			if context.Platform != platform {
				return ErrWorkbenchDenied
			}
			context.Alias, context.LicenseID, context.UpdatedAt = alias, license.ID, now
			return tx.Save(&context).Error
		}
		if err != gorm.ErrRecordNotFound {
			return err
		}
		context = WorkbenchContext{UserID: license.UserID, WechatHash: hash, Platform: platform, Alias: alias, LicenseID: license.ID, UpdatedAt: now}
		return tx.Create(&context).Error
	})
	return &context, err
}

func PublishWorkbenchPackage(contextID int, series string, expected int, content WorkbenchPackageContent, identity AuthSessionIdentity, now int64) (*WorkbenchPackage, error) {
	data, err := content.Encode()
	if err != nil {
		return nil, err
	}
	if contextID <= 0 || expected < 0 || expected > 1000000 || series != "" && (len(series) != 32 || !workbenchHex.MatchString(series+series)) {
		return nil, ErrWorkbenchDenied
	}
	newSeries := series == ""
	if newSeries {
		if expected != 0 {
			return nil, ErrWorkbenchDenied
		}
		random, err := workbenchRandom(16)
		if err != nil {
			return nil, err
		}
		series = hex.EncodeToString(random)
	}
	version := WorkbenchPackage{ContextID: contextID, SeriesID: series, Revision: expected + 1, Name: content.Name, ContentHash: WorkbenchDigest(string(data)), Payload: LongText(data), PublishedAt: now}
	err = DB.Transaction(func(tx *gorm.DB) error {
		if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
			return err
		}
		var root User
		if tx.First(&root, identity.UserID).Error != nil || root.Role != common.RoleRootUser {
			return ErrWorkbenchDenied
		}
		var context WorkbenchContext
		if lockForUpdate(tx).First(&context, contextID).Error != nil {
			return ErrWorkbenchDenied
		}
		if !newSeries {
			var prior WorkbenchPackage
			if tx.Where("series_id = ?", series).Order("revision DESC").First(&prior).Error != nil || prior.ContextID != contextID || prior.Revision != expected {
				return ErrWorkbenchDenied
			}
		}
		return tx.Create(&version).Error
	})
	return &version, err
}

func CurrentWorkbenchPackages(contextID int) ([]WorkbenchPackage, error) {
	var rows []WorkbenchPackage
	err := DB.Where("id IN (?)", DB.Model(&WorkbenchPackage{}).Select("MAX(id)").Where("context_id = ?", contextID).Group("series_id")).Order("id DESC").Limit(100).Find(&rows).Error
	return rows, err
}
