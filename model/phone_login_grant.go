package model

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// PhoneLoginGrant is an operator-approved, exact-number alternative to SMS.
// Verification uses a purpose-bound bcrypt digest. Product fixed codes also
// have an authenticated encrypted copy for the root dashboard's visible list.
// Issuing a replacement invalidates the previous code and product sessions.
type PhoneLoginGrant struct {
	PhoneE164      string `json:"phone_e164" gorm:"primaryKey;type:varchar(32)"`
	GrantID        string `json:"-" gorm:"type:varchar(64);not null"`
	CodeHash       string `json:"-" gorm:"type:varchar(128);not null"`
	CodeCiphertext string `json:"-" gorm:"type:varchar(256)"`
	IssuedBy       int    `json:"issued_by"`
	IssuedAt       int64  `json:"issued_at"`
	ExpiresAt      int64  `json:"expires_at"`
	UsedAt         int64  `json:"used_at"`
	RevokedAt      int64  `json:"revoked_at"`
	Attempts       int    `json:"attempts"`
	CodeKind       string `json:"code_kind" gorm:"type:varchar(32)"`
	LockedUntil    int64  `json:"locked_until"`
}

const PhoneLoginGrantTTL = 10 * time.Minute
const PhoneLoginFixedCodeKind = "fixed"
const PhoneLoginFixedCodeLength = 16
const PhoneLoginFixedCodeLock = 15 * time.Minute

// Public dummy bcrypt digest; never an account credential. Rejected or unknown
// numbers still perform the same work instead of exposing grant existence.
const phoneGrantDummyHash = "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"

var ErrPhoneGrantNotAllowed = errors.New("manual phone login is restricted to ordinary international accounts")

func IssuePhoneLoginGrant(phone string, identity AuthSessionIdentity) (*PhoneLoginGrant, string, error) {
	return issuePhoneLoginGrant(phone, identity, false)
}

func IssueFixedPhoneLoginGrant(phone string, identity AuthSessionIdentity) (*PhoneLoginGrant, string, error) {
	return issuePhoneLoginGrant(phone, identity, true)
}

func issuePhoneLoginGrant(phone string, identity AuthSessionIdentity, fixed bool) (*PhoneLoginGrant, string, error) {
	if !common.IsManualLoginPhone(phone) || common.WorkbenchProductOnly() && !fixed {
		return nil, "", ErrPhoneGrantNotAllowed
	}
	length := 6
	if fixed {
		length = PhoneLoginFixedCodeLength
	}
	code, err := common.GenerateNumericVerificationCode(length)
	if err != nil {
		return nil, "", err
	}
	id, err := common.GenerateRandomCharsKey(32)
	if err != nil {
		return nil, "", err
	}
	digest, err := common.Password2Hash(phoneAuthHash("manual-code", phone+":"+id+":"+code))
	if err != nil {
		return nil, "", err
	}
	now := time.Now()
	grant := PhoneLoginGrant{PhoneE164: phone, GrantID: id, CodeHash: digest, IssuedBy: identity.UserID, IssuedAt: now.Unix(), ExpiresAt: now.Add(PhoneLoginGrantTTL).Unix()}
	if fixed {
		grant.CodeKind = PhoneLoginFixedCodeKind
		grant.ExpiresAt = 0
		if common.WorkbenchProductOnly() {
			if err := grant.SealFixedCode(code); err != nil {
				return nil, "", err
			}
		}
	}
	var versions map[int]int64
	err = WithPhoneAuthTransaction(phone, func(tx *gorm.DB) error {
		if err := validatePhoneGrantOperator(tx, identity); err != nil {
			return err
		}
		if err := manualPhoneAccountAllowed(tx, phone); err != nil {
			return err
		}

		var err error
		versions, err = revokeWorkbenchPhoneSessions(tx, phone)
		if err != nil {
			return err
		}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "phone_e164"}}, UpdateAll: true}).Create(&grant).Error
	})
	if err != nil {
		return nil, "", err
	}
	for userID, version := range versions {
		if err := publishCommittedUserAuthVersion(userID, version); err != nil {
			return nil, "", err
		}
		if err := invalidateUserCache(userID); err != nil {
			return nil, "", err
		}
	}
	return &grant, code, nil
}

func RevokePhoneLoginGrant(phone string, identity AuthSessionIdentity) error {
	var versions map[int]int64
	err := WithPhoneAuthTransaction(phone, func(tx *gorm.DB) error {
		if err := validatePhoneGrantOperator(tx, identity); err != nil {
			return err
		}
		var err error
		versions, err = revokeWorkbenchPhoneSessions(tx, phone)
		if err != nil {
			return err
		}
		return tx.Model(&PhoneLoginGrant{}).Where("phone_e164 = ?", phone).Updates(map[string]any{"revoked_at": time.Now().Unix(), "code_hash": "", "code_ciphertext": ""}).Error
	})
	if err != nil {
		return err
	}
	for userID, version := range versions {
		if err := publishCommittedUserAuthVersion(userID, version); err != nil {
			return err
		}
		if err := invalidateUserCache(userID); err != nil {
			return err
		}
	}
	return nil
}

func phoneGrantDisplayCipher() (cipher.AEAD, error) {
	if common.CryptoSecret == "" {
		return nil, errors.New("fixed code display key unavailable")
	}
	mac := hmac.New(sha256.New, []byte(common.CryptoSecret))
	mac.Write([]byte("phone-grant-display/v1"))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// SealFixedCode can also retain a known legacy code without replacing it.
// The supplied value must match the existing verifier before it is encrypted.
func (grant *PhoneLoginGrant) SealFixedCode(code string) error {
	if !common.WorkbenchProductOnly() || grant.CodeKind != PhoneLoginFixedCodeKind || grant.RevokedAt != 0 ||
		len(code) != PhoneLoginFixedCodeLength || strings.Trim(code, "0123456789") != "" ||
		!common.ValidatePasswordAndHash(phoneAuthHash("manual-code", grant.PhoneE164+":"+grant.GrantID+":"+code), grant.CodeHash) {
		return ErrPhoneCodeInvalid
	}
	aead, err := phoneGrantDisplayCipher()
	if err != nil {
		return err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	associated := []byte(grant.PhoneE164 + "\x00" + grant.GrantID + "\x00" + grant.CodeHash)
	grant.CodeCiphertext = "v1." + base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(code), associated))
	return nil
}

// FixedCodeForDisplay is only for authenticated root dashboard responses.
// Generic model JSON excludes both the verifier and encrypted display copy.
func (grant *PhoneLoginGrant) FixedCodeForDisplay() (string, error) {
	if !common.WorkbenchProductOnly() || grant.CodeKind != PhoneLoginFixedCodeKind || grant.RevokedAt != 0 || grant.CodeCiphertext == "" {
		return "", nil
	}
	aead, err := phoneGrantDisplayCipher()
	if err != nil {
		return "", err
	}
	encoded, versioned := strings.CutPrefix(grant.CodeCiphertext, "v1.")
	sealed, err := base64.RawURLEncoding.DecodeString(encoded)
	if !versioned || err != nil || len(sealed) != aead.NonceSize()+PhoneLoginFixedCodeLength+aead.Overhead() {
		return "", errors.New("fixed code display unavailable")
	}
	associated := []byte(grant.PhoneE164 + "\x00" + grant.GrantID + "\x00" + grant.CodeHash)
	plaintext, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], associated)
	if err != nil || len(plaintext) != PhoneLoginFixedCodeLength || strings.Trim(string(plaintext), "0123456789") != "" {
		return "", errors.New("fixed code display unavailable")
	}
	return string(plaintext), nil
}

// verifyPhoneLoginGrant runs under the same per-phone database guard as the
// challenge and session transaction. Fixed credentials are reusable; each
// challenge and exchange receipt remains separately one-use and time-limited.
func verifyPhoneLoginGrant(tx *gorm.DB, phone, code string) (bool, error) {
	var grant PhoneLoginGrant
	err := tx.Where("phone_e164 = ?", phone).First(&grant).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ValidatePasswordAndHash(phoneAuthHash("manual-code", phone+":"+code), phoneGrantDummyHash)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now := time.Now().Unix()
	fixed := grant.CodeKind == PhoneLoginFixedCodeKind
	if grant.RevokedAt != 0 || (!fixed && (grant.UsedAt != 0 || grant.ExpiresAt <= now || grant.Attempts >= phoneCodeAttemptLimit)) || (fixed && grant.LockedUntil > now) {
		common.ValidatePasswordAndHash(phoneAuthHash("manual-code", phone+":"+code), phoneGrantDummyHash)
		return false, nil
	}
	valid := common.ValidatePasswordAndHash(phoneAuthHash("manual-code", phone+":"+grant.GrantID+":"+code), grant.CodeHash)
	if fixed && grant.LockedUntil != 0 {
		// An elapsed lock permits another bounded attempt window without
		// involving the operator or generating a different fixed code.
		grant.Attempts = 0
		grant.LockedUntil = 0
	}
	updates := map[string]any{"attempts": grant.Attempts + 1}
	if fixed {
		updates["locked_until"] = grant.LockedUntil
	}
	if !valid {
		if fixed && grant.Attempts+1 >= phoneCodeAttemptLimit {
			updates["locked_until"] = time.Now().Add(PhoneLoginFixedCodeLock).Unix()
		}
		return false, tx.Model(&grant).Updates(updates).Error
	}
	if err := manualPhoneAccountAllowed(tx, phone); err != nil {
		if errors.Is(err, ErrPhoneGrantNotAllowed) {
			return false, nil
		}
		return false, err
	}

	updates["used_at"] = time.Now().Unix()
	if fixed {
		updates["attempts"] = 0
	}
	return true, tx.Model(&grant).Updates(updates).Error
}

// Applies to every product authentication path, including a bound password.
// Temporary attempt locks restrict fresh code guesses, not an existing login.
func WorkbenchPhoneAccountAllowed(tx *gorm.DB, user *User) error {
	if !common.WorkbenchProductOnly() || user.Role != common.RoleCommonUser {
		return nil
	}
	if user.PhoneE164 == nil || *user.PhoneE164 == "" {
		return ErrUserSessionInactive
	}
	if !common.WorkbenchPhoneWhitelist() {
		return nil
	}
	var grant PhoneLoginGrant
	err := lockForUpdate(tx).Where("phone_e164 = ? AND code_kind = ? AND revoked_at = 0 AND code_hash <> ?", *user.PhoneE164, PhoneLoginFixedCodeKind, "").Take(&grant).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrUserSessionInactive
	}
	return err
}

func revokeWorkbenchPhoneSessions(tx *gorm.DB, phone string) (map[int]int64, error) {
	if !common.WorkbenchProductOnly() {
		return nil, nil
	}
	var users []User
	if err := lockForUpdate(tx).Where("phone_e164 IN ? AND role = ?", []string{phone, strings.TrimPrefix(phone, "+")}, common.RoleCommonUser).Order("id").Find(&users).Error; err != nil {
		return nil, err
	}
	versions := make(map[int]int64)
	for _, user := range users {
		version, err := IncrementUserAuthVersionWithTx(tx, user.Id)
		if err != nil {
			return nil, err
		}
		versions[user.Id] = version
		now := time.Now().Unix()
		if err := tx.Model(&UserSession{}).Where("user_id = ? AND status = ?", user.Id, UserSessionStatusActive).
			Updates(map[string]any{"status": UserSessionStatusRevoked, "revoked_at": now, "revoked_reason": "workbench_phone_whitelist_changed",
				"version": gorm.Expr("version + 1"), "previous_refresh_hash": "", "previous_valid_until": 0}).Error; err != nil {
			return nil, err
		}
		if err := tx.Model(&WorkbenchSession{}).Where("user_id = ? AND revoked_at = 0", user.Id).Update("revoked_at", now).Error; err != nil {
			return nil, err
		}
	}
	return versions, nil
}

func validatePhoneGrantOperator(tx *gorm.DB, identity AuthSessionIdentity) error {
	if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
		return err
	}
	var user User
	if err := lockForUpdate(tx).First(&user, identity.UserID).Error; err != nil {
		return err
	}
	if user.Role != common.RoleRootUser {
		return ErrPhoneGrantNotAllowed
	}
	return nil
}

// Match the existing phone-login adoption order, including historical bare
// numbers and unbound shadow usernames; hold the account lock through login.
func manualPhoneAccountAllowed(tx *gorm.DB, phone string) error {
	digits := strings.TrimPrefix(phone, "+")
	var user User
	err := lockForUpdate(tx).Where("phone_e164 IN ?", []string{phone, digits}).First(&user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = lockForUpdate(tx).Where("username = ?", "ys"+digits).First(&user).Error
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if user.Role != common.RoleCommonUser {
		return ErrPhoneGrantNotAllowed
	}
	return nil
}
