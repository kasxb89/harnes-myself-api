package service

import (
	"crypto/ed25519"
	"encoding/base64"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// The private signing key stays on the gateway. The release pins the public
// key and requires a fresh, request-bound lease for native automation.
func WorkbenchSigningKey() (ed25519.PrivateKey, error) {
	seed, err := base64.StdEncoding.DecodeString(os.Getenv("WORKBENCH_LICENSE_SIGNING_KEY"))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, model.ErrWorkbenchUnavailable
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func SignWorkbenchModuleGrant(key ed25519.PrivateKey, claims map[string]any) (map[string]string, error) {
	payload, err := common.Marshal(claims)
	if err != nil {
		return nil, err
	}
	return map[string]string{"payload": base64.StdEncoding.EncodeToString(payload), "signature": base64.StdEncoding.EncodeToString(ed25519.Sign(key, payload))}, nil
}

func WorkbenchPublicOrigin() (string, error) {
	origin := os.Getenv("WORKBENCH_PUBLIC_ORIGIN")
	value, err := url.Parse(origin)
	loopback := err == nil && value.Scheme == "http" && (value.Hostname() == "127.0.0.1" || value.Hostname() == "localhost" || value.Hostname() == "::1")
	if err != nil || value.Host == "" || value.User != nil || value.RawQuery != "" || value.Fragment != "" ||
		strings.HasSuffix(origin, "/") || strings.Contains(value.Path, "..") || value.Scheme != "https" && !loopback {
		return "", model.ErrWorkbenchUnavailable
	}
	return origin, nil
}

func WorkbenchChallengeProof(challenge, publicKey, hardwareHash string, expiresAt int64) (map[string]string, error) {
	key, err := WorkbenchSigningKey()
	if err != nil {
		return nil, err
	}
	origin, err := WorkbenchPublicOrigin()
	if err != nil {
		return nil, err
	}
	payload, err := common.Marshal(map[string]any{"product": "wechat-service", "purpose": "activate",
		"origin": origin, "challenge": challenge, "device_key_hash": model.WorkbenchDigest(publicKey),
		"hardware_hash": hardwareHash, "expires_at": expiresAt})
	if err != nil {
		return nil, model.ErrWorkbenchUnavailable
	}
	return map[string]string{"payload": base64.StdEncoding.EncodeToString(payload),
		"signature": base64.StdEncoding.EncodeToString(ed25519.Sign(key, payload))}, nil
}

func WorkbenchLease(license *model.WorkbenchLicense, nonce string, now int64) (map[string]string, error) {
	key, err := WorkbenchSigningKey()
	if err != nil {
		return nil, err
	}
	origin, err := WorkbenchPublicOrigin()
	if err != nil {
		return nil, err
	}
	until := now + 60
	if license.ExpiresAt != 0 {
		until = min(until, license.ExpiresAt)
	}
	claims := map[string]any{
		"product": "wechat-service", "origin": origin, "license_id": license.ID, "name": license.Name,
		"hardware_hash": license.HardwareHash, "device_key_hash": model.WorkbenchDigest(license.PublicKey),
		"expires_at": license.ExpiresAt, "issued_at": now, "lease_until": until, "nonce": nonce,
	}
	if common.WorkbenchProductOnly() {
		claims["user_id"] = license.UserID
	}
	payload, err := common.Marshal(claims)
	if err != nil {
		return nil, model.ErrWorkbenchUnavailable
	}
	return map[string]string{"payload": base64.StdEncoding.EncodeToString(payload),
		"signature": base64.StdEncoding.EncodeToString(ed25519.Sign(key, payload))}, nil
}

func WorkbenchAccountLease(license *model.WorkbenchLicense, session *model.WorkbenchSession, nonce string, now int64) (map[string]string, error) {
	key, err := WorkbenchSigningKey()
	if err != nil {
		return nil, err
	}
	origin, err := WorkbenchPublicOrigin()
	if err != nil {
		return nil, err
	}
	until := min(now+60, session.ExpiresAt)
	claims := map[string]any{"product": "wechat-service", "origin": origin, "schema": "wcs-account-v1",
		"license_id": license.ID, "user_id": session.UserID, "parent_sid": session.ParentSID,
		"name": license.Name, "device_key_hash": session.DeviceHash, "expires_at": license.ExpiresAt,
		"issued_at": now, "lease_until": until, "nonce": nonce}
	payload, err := common.Marshal(claims)
	if err != nil {
		return nil, model.ErrWorkbenchUnavailable
	}
	return map[string]string{"payload": base64.StdEncoding.EncodeToString(payload), "signature": base64.StdEncoding.EncodeToString(ed25519.Sign(key, payload))}, nil
}

func StartWorkbenchLicenseCleanup() {
	if !common.IsMasterNode || len(os.Getenv("WORKBENCH_LICENSE_PEPPER")) < 32 {
		return
	}
	go func() {
		timer := time.NewTicker(time.Hour)
		defer timer.Stop()
		for {
			if err := model.DeleteExpiredWorkbenchArtifacts(time.Now().Unix()); err != nil {
				// Fixed category only; no code, device claims, keys or session token.
				common.SysError("workbench license artifact cleanup failed")
			}
			<-timer.C
		}
	}()
}
