package model

import (
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/require"
)

func TestXiaoshuSessionLifecycle(t *testing.T) {
	require.NoError(t, DB.AutoMigrate(&XiaoshuSession{}, &XiaoshuCredential{}))

	user := User{
		Username:    "xstest-session",
		Password:    "unused",
		DisplayName: "xstest",
		Role:        common.RoleCommonUser,
		Status:      common.UserStatusEnabled,
		Group:       "default",
		AffCode:     "xstest-aff-session",
	}
	require.NoError(t, DB.Create(&user).Error)

	access, refresh, err := CreateXiaoshuSession(&user, "+8613800000000")
	require.NoError(t, err)
	require.Len(t, access, 64)
	require.Len(t, refresh, 64)
	require.NotEqual(t, access, refresh)

	session, err := LookupXiaoshuSession(access)
	require.NoError(t, err)
	require.Equal(t, user.Id, session.UserId)
	require.Equal(t, user.Id, session.CompanyId)

	_, err = LookupXiaoshuSession(strings.Repeat("0", 64))
	require.ErrorIs(t, err, ErrXiaoshuSessionInvalid)
	_, err = LookupXiaoshuSession("short")
	require.ErrorIs(t, err, ErrXiaoshuSessionInvalid)

	nextAccess, nextRefresh, rotated, err := RotateXiaoshuSession(refresh, user.Id)
	require.NoError(t, err)
	require.Equal(t, user.Id, rotated.UserId)
	require.NotEqual(t, access, nextAccess)
	require.NotEqual(t, refresh, nextRefresh)

	// Rotation replaces the pair atomically: both the old access token and the
	// old refresh token stop working.
	_, err = LookupXiaoshuSession(access)
	require.ErrorIs(t, err, ErrXiaoshuSessionInvalid)
	_, _, _, err = RotateXiaoshuSession(refresh, user.Id)
	require.ErrorIs(t, err, ErrXiaoshuSessionInvalid)

	_, err = LookupXiaoshuSession(nextAccess)
	require.NoError(t, err)

	require.NoError(t, DB.Model(&XiaoshuSession{}).Where("id = ?", rotated.Id).
		Update("expires_at", time.Now().Unix()-1).Error)
	_, err = LookupXiaoshuSession(nextAccess)
	require.ErrorIs(t, err, ErrXiaoshuSessionInvalid)
}

func TestXiaoshuPasswordDigest(t *testing.T) {
	require.NoError(t, DB.AutoMigrate(&XiaoshuCredential{}))
	user := User{
		Username: "xstest-password",
		Password: "unused",
		Role:     common.RoleCommonUser,
		Status:   common.UserStatusEnabled,
		Group:    "default",
		AffCode:  "xstest-aff-password",
	}
	require.NoError(t, DB.Create(&user).Error)

	digest := strings.Repeat("ab", 32)
	require.ErrorIs(t, CheckXiaoshuPassword(user.Id, digest), ErrXiaoshuCredentialAbsent)
	require.NoError(t, SetXiaoshuPassword(user.Id, digest))
	require.NoError(t, CheckXiaoshuPassword(user.Id, digest))
	require.ErrorIs(t, CheckXiaoshuPassword(user.Id, strings.Repeat("cd", 32)), ErrXiaoshuCredentialWrong)
}

func TestVerifyXiaoshuFixedCodeCreatesPhoneAccount(t *testing.T) {
	require.NoError(t, DB.AutoMigrate(&PhoneLoginGrant{}, &XiaoshuSession{}, &XiaoshuCredential{}))
	phone := "+8613900000001"
	code := "1234567890123456"
	grantID := "xiaoshu-grant-1"
	hash, err := common.HashAccountPassword(phoneAuthHash("manual-code", phone+":"+grantID+":"+code))
	require.NoError(t, err)
	now := time.Now().Unix()
	require.NoError(t, DB.Where("phone_e164 = ?", phone).Delete(&PhoneLoginGrant{}).Error)
	require.NoError(t, DB.Create(&PhoneLoginGrant{
		PhoneE164: phone, GrantID: grantID, CodeHash: hash, ExpiresAt: now + 3600,
		CodeKind: PhoneLoginFixedCodeKind, IssuedAt: now,
	}).Error)

	user, err := VerifyXiaoshuFixedCode(phone, code)
	require.NoError(t, err)
	require.NotNil(t, user.PhoneE164)
	require.Equal(t, phone, *user.PhoneE164)
	require.Equal(t, common.RoleCommonUser, user.Role)

	_, err = VerifyXiaoshuFixedCode(phone, "0000000000000000")
	require.ErrorIs(t, err, ErrPhoneCodeInvalid)
}
