package model

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

func workbenchCodeDisplayCipher() (cipher.AEAD, error) {
	if common.CryptoSecret == "" {
		return nil, ErrWorkbenchUnavailable
	}
	mac := hmac.New(sha256.New, []byte(common.CryptoSecret))
	mac.Write([]byte("workbench-activation-display/v1"))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (license *WorkbenchLicense) ActivationCodeForDisplay() (string, error) {
	if !common.WorkbenchProductOnly() || license.CodeCiphertext == "" || license.Status == "revoked" {
		return "", nil
	}
	aead, err := workbenchCodeDisplayCipher()
	if err != nil {
		return "", err
	}
	encoded, versioned := strings.CutPrefix(license.CodeCiphertext, "v1.")
	sealed, err := base64.RawURLEncoding.DecodeString(encoded)
	if !versioned || err != nil || len(sealed) != aead.NonceSize()+36+aead.Overhead() {
		return "", ErrWorkbenchUnavailable
	}
	associated := []byte(fmt.Sprintf("%d\n%d\n%s", license.ID, license.UserID, license.CodeHash))
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], associated)
	if err != nil {
		return "", ErrWorkbenchUnavailable
	}
	code := string(plain)
	digest, err := workbenchCodeHash(code)
	if err != nil || !hmac.Equal([]byte(digest), []byte(license.CodeHash)) {
		return "", ErrWorkbenchUnavailable
	}
	return code, nil
}

// Replacement is atomic per account. The phone login, wallet and local scene
// identity remain; the new duration starts only when its owner redeems the code.
func IssueWorkbenchUserLicense(userID, days int, now int64, identity AuthSessionIdentity) (*WorkbenchLicense, string, error) {
	if !common.WorkbenchProductOnly() || userID <= 0 || days < 1 || days > 3650 {
		return nil, "", ErrWorkbenchDenied
	}
	raw, err := workbenchRandom(20)
	if err != nil {
		return nil, "", err
	}
	code := "WCS-" + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	digest, err := workbenchCodeHash(code)
	if err != nil {
		return nil, "", err
	}
	license := &WorkbenchLicense{UserID: userID, Name: fmt.Sprintf("Customer account %d", userID), CodeHash: digest, CodeHint: code[len(code)-6:], Status: "pending", DurationDays: days, Version: 1, CreatedAt: now, UpdatedAt: now}
	err = DB.Transaction(func(tx *gorm.DB) error {
		if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
			return err
		}
		var operator, owner User
		if lockForUpdate(tx).First(&operator, identity.UserID).Error != nil || operator.Role != common.RoleRootUser {
			return ErrWorkbenchDenied
		}
		if lockForUpdate(tx).First(&owner, userID).Error != nil || owner.Role != common.RoleCommonUser || owner.Status != common.UserStatusEnabled || owner.PhoneE164 == nil || *owner.PhoneE164 == "" {
			return ErrWorkbenchDenied
		}
		if err := WorkbenchPhoneAccountAllowed(tx, &owner); err != nil {
			return err
		}
		if err := tx.Model(&WorkbenchLicense{}).Where("user_id = ? AND status <> ?", userID, "revoked").Updates(map[string]any{"status": "revoked", "code_ciphertext": "", "updated_at": now, "version": gorm.Expr("version + 1")}).Error; err != nil {
			return err
		}
		if err := tx.Model(&WorkbenchSession{}).Where("user_id = ? AND revoked_at = 0", userID).Update("revoked_at", now).Error; err != nil {
			return err
		}
		if err := tx.Create(license).Error; err != nil {
			return err
		}
		aead, err := workbenchCodeDisplayCipher()
		if err != nil {
			return err
		}
		nonce := make([]byte, aead.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			return err
		}
		associated := []byte(fmt.Sprintf("%d\n%d\n%s", license.ID, license.UserID, license.CodeHash))
		license.CodeCiphertext = "v1." + base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(code), associated))
		return tx.Model(license).Update("code_ciphertext", license.CodeCiphertext).Error
	})
	if err != nil {
		return nil, "", err
	}
	return license, code, nil
}
