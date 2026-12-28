package router

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestXiaoshuDesktopLoginAndSignedAdminRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	original := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = original })
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.AuthFlow{}, &model.PhoneLoginGrant{},
		&model.XiaoshuSession{}, &model.XiaoshuCredential{}, &model.WalletFundingLot{},
		&model.WalletFundingRequest{}, &model.WalletFundingAllocation{}, &model.ModelProfitBillingRecord{}))

	phone := "+8613700000002"
	plainPhone := "13700000002"
	code := "6543210987654321"
	grantID := "router-grant-1"
	hash, err := common.HashAccountPassword(common.GenerateHMACWithKey([]byte("phone-auth/manual-code/v1:"+common.SessionSecret), phone+":"+grantID+":"+code))
	require.NoError(t, err)
	now := time.Now().Unix()
	require.NoError(t, db.Create(&model.PhoneLoginGrant{
		PhoneE164: phone, GrantID: grantID, CodeHash: hash, ExpiresAt: now + 3600,
		CodeKind: model.PhoneLoginFixedCodeKind, IssuedAt: now,
	}).Error)

	engine := gin.New()
	SetXiaoshuRouter(engine)

	post := func(path string, body any, headers map[string]string) *httptest.ResponseRecorder {
		payload, err := json.Marshal(body)
		require.NoError(t, err)
		request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
		request.Header.Set("Content-Type", "application/json")
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		return recorder
	}

	login := post("/auth/signIn", gin.H{"phone": plainPhone, "verifyCode": code}, nil)
	require.Equal(t, http.StatusOK, login.Code, login.Body.String())
	var session struct {
		Token        string `json:"token"`
		RefreshToken string `json:"refreshToken"`
		LoginUserVo  struct {
			User struct {
				Id int `json:"id"`
			} `json:"user"`
		} `json:"loginUserVo"`
	}
	require.NoError(t, json.Unmarshal(login.Body.Bytes(), &session))
	require.Len(t, session.Token, 64)
	require.Len(t, session.RefreshToken, 64)
	require.Positive(t, session.LoginUserVo.User.Id)

	digest := strings.Repeat("ab", 32)
	signed := func(path string, body any) *httptest.ResponseRecorder {
		timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
		sign := middleware.XiaoshuSign(session.Token, timestamp, path, "")
		return post(path, body, map[string]string{
			"token": session.Token, "timestamp": timestamp, "sign": sign,
		})
	}

	update := signed("/admin/user/updatePassword", gin.H{"password": digest})
	require.Equal(t, http.StatusOK, update.Code, update.Body.String())

	passwordLogin := post("/auth/signInWithPassword", gin.H{"phone": plainPhone, "password": digest}, nil)
	require.Equal(t, http.StatusOK, passwordLogin.Code, passwordLogin.Body.String())
	var second struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal(passwordLogin.Body.Bytes(), &second))
	require.Len(t, second.Token, 64)

	badSign := post("/admin/user/updatePassword", gin.H{"password": digest}, map[string]string{
		"token": session.Token, "timestamp": strconv.FormatInt(time.Now().Unix(), 10), "sign": "deadbeef",
	})
	require.Equal(t, http.StatusUnauthorized, badSign.Code)

	refresh := post("/auth/refreshToken", gin.H{"refreshToken": session.RefreshToken, "userId": session.LoginUserVo.User.Id}, nil)
	require.Equal(t, http.StatusOK, refresh.Code, refresh.Body.String())
}
