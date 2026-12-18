package controller

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func GetModelParameterReview(c *gin.Context) {
	snapshot, err := model.GetModelConfigurationSnapshot("")
	if err != nil {
		modelConfigurationError(c, err)
		return
	}
	plan, err := service.CurrentModelParameterRolloutPlan(snapshot)
	if err != nil {
		modelConfigurationError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	common.ApiSuccess(c, plan)
}
