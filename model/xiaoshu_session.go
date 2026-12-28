package model

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// XiaoshuSession is the desktop client's compatibility session. The client
// signs every /admin request with MD5(token+timestamp+path?query) and sends the
// raw token back, so only a SHA-256 digest is stored here.
type XiaoshuSession struct {
	Id               int    `json:"id"`
	TokenHash        string `json:"-" gorm:"type:char(64);uniqueIndex"`
	RefreshHash      string `json:"-" gorm:"type:char(64);uniqueIndex"`
	UserId           int    `json:"user_id" gorm:"index"`
	CompanyId        int    `json:"company_id"`
	Phone            string `json:"phone" gorm:"type:varchar(32);index"`
	ExpiresAt        int64  `json:"expires_at"`
	RefreshExpiresAt int64  `json:"refresh_expires_at"`
	CreatedAt        int64  `json:"created_at"`
	RevokedAt        int64  `json:"revoked_at" gorm:"index"`
}

// XiaoshuCredential stores a desktop password digest. The client sends
// SHA-256(password) as the password value, so the stored Argon2 hash covers
// that digest, not the plaintext.
type XiaoshuCredential struct {
	Id           int    `json:"id"`
	UserId       int    `json:"user_id" gorm:"uniqueIndex"`
	PasswordHash string `json:"-" gorm:"type:varchar(255)"`
	UpdatedAt    int64  `json:"updated_at"`
}

const (
	XiaoshuAccessTTL  = int64(24 * 60 * 60)
	XiaoshuRefreshTTL = int64(30 * 24 * 60 * 60)
)

var (
	ErrXiaoshuSessionInvalid   = errors.New("desktop session invalid or expired")
	ErrXiaoshuCredentialAbsent = errors.New("desktop password is not configured")
	ErrXiaoshuCredentialWrong  = errors.New("incorrect phone or password")
)

func xiaoshuHashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func xiaoshuRandomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// CreateXiaoshuSession issues the access/refresh pair the desktop client stores.
func CreateXiaoshuSession(user *User, phone string) (access string, refresh string, err error) {
	if user == nil || user.Id <= 0 {
		return "", "", ErrXiaoshuSessionInvalid
	}
	access, err = xiaoshuRandomToken()
	if err != nil {
		return "", "", err
	}
	refresh, err = xiaoshuRandomToken()
	if err != nil {
		return "", "", err
	}
	now := time.Now().Unix()
	session := &XiaoshuSession{
		TokenHash:        xiaoshuHashToken(access),
		RefreshHash:      xiaoshuHashToken(refresh),
		UserId:           user.Id,
		CompanyId:        user.Id,
		Phone:            phone,
		ExpiresAt:        now + XiaoshuAccessTTL,
		RefreshExpiresAt: now + XiaoshuRefreshTTL,
		CreatedAt:        now,
	}
	if err := DB.Create(session).Error; err != nil {
		return "", "", err
	}
	return access, refresh, nil
}

// LookupXiaoshuSession resolves a raw access token to its account.
func LookupXiaoshuSession(token string) (*XiaoshuSession, error) {
	if len(token) != 64 {
		return nil, ErrXiaoshuSessionInvalid
	}
	var session XiaoshuSession
	if err := DB.Where("token_hash = ?", xiaoshuHashToken(token)).First(&session).Error; err != nil {
		return nil, ErrXiaoshuSessionInvalid
	}
	now := time.Now().Unix()
	if session.RevokedAt != 0 || session.ExpiresAt <= now {
		return nil, ErrXiaoshuSessionInvalid
	}
	return &session, nil
}

// RotateXiaoshuSession replaces the pair, keeping the account identity.
func RotateXiaoshuSession(refresh string, userId int) (access string, nextRefresh string, session *XiaoshuSession, err error) {
	if len(refresh) != 64 {
		return "", "", nil, ErrXiaoshuSessionInvalid
	}
	access, err = xiaoshuRandomToken()
	if err != nil {
		return "", "", nil, err
	}
	nextRefresh, err = xiaoshuRandomToken()
	if err != nil {
		return "", "", nil, err
	}
	now := time.Now().Unix()
	var found XiaoshuSession
	if err := DB.Where("refresh_hash = ?", xiaoshuHashToken(refresh)).First(&found).Error; err != nil {
		return "", "", nil, ErrXiaoshuSessionInvalid
	}
	if found.RevokedAt != 0 || found.RefreshExpiresAt <= now || (userId > 0 && found.UserId != userId) {
		return "", "", nil, ErrXiaoshuSessionInvalid
	}
	updates := map[string]any{
		"token_hash":         xiaoshuHashToken(access),
		"refresh_hash":       xiaoshuHashToken(nextRefresh),
		"expires_at":         now + XiaoshuAccessTTL,
		"refresh_expires_at": now + XiaoshuRefreshTTL,
	}
	if err := DB.Model(&XiaoshuSession{}).Where("id = ? AND revoked_at = 0", found.Id).Updates(updates).Error; err != nil {
		return "", "", nil, err
	}
	found.ExpiresAt = now + XiaoshuAccessTTL
	found.RefreshExpiresAt = now + XiaoshuRefreshTTL
	return access, nextRefresh, &found, nil
}

// VerifyXiaoshuFixedCode checks the workbench's reusable fixed login code and
// returns the phone account it unlocks, creating the account on first use.
func VerifyXiaoshuFixedCode(phone, code string) (*User, error) {
	var user *User
	err := WithPhoneAuthTransaction(phone, func(tx *gorm.DB) error {
		ok, err := verifyPhoneLoginGrant(tx, phone, code)
		if err != nil {
			return err
		}
		if !ok {
			return ErrPhoneCodeInvalid
		}
		found, err := findOrCreateXiaoshuPhoneUser(tx, phone)
		if err != nil {
			return err
		}
		user = found
		return nil
	})
	if err != nil {
		return nil, err
	}
	return user, nil
}

func findOrCreateXiaoshuPhoneUser(tx *gorm.DB, phone string) (*User, error) {
	digits := strings.TrimPrefix(phone, "+")
	var existing User
	err := tx.Where("phone_e164 IN ?", []string{phone, digits}).First(&existing).Error
	if err == nil {
		if existing.Status != common.UserStatusEnabled {
			return nil, ErrXiaoshuSessionInvalid
		}
		return &existing, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	username := "ys" + strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, phone)
	var byName User
	err = tx.Where("username = ?", username).First(&byName).Error
	if err == nil {
		if byName.Status != common.UserStatusEnabled {
			return nil, ErrXiaoshuSessionInvalid
		}
		if byName.PhoneE164 == nil || *byName.PhoneE164 == "" {
			if err := tx.Model(&User{}).Where("id = ?", byName.Id).Update("phone_e164", phone).Error; err != nil {
				return nil, err
			}
			byName.PhoneE164 = &phone
		}
		return &byName, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	password, err := common.GenerateRandomCharsKey(32)
	if err != nil {
		return nil, err
	}
	hashed, err := common.HashAccountPassword(password)
	if err != nil {
		return nil, err
	}
	created := User{
		Username:    username,
		Password:    hashed,
		DisplayName: username,
		Role:        common.RoleCommonUser,
		Status:      common.UserStatusEnabled,
		Group:       common.PhoneLoginDefaultGroup,
		PhoneE164:   &phone,
	}
	if err := created.InsertWithTx(tx, 0); err != nil {
		return nil, err
	}
	return &created, nil
}

// SetXiaoshuPassword stores the client-supplied SHA-256 digest under Argon2.
func SetXiaoshuPassword(userId int, passwordDigest string) error {
	if userId <= 0 || len(passwordDigest) != 64 {
		return errors.New("invalid password digest")
	}
	hash, err := common.HashAccountPassword(passwordDigest)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	var credential XiaoshuCredential
	err = DB.Where("user_id = ?", userId).First(&credential).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return DB.Create(&XiaoshuCredential{UserId: userId, PasswordHash: hash, UpdatedAt: now}).Error
	}
	if err != nil {
		return err
	}
	return DB.Model(&XiaoshuCredential{}).Where("user_id = ?", userId).
		Updates(map[string]any{"password_hash": hash, "updated_at": now}).Error
}

// CheckXiaoshuPassword verifies the SHA-256 digest sent by the desktop client.
func CheckXiaoshuPassword(userId int, passwordDigest string) error {
	if userId <= 0 || len(passwordDigest) != 64 {
		return ErrXiaoshuCredentialWrong
	}
	var credential XiaoshuCredential
	if err := DB.Where("user_id = ?", userId).First(&credential).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrXiaoshuCredentialAbsent
		}
		return err
	}
	if !common.ValidatePasswordAndHash(passwordDigest, credential.PasswordHash) {
		return ErrXiaoshuCredentialWrong
	}
	return nil
}

// FindXiaoshuUserByPhone resolves an existing phone account without creating it.
func FindXiaoshuUserByPhone(phone string) (*User, error) {
	digits := strings.TrimPrefix(phone, "+")
	var user User
	if err := DB.Where("phone_e164 IN ?", []string{phone, digits}).First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrXiaoshuCredentialWrong
		}
		return nil, err
	}
	if user.Status != common.UserStatusEnabled {
		return nil, ErrXiaoshuSessionInvalid
	}
	return &user, nil
}

// EnsureXiaoshuRelayToken returns (creating if needed) the account's fixed
// relay token used by the Xiaoshu gateway route.
func EnsureXiaoshuRelayToken(userId int) (string, error) {
	var key string
	err := DB.Transaction(func(tx *gorm.DB) error {
		created, _, err := EnsurePhoneRelayTokenWithTx(tx, userId)
		key = created
		return err
	})
	return key, err
}
