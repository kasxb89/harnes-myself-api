package model

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// Workbench licenses grant only this product's signed API, never a dashboard
// login or the attached relay credential. Existing account billing is unchanged.
type WorkbenchLicense struct {
	ID             int    `json:"id"`
	Name           string `json:"name" gorm:"type:varchar(120)"`
	CodeHash       string `json:"-" gorm:"type:char(64);uniqueIndex"`
	CodeHint       string `json:"code_hint" gorm:"type:varchar(12)"`
	CodeCiphertext string `json:"-" gorm:"type:varchar(256)"`
	DurationDays   int    `json:"duration_days"`
	TokenID        int    `json:"token_id" gorm:"index"`
	UserID         int    `json:"user_id" gorm:"index;not null;default:0"`
	Status         string `json:"status" gorm:"type:varchar(16);index"`
	PublicKey      string `json:"-" gorm:"type:varchar(64)"`
	HardwareHash   string `json:"hardware_hash" gorm:"type:char(64)"`
	Version        int64  `json:"version"`
	BoundAt        int64  `json:"bound_at"`
	ExpiresAt      int64  `json:"expires_at"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

type WorkbenchChallenge struct {
	UserID       int
	ID           string `gorm:"type:char(64);primaryKey"`
	PublicKey    string `gorm:"type:varchar(64)"`
	HardwareHash string `gorm:"type:char(64)"`
	ExpiresAt    int64  `gorm:"index"`
	ConsumedAt   int64
}

type WorkbenchSession struct {
	PublicKey       string `json:"-" gorm:"type:varchar(64)"`
	DeviceHash      string `json:"-" gorm:"type:char(64)"`
	UserID          int    `json:"-"`
	ParentSID       string `json:"-" gorm:"type:varchar(64)"`
	UserAuthVersion int64  `json:"-"`
	ID              string `json:"-" gorm:"type:char(64);primaryKey"`
	LicenseID       int    `json:"-" gorm:"index"`
	Version         int64  `json:"-"`
	ExpiresAt       int64  `json:"-"`
	RevokedAt       int64  `json:"-"`
}

type WorkbenchNonce struct {
	ID        string `gorm:"type:char(64);primaryKey"`
	ExpiresAt int64  `gorm:"index"`
}

type WorkbenchHardware struct {
	Version   string `json:"version"`
	System    string `json:"system"`
	Board     string `json:"board"`
	Disk      string `json:"disk"`
	Processor string `json:"processor"`
	Memory    string `json:"memory"`
	Graphics  string `json:"graphics"`
	Machine   string `json:"machine"`
}

var (
	ErrWorkbenchDenied      = errors.New("Activation or device verification failed.")
	ErrWorkbenchUnavailable = errors.New("Product activation is temporarily unavailable.")
	workbenchHex            = regexp.MustCompile("^[a-f0-9]{64}$")
	workbenchCode           = regexp.MustCompile("^WCS[A-Z2-7]{32}$")
	workbenchNonce          = regexp.MustCompile("^[A-Za-z0-9_-]{22,64}$")
)

func (hardware WorkbenchHardware) Fingerprint() (string, error) {
	if hardware.Version != "wcs-hardware-v1" {
		return "", ErrWorkbenchDenied
	}
	values := []string{hardware.System, hardware.Board, hardware.Disk, hardware.Processor, hardware.Memory, hardware.Graphics, hardware.Machine}
	for _, value := range values {
		if !workbenchHex.MatchString(value) {
			return "", ErrWorkbenchDenied
		}
	}
	return WorkbenchDigest("wcs-hardware-v1\n" + strings.Join(values, "\n")), nil
}

func WorkbenchDigest(value string) string {
	hash := sha256.Sum256([]byte(value))
	return hex.EncodeToString(hash[:])
}

func workbenchLookupError(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrWorkbenchDenied
	}
	return ErrWorkbenchUnavailable
}

func workbenchRandom(size int) ([]byte, error) {
	value := make([]byte, size)
	if _, err := rand.Read(value); err != nil {
		return nil, ErrWorkbenchUnavailable
	}
	return value, nil
}

func workbenchCodeHash(code string) (string, error) {
	pepper := os.Getenv("WORKBENCH_LICENSE_PEPPER")
	if len(pepper) < 32 {
		return "", ErrWorkbenchUnavailable
	}
	code = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))
	if !workbenchCode.MatchString(code) {
		return "", ErrWorkbenchDenied
	}
	hash := hmac.New(sha256.New, []byte(pepper))
	_, _ = hash.Write([]byte("wechat-service-license-v1\n" + code))
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func IssueWorkbenchLicense(name string, tokenID int, expiresAt, now int64, identity AuthSessionIdentity) (*WorkbenchLicense, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 120 || tokenID < 0 || tokenID == 0 && !common.WorkbenchProductOnly() || expiresAt < 0 || expiresAt != 0 && expiresAt <= now {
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
	license := &WorkbenchLicense{Name: name, CodeHash: digest, CodeHint: code[len(code)-6:], TokenID: tokenID,
		Status: "enabled", Version: 1, ExpiresAt: expiresAt, CreatedAt: now, UpdatedAt: now}
	err = DB.Transaction(func(tx *gorm.DB) error {
		if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
			return err
		}
		var operator User
		if lockForUpdate(tx).First(&operator, identity.UserID).Error != nil || operator.Role != common.RoleRootUser {
			return ErrWorkbenchDenied
		}
		var token Token
		if tokenID == 0 {
			return tx.Create(license).Error
		}
		if tx.Where("id = ? AND status = ?", tokenID, common.TokenStatusEnabled).First(&token).Error != nil ||
			token.ExpiredTime != -1 && token.ExpiredTime <= now {
			return ErrWorkbenchDenied
		}
		var user User
		if tx.Where("id = ? AND role = ? AND status = ?", token.UserId, common.RoleCommonUser, common.UserStatusEnabled).First(&user).Error != nil {
			return ErrWorkbenchDenied
		}
		license.UserID = user.Id
		return tx.Create(license).Error
	})
	if err != nil {
		return nil, "", err
	}
	return license, code, nil
}

func ManageWorkbenchLicense(id int, action string, now int64, identity AuthSessionIdentity) error {
	if id <= 0 || action != "revoke" && action != "unbind" {
		return ErrWorkbenchDenied
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
			return err
		}
		var operator User
		if lockForUpdate(tx).First(&operator, identity.UserID).Error != nil || operator.Role != common.RoleRootUser {
			return ErrWorkbenchDenied
		}
		var license WorkbenchLicense
		if err := lockForUpdate(tx).Where("id = ?", id).First(&license).Error; err != nil {
			return ErrWorkbenchDenied
		}
		updates := map[string]any{"version": license.Version + 1, "updated_at": now}
		if action == "revoke" {
			updates["status"] = "revoked"
			updates["code_ciphertext"] = ""
		} else {
			if license.Status != "enabled" {
				return ErrWorkbenchDenied
			}
			updates["public_key"], updates["hardware_hash"], updates["bound_at"] = "", "", 0
		}
		result := tx.Model(&WorkbenchLicense{}).Where("id = ? AND version = ?", id, license.Version).Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrWorkbenchDenied
		}
		return tx.Model(&WorkbenchSession{}).Where("license_id = ? AND revoked_at = 0", id).Update("revoked_at", now).Error
	})
}

func NewWorkbenchChallenge(publicKey string, hardware WorkbenchHardware, now int64, accounts ...AuthSessionIdentity) (string, int64, error) {
	if len(os.Getenv("WORKBENCH_LICENSE_PEPPER")) < 32 {
		return "", 0, ErrWorkbenchUnavailable
	}
	key, err := base64.StdEncoding.DecodeString(publicKey)
	fingerprint, hardwareErr := hardware.Fingerprint()
	if err != nil || len(key) != ed25519.PublicKeySize || base64.StdEncoding.EncodeToString(key) != publicKey || hardwareErr != nil {
		return "", 0, ErrWorkbenchDenied
	}
	raw, err := workbenchRandom(32)
	if err != nil {
		return "", 0, err
	}
	nonce := base64.RawURLEncoding.EncodeToString(raw)
	challenge := WorkbenchChallenge{ID: WorkbenchDigest(nonce), PublicKey: publicKey, HardwareHash: fingerprint, ExpiresAt: now + 180}
	if len(accounts) == 1 {
		challenge.UserID = accounts[0].UserID
	}
	if common.WorkbenchProductOnly() && challenge.UserID <= 0 {
		return "", 0, ErrWorkbenchDenied
	}
	if err = DB.Create(&challenge).Error; err != nil {
		return "", 0, err
	}
	return nonce, challenge.ExpiresAt, nil
}

type WorkbenchAccountBinding struct {
	Identity AuthSessionIdentity
	ResumeID int
}

func ExchangeWorkbenchLicense(code, challenge, signature string, now int64, accounts ...WorkbenchAccountBinding) (*WorkbenchLicense, string, int64, error) {
	var account WorkbenchAccountBinding
	if len(accounts) == 1 {
		account = accounts[0]
	}
	if common.WorkbenchProductOnly() && account.Identity.UserID <= 0 {
		return nil, "", 0, ErrWorkbenchDenied
	}
	digest := ""
	var err error
	if account.ResumeID == 0 {
		digest, err = workbenchCodeHash(code)
		if err != nil {
			return nil, "", 0, err
		}
	} else if account.Identity.UserID <= 0 || code != "" {
		return nil, "", 0, ErrWorkbenchDenied
	}
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil || len(sig) != ed25519.SignatureSize || !workbenchNonce.MatchString(challenge) {
		return nil, "", 0, ErrWorkbenchDenied
	}
	random, err := workbenchRandom(32)
	if err != nil {
		return nil, "", 0, err
	}
	rawToken := "wcs_" + base64.RawURLEncoding.EncodeToString(random)
	var license WorkbenchLicense
	var expiresAt int64
	err = DB.Transaction(func(tx *gorm.DB) error {
		if account.Identity.UserID > 0 {
			if err := ValidateAuthSessionWithTx(tx, account.Identity); err != nil {
				return ErrWorkbenchDenied
			}
			var user User
			if tx.First(&user, account.Identity.UserID).Error != nil || user.Role != common.RoleCommonUser || (user.PhoneE164 == nil || *user.PhoneE164 == "") {
				return ErrWorkbenchDenied
			}
		}
		var request WorkbenchChallenge
		if err := lockForUpdate(tx).Where("id = ?", WorkbenchDigest(challenge)).First(&request).Error; err != nil {
			return workbenchLookupError(err)
		}
		if request.ConsumedAt != 0 || request.ExpiresAt <= now || request.UserID != account.Identity.UserID {
			return ErrWorkbenchDenied
		}
		publicKey, decodeErr := base64.StdEncoding.DecodeString(request.PublicKey)
		payload := "wcs-activate-v1\n" + challenge + "\n" + request.PublicKey + "\n" + request.HardwareHash
		if decodeErr != nil || len(publicKey) != ed25519.PublicKeySize || !ed25519.Verify(publicKey, []byte(payload), sig) {
			return ErrWorkbenchDenied
		}
		query := lockForUpdate(tx).Where("code_hash = ?", digest)
		if account.ResumeID > 0 {
			query = lockForUpdate(tx).Where("id = ? AND user_id = ? AND bound_at > 0", account.ResumeID, account.Identity.UserID)
		}
		if err := query.First(&license).Error; err != nil {
			return workbenchLookupError(err)
		}
		if license.Status != "enabled" || license.ExpiresAt != 0 && license.ExpiresAt <= now {
			return ErrWorkbenchDenied
		}
		if license.BoundAt != 0 && (license.PublicKey != request.PublicKey || license.HardwareHash != request.HardwareHash) {
			return ErrWorkbenchDenied
		}
		if account.Identity.UserID > 0 {
			// Legacy preassigned codes retain their account owner. A hardware
			// unbind never transfers that account or its wallet.
			owner := license.UserID
			if license.TokenID > 0 {
				var token Token
				if tx.First(&token, license.TokenID).Error != nil {
					return ErrWorkbenchDenied
				}
				if owner != 0 && owner != token.UserId {
					return ErrWorkbenchDenied
				}
				owner = token.UserId
			}
			if owner != 0 && owner != account.Identity.UserID {
				return ErrWorkbenchDenied
			}
			_, tokenID, err := EnsurePhoneRelayTokenWithTx(tx, account.Identity.UserID)
			if err != nil {
				return err
			}
			license.UserID, license.TokenID = account.Identity.UserID, tokenID
		}
		// CAS remains required on SQLite, where SELECT FOR UPDATE is unavailable.
		result := tx.Model(&WorkbenchLicense{}).Where("id = ? AND version = ?", license.ID, license.Version).
			Updates(map[string]any{"public_key": request.PublicKey, "hardware_hash": request.HardwareHash,
				"bound_at": now, "version": license.Version + 1, "updated_at": now, "user_id": license.UserID, "token_id": license.TokenID})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrWorkbenchDenied
		}
		result = tx.Model(&WorkbenchChallenge{}).Where("id = ? AND consumed_at = 0", request.ID).Update("consumed_at", now)
		if result.Error != nil || result.RowsAffected != 1 {
			return ErrWorkbenchDenied
		}
		if err := tx.Model(&WorkbenchSession{}).Where("license_id = ? AND revoked_at = 0", license.ID).Update("revoked_at", now).Error; err != nil {
			return err
		}
		license.PublicKey, license.HardwareHash, license.BoundAt, license.Version = request.PublicKey, request.HardwareHash, now, license.Version+1
		expiresAt = now + 30*24*60*60
		if license.ExpiresAt != 0 {
			expiresAt = min(expiresAt, license.ExpiresAt)
		}
		return tx.Create(&WorkbenchSession{ID: WorkbenchDigest(rawToken), LicenseID: license.ID, Version: license.Version, ExpiresAt: expiresAt,
			UserID: account.Identity.UserID, ParentSID: account.Identity.SessionID, UserAuthVersion: account.Identity.UserAuthVersion}).Error
	})
	if err != nil {
		return nil, "", 0, err
	}
	return &license, rawToken, expiresAt, nil
}

type WorkbenchRequestProof struct {
	Token, Method, Resource, HardwareHash, Nonce, BodyHash, Signature string
	Timestamp                                                         int64
}

func (proof WorkbenchRequestProof) Payload() string {
	return fmt.Sprintf("wcs-request-v1\n%s\n%s\n%s\n%s\n%d\n%s\n%s", proof.Method, proof.Resource,
		WorkbenchDigest(proof.Token), proof.HardwareHash, proof.Timestamp, proof.Nonce, proof.BodyHash)
}

func AuthenticateWorkbench(proof WorkbenchRequestProof, now int64) (*WorkbenchLicense, *Token, error) {
	if !strings.HasPrefix(proof.Token, "wcs_") || len(proof.Token) != 47 || proof.Timestamp < now-30 || proof.Timestamp > now+30 ||
		!workbenchNonce.MatchString(proof.Nonce) || !workbenchHex.MatchString(proof.HardwareHash) || !workbenchHex.MatchString(proof.BodyHash) {
		return nil, nil, ErrWorkbenchDenied
	}
	signature, err := base64.StdEncoding.DecodeString(proof.Signature)
	if err != nil || len(signature) != ed25519.SignatureSize {
		return nil, nil, ErrWorkbenchDenied
	}
	var license WorkbenchLicense
	var token Token
	err = DB.Transaction(func(tx *gorm.DB) error {
		var session WorkbenchSession
		if err := tx.Where("id = ? AND revoked_at = 0 AND expires_at > ?", WorkbenchDigest(proof.Token), now).First(&session).Error; err != nil {
			return workbenchLookupError(err)
		}
		if err := lockForUpdate(tx).Where("id = ?", session.LicenseID).First(&license).Error; err != nil {
			return workbenchLookupError(err)
		}
		if license.Status != "enabled" ||
			license.Version != session.Version || license.ExpiresAt != 0 && license.ExpiresAt <= now || license.HardwareHash != proof.HardwareHash {
			return ErrWorkbenchDenied
		}
		publicKey, decodeErr := base64.StdEncoding.DecodeString(license.PublicKey)
		if decodeErr != nil || len(publicKey) != ed25519.PublicKeySize || !ed25519.Verify(publicKey, []byte(proof.Payload()), signature) {
			return ErrWorkbenchDenied
		}
		if tx.Where("id = ? AND status = ?", license.TokenID, common.TokenStatusEnabled).First(&token).Error != nil {
			return ErrWorkbenchDenied
		}
		var user User
		if tx.Where("id = ? AND role = ? AND status = ?", token.UserId, common.RoleCommonUser, common.UserStatusEnabled).First(&user).Error != nil ||
			token.ExpiredTime != -1 && token.ExpiredTime <= now {
			return ErrWorkbenchDenied
		}
		if session.UserID > 0 || common.WorkbenchProductOnly() {
			if err := WorkbenchPhoneAccountAllowed(tx, &user); err != nil {
				return err
			}
			if session.UserID != user.Id || license.UserID != user.Id || session.UserAuthVersion != user.AuthVersion || session.ParentSID == "" {
				return ErrWorkbenchDenied
			}
			var parent UserSession
			if tx.Where("sid = ? AND user_id = ? AND user_auth_version = ? AND status = ? AND revoked_at = 0 AND expires_at > ?",
				session.ParentSID, user.Id, user.AuthVersion, UserSessionStatusActive, now).First(&parent).Error != nil {
				return ErrWorkbenchDenied
			}
		}
		nonce := WorkbenchNonce{ID: WorkbenchDigest(session.ID + "\n" + proof.Nonce), ExpiresAt: now + 120}
		var previous WorkbenchNonce
		if err := tx.Where("id = ?", nonce.ID).First(&previous).Error; err == nil {
			return ErrWorkbenchDenied
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrWorkbenchUnavailable
		}
		if err := tx.Create(&nonce).Error; err != nil {
			return ErrWorkbenchUnavailable
		}
		expiry := now + 30*24*60*60
		if license.ExpiresAt != 0 {
			expiry = min(expiry, license.ExpiresAt)
		}
		return tx.Model(&WorkbenchSession{}).Where("id = ? AND revoked_at = 0 AND version = ?", session.ID, session.Version).
			Update("expires_at", expiry).Error
	})
	return &license, &token, err
}

func DeleteExpiredWorkbenchArtifacts(now int64) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("expires_at < ?", now-3600).Delete(&WorkbenchChallenge{}).Error; err != nil {
			return err
		}
		if err := tx.Where("expires_at < ?", now-3600).Delete(&WorkbenchNonce{}).Error; err != nil {
			return err
		}
		return tx.Where("expires_at < ? OR (revoked_at != 0 AND revoked_at < ?)", now-86400, now-7*86400).Delete(&WorkbenchSession{}).Error
	})
}

// A newly verified phone session (including its configured MFA) authorizes
// credential changes. The immutable user ID retains wallet/orders/licenses.
func SetWorkbenchCredentials(identity AuthSessionIdentity, username, password string, now int64) error {
	if !regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{2,19}$`).MatchString(username) || common.ValidateNewAccountPassword(password) != nil || utf8.RuneCountInString(password) < 15 {
		return ErrWorkbenchDenied
	}
	hash, err := common.HashAccountPassword(password)
	if err != nil {
		return ErrWorkbenchDenied
	}
	var version int64
	err = DB.Transaction(func(tx *gorm.DB) error {
		if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
			return ErrWorkbenchDenied
		}
		var session UserSession
		if tx.Where("sid = ?", identity.SessionID).First(&session).Error != nil || session.LoginMethod != "phone" || session.CreatedAt < now-300 || session.CreatedAt > now {
			return ErrWorkbenchDenied
		}
		var user User
		if tx.First(&user, identity.UserID).Error != nil || (user.PhoneE164 == nil || *user.PhoneE164 == "") || user.Role != common.RoleCommonUser {
			return ErrWorkbenchDenied
		}
		var count int64
		if tx.Unscoped().Model(&User{}).Where("username = ? AND id <> ?", username, user.Id).Count(&count).Error != nil || count != 0 {
			return ErrWorkbenchDenied
		}
		if err := tx.Model(&User{}).Where("id = ?", user.Id).Updates(map[string]any{"username": username, "password": hash}).Error; err != nil {
			return err
		}
		var err error
		version, err = IncrementUserAuthVersionWithTx(tx, user.Id)
		return err
	})
	if err != nil {
		return err
	}
	if err := publishCommittedUserAuthVersion(identity.UserID, version); err != nil {
		return err
	}
	if err := invalidateUserCache(identity.UserID); err != nil {
		return err
	}
	_, err = RevokeAllUserSessions(identity.UserID, "workbench_credentials_changed")
	return err
}
