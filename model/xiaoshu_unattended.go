package model

import (
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// WithXiaoshuDocuments serializes changes to an account's document aggregates.
// The owner row exists before the first config or claim, including on MySQL.
func WithXiaoshuDocuments(company int, fn func(*gorm.DB) error) error {
	return DB.Session(&gorm.Session{Logger: logger.Default.LogMode(logger.Silent)}).Transaction(func(tx *gorm.DB) error {
		var owner User
		if err := lockForUpdate(tx).Select("id").First(&owner, company).Error; err != nil {
			return err
		}
		return fn(tx)
	})
}
