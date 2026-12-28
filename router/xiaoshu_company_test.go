package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestXiaoshuCompanyRouteIsMountedBehindAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	SetXiaoshuRouter(engine)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/admin/company/getCompanyById?companyId=2", nil))
	require.Equal(t, http.StatusUnauthorized, response.Code)
	require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
}
