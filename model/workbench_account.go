package model

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

var ErrWorkbenchReplaced = errors.New("This account was signed in on another device.")

// Redemption opens an account. Retained hardware fields belong to historical
// releases; they never determine access in the account-session protocol.
func RedeemWorkbenchAccount(identity AuthSessionIdentity, code string, now int64) (*WorkbenchLicense, error) {
	digest, err := workbenchCodeHash(code)
	if err != nil || !common.WorkbenchProductOnly() {
		return nil, ErrWorkbenchDenied
	}
	var license WorkbenchLicense
	err = DB.Transaction(func(tx *gorm.DB) error {
		if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
			return ErrWorkbenchDenied
		}
		var user User
		if tx.First(&user, identity.UserID).Error != nil || user.Role != common.RoleCommonUser || user.PhoneE164 == nil || *user.PhoneE164 == "" {
			return ErrWorkbenchDenied
		}
		if err := lockForUpdate(tx).Where("code_hash = ?", digest).First(&license).Error; err != nil {
			return workbenchLookupError(err)
		}
		pending := license.Status == "pending" && license.DurationDays > 0 && license.DurationDays <= 3650 && license.BoundAt == 0
		if license.Status != "enabled" && !pending || license.ExpiresAt != 0 && license.ExpiresAt <= now || license.UserID != 0 && license.UserID != user.Id {
			return ErrWorkbenchDenied
		}
		if license.TokenID > 0 {
			var token Token
			if tx.First(&token, license.TokenID).Error != nil || token.UserId != user.Id {
				return ErrWorkbenchDenied
			}
		}
		_, tokenID, err := EnsurePhoneRelayTokenWithTx(tx, user.Id)
		if err != nil {
			return err
		}
		if license.UserID == user.Id && license.TokenID == tokenID && license.BoundAt > 0 {
			return nil
		}
		if pending {
			license.ExpiresAt = now + int64(license.DurationDays)*86400
		}
		result := tx.Model(&WorkbenchLicense{}).Where("id = ? AND version = ?", license.ID, license.Version).
			Updates(map[string]any{"user_id": user.Id, "token_id": tokenID, "bound_at": now, "updated_at": now, "version": license.Version + 1, "status": "enabled", "expires_at": license.ExpiresAt})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrWorkbenchDenied
		}
		license.UserID, license.TokenID, license.BoundAt, license.UpdatedAt = user.Id, tokenID, now, now
		license.Status = "enabled"
		license.Version++
		return nil
	})
	return &license, err
}

func activeWorkbenchAccountLicense(tx *gorm.DB, userID int, now int64) (*WorkbenchLicense, error) {
	var licenses []WorkbenchLicense
	if err := tx.Where("user_id = ? AND status = ? AND (expires_at = 0 OR expires_at > ?)", userID, "enabled", now).Find(&licenses).Error; err != nil {
		return nil, ErrWorkbenchUnavailable
	}
	var best *WorkbenchLicense
	for i := range licenses {
		row := &licenses[i]
		if best == nil || row.ExpiresAt == 0 || best.ExpiresAt != 0 && row.ExpiresAt > best.ExpiresAt {
			best = row
		}
	}
	if best == nil {
		return nil, ErrWorkbenchDenied
	}
	return best, nil
}

type WorkbenchAccountSessionProof struct {
	PublicKey string `json:"public_key"`
	Timestamp int64  `json:"timestamp"`
	Nonce     string `json:"nonce"`
	Signature string `json:"signature"`
}

func (proof WorkbenchAccountSessionProof) Payload(identity AuthSessionIdentity) string {
	return fmt.Sprintf("wcs-account-session-v1\n%d\n%s\n%s\n%d\n%s", identity.UserID, identity.SessionID, proof.PublicKey, proof.Timestamp, proof.Nonce)
}

// This is automatic transport authentication after account login, with no
// hardware inspection or separate user-facing device authorization.
func OpenWorkbenchAccountSession(identity AuthSessionIdentity, proof WorkbenchAccountSessionProof, now int64) (*WorkbenchLicense, *WorkbenchSession, string, error) {
	key, err := base64.StdEncoding.DecodeString(proof.PublicKey)
	sig, decodeErr := base64.StdEncoding.DecodeString(proof.Signature)
	if !common.WorkbenchProductOnly() || err != nil || decodeErr != nil || len(key) != ed25519.PublicKeySize || len(sig) != ed25519.SignatureSize ||
		proof.Timestamp < now-30 || proof.Timestamp > now+30 || !workbenchNonce.MatchString(proof.Nonce) || !ed25519.Verify(key, []byte(proof.Payload(identity)), sig) {
		return nil, nil, "", ErrWorkbenchDenied
	}
	random, err := workbenchRandom(32)
	if err != nil {
		return nil, nil, "", err
	}
	token := "wca_" + base64.RawURLEncoding.EncodeToString(random)
	var license *WorkbenchLicense
	var session WorkbenchSession
	err = DB.Transaction(func(tx *gorm.DB) error {
		if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
			return ErrWorkbenchDenied
		}
		var user User
		var parent UserSession
		if tx.First(&user, identity.UserID).Error != nil || user.Role != common.RoleCommonUser || user.PhoneE164 == nil || *user.PhoneE164 == "" ||
			tx.Where("sid = ?", identity.SessionID).First(&parent).Error != nil {
			return ErrWorkbenchDenied
		}
		var previous WorkbenchSession
		lookup := tx.Where(&WorkbenchSession{UserID: user.Id, ParentSID: parent.SID}).Where("public_key <> ?", "").First(&previous).Error
		if lookup == nil && previous.PublicKey != proof.PublicKey {
			return ErrWorkbenchDenied
		}
		if lookup != nil && !errors.Is(lookup, gorm.ErrRecordNotFound) {
			return ErrWorkbenchUnavailable
		}
		var err error
		license, err = activeWorkbenchAccountLicense(tx, user.Id, now)
		if err != nil {
			return err
		}
		nonce := WorkbenchNonce{ID: WorkbenchDigest("account-session\n" + parent.SID + "\n" + proof.Nonce), ExpiresAt: now + 120}
		var used int64
		if tx.Model(&WorkbenchNonce{}).Where("id = ?", nonce.ID).Count(&used).Error != nil || used != 0 {
			return ErrWorkbenchDenied
		}
		if err := tx.Create(&nonce).Error; err != nil {
			return ErrWorkbenchDenied
		}
		if err := tx.Model(&WorkbenchSession{}).Where(&WorkbenchSession{UserID: user.Id, ParentSID: parent.SID}).Where("revoked_at = 0").Update("revoked_at", now).Error; err != nil {
			return err
		}
		expires := min(parent.ExpiresAt, now+30*24*3600)
		if license.ExpiresAt != 0 {
			expires = min(expires, license.ExpiresAt)
		}
		session = WorkbenchSession{ID: WorkbenchDigest(token), UserID: user.Id, ParentSID: parent.SID, UserAuthVersion: user.AuthVersion,
			LicenseID: license.ID, Version: license.Version, PublicKey: proof.PublicKey, DeviceHash: WorkbenchDigest(proof.PublicKey), ExpiresAt: expires}
		return tx.Create(&session).Error
	})
	return license, &session, token, err
}

func AuthenticateWorkbenchAccount(proof WorkbenchRequestProof, now int64) (*WorkbenchLicense, *Token, *WorkbenchSession, error) {
	if !common.WorkbenchProductOnly() || len(proof.Token) != 47 || proof.Token[:4] != "wca_" || proof.Timestamp < now-30 || proof.Timestamp > now+30 ||
		!workbenchNonce.MatchString(proof.Nonce) || !workbenchHex.MatchString(proof.HardwareHash) || !workbenchHex.MatchString(proof.BodyHash) {
		return nil, nil, nil, ErrWorkbenchDenied
	}
	sig, err := base64.StdEncoding.DecodeString(proof.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, nil, nil, ErrWorkbenchDenied
	}
	var session WorkbenchSession
	if DB.Where("id = ?", WorkbenchDigest(proof.Token)).First(&session).Error != nil {
		return nil, nil, nil, ErrWorkbenchDenied
	}
	key, err := base64.StdEncoding.DecodeString(session.PublicKey)
	if err != nil || len(key) != ed25519.PublicKeySize || session.DeviceHash != proof.HardwareHash || !ed25519.Verify(key, []byte(proof.Payload()), sig) {
		return nil, nil, nil, ErrWorkbenchDenied
	}
	var license WorkbenchLicense
	var token Token
	err = DB.Transaction(func(tx *gorm.DB) error {
		var user User
		if lockForUpdate(tx).First(&user, session.UserID).Error != nil || user.Status != common.UserStatusEnabled || user.Role != common.RoleCommonUser ||
			user.PhoneE164 == nil || *user.PhoneE164 == "" {
			return ErrWorkbenchDenied
		}
		if user.AuthVersion != session.UserAuthVersion {
			return ErrUserSessionInactive
		}
		var parent UserSession
		if tx.Where("sid = ? AND user_id = ?", session.ParentSID, user.Id).First(&parent).Error != nil {
			return ErrWorkbenchDenied
		}
		if parent.RevokedReason == "workbench_new_login" {
			return ErrWorkbenchReplaced
		}
		if err := WorkbenchPhoneAccountAllowed(tx, &user); err != nil {
			return err
		}
		if parent.Status != UserSessionStatusActive || parent.RevokedAt != 0 || parent.ExpiresAt <= now || parent.UserAuthVersion != user.AuthVersion ||
			tx.Where("id = ? AND revoked_at = 0 AND expires_at > ?", session.ID, now).First(&session).Error != nil {
			return ErrUserSessionInactive
		}
		if tx.First(&license, session.LicenseID).Error != nil || license.UserID != user.Id || license.Status != "enabled" || license.Version != session.Version || license.ExpiresAt != 0 && license.ExpiresAt <= now {
			return ErrWorkbenchDenied
		}
		if tx.Where("id = ? AND user_id = ? AND status = ?", license.TokenID, user.Id, common.TokenStatusEnabled).First(&token).Error != nil || token.ExpiredTime != -1 && token.ExpiredTime <= now {
			return ErrWorkbenchDenied
		}
		nonce := WorkbenchNonce{ID: WorkbenchDigest(session.ID + "\n" + proof.Nonce), ExpiresAt: now + 120}
		var used int64
		if tx.Model(&WorkbenchNonce{}).Where("id = ?", nonce.ID).Count(&used).Error != nil || used != 0 {
			return ErrWorkbenchDenied
		}
		if err := tx.Create(&nonce).Error; err != nil {
			return ErrWorkbenchDenied
		}
		return nil
	})
	return &license, &token, &session, err
}
