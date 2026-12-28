package model

import (
	"errors"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Module IDs are product capabilities, independent of relay models and wallets.
var WorkbenchModules = []string{"wechat", "wecom", "douyin", "taobao", "shipinhao", "kuaishou", "xiaohongshu", "pinduoduo", "jingdong", "ali1688", "boss"}

var ErrWorkbenchModuleDenied = errors.New("customer service module is not granted")
var ErrWorkbenchModuleConflict = errors.New("customer service module permissions changed")

type WorkbenchModuleAccess struct {
	UserID    int    `gorm:"primaryKey;autoIncrement:false" json:"user_id"`
	Modules   string `gorm:"type:text;not null" json:"-"`
	Revision  int64  `json:"revision"`
	UpdatedAt int64  `json:"updated_at"`
}

type WorkbenchModuleGrant struct {
	UserID   int      `json:"user_id"`
	Modules  []string `json:"modules"`
	Revision int64    `json:"revision"`
}

func WorkbenchModuleValid(module string) bool { return slices.Contains(WorkbenchModules, module) }

func WorkbenchModuleForPlatform(code string) string {
	return map[string]string{"dd": "douyin", "pigeon": "douyin", "qn": "taobao", "wx": "shipinhao", "ks": "kuaishou", "xhs": "xiaohongshu", "pdd": "pinduoduo", "jd": "jingdong", "ali1688": "ali1688", "wechat": "wechat", "wecom": "wecom", "boss": "boss"}[code]
}

func WorkbenchModuleGrants(db *gorm.DB, userID int) (WorkbenchModuleGrant, error) {
	result := WorkbenchModuleGrant{UserID: userID, Modules: []string{}}
	var row WorkbenchModuleAccess
	err := db.First(&row, "user_id = ?", userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if err := common.UnmarshalJsonStr(row.Modules, &result.Modules); err != nil {
		return result, err
	}
	result.Revision = row.Revision
	return result, nil
}

func RequireWorkbenchModule(db *gorm.DB, userID int, module string) error {
	if !common.WorkbenchProductOnly() {
		return nil
	}
	if userID <= 0 || !WorkbenchModuleValid(module) {
		return ErrWorkbenchModuleDenied
	}
	grant, err := WorkbenchModuleGrants(db, userID)
	if err != nil {
		return err
	}
	if !slices.Contains(grant.Modules, module) {
		return ErrWorkbenchModuleDenied
	}
	return nil
}

func SetWorkbenchModules(identity AuthSessionIdentity, userID int, modules []string, revision int64) (WorkbenchModuleGrant, error) {
	result := WorkbenchModuleGrant{}
	if !common.WorkbenchProductOnly() || userID <= 0 || revision < 0 || len(modules) > len(WorkbenchModules) {
		return result, ErrWorkbenchModuleDenied
	}
	next := slices.Clone(modules)
	if next == nil {
		next = []string{}
	}
	slices.Sort(next)
	for i, module := range next {
		if !WorkbenchModuleValid(module) || i > 0 && next[i-1] == module {
			return result, ErrWorkbenchModuleDenied
		}
	}
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
			return err
		}
		var operator, user User
		if lockForUpdate(tx).First(&operator, identity.UserID).Error != nil || operator.Role != common.RoleRootUser {
			return ErrWorkbenchModuleDenied
		}
		if lockForUpdate(tx).First(&user, userID).Error != nil || user.Role != common.RoleCommonUser || user.PhoneE164 == nil {
			return ErrWorkbenchModuleDenied
		}
		current, err := WorkbenchModuleGrants(tx, userID)
		if err != nil {
			return err
		}
		if current.Revision != revision {
			return ErrWorkbenchModuleConflict
		}
		data, err := common.Marshal(next)
		if err != nil {
			return err
		}
		row := WorkbenchModuleAccess{UserID: userID, Modules: string(data), Revision: revision + 1, UpdatedAt: time.Now().Unix()}
		if revision == 0 {
			err = tx.Create(&row).Error
		} else {
			update := tx.Model(&WorkbenchModuleAccess{}).Where("user_id = ? AND revision = ?", userID, revision).Updates(map[string]any{"modules": row.Modules, "revision": row.Revision, "updated_at": row.UpdatedAt})
			err = update.Error
			if err == nil && update.RowsAffected != 1 {
				return ErrWorkbenchModuleConflict
			}
		}
		result = WorkbenchModuleGrant{UserID: userID, Modules: next, Revision: row.Revision}
		return err
	})
	return result, err
}

// One migration snapshot preserves already activated accounts. New accounts
// and newly introduced modules receive no implicit grants. User zero is the
// migration marker, committed atomically with the legacy grants.
func MigrateWorkbenchModules(db *gorm.DB) error {
	if !common.WorkbenchProductOnly() {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var marker WorkbenchModuleAccess
		err := tx.First(&marker, "user_id = ?", 0).Error
		if err == nil {
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		var licenses []WorkbenchLicense
		if err := tx.Where("user_id > ? AND status = ? AND bound_at > ?", 0, "enabled", 0).Find(&licenses).Error; err != nil {
			return err
		}
		// This frozen snapshot predates BOSS recruitment. Extending the module
		// catalog must never grant a new platform during an older upgrade.
		data, err := common.Marshal([]string{"wechat", "wecom", "douyin", "taobao", "shipinhao", "kuaishou", "xiaohongshu", "pinduoduo", "jingdong", "ali1688"})
		if err != nil {
			return err
		}
		for _, license := range licenses {
			row := WorkbenchModuleAccess{UserID: license.UserID, Modules: string(data), Revision: 1, UpdatedAt: time.Now().Unix()}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
				return err
			}
		}
		return tx.Create(&WorkbenchModuleAccess{UserID: 0, Modules: "[]", Revision: 1, UpdatedAt: time.Now().Unix()}).Error
	})
}
