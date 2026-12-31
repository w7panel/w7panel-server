package controller

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (self PanelService) AdjustPodResources(ctx *gin.Context) {
	token := ctx.GetString("k8s_token")
	if token == "" {
		ctx.JSON(http.StatusForbidden, gin.H{"message": "缺少 Kubernetes 凭据"})
		return
	}
	kind := map[string]string{"deployments": "Deployment", "statefulsets": "StatefulSet", "daemonsets": "DaemonSet"}[ctx.Param("kind")]
	var change appgroup.PodResourceAdjustment
	if kind == "" || ctx.ShouldBindJSON(&change) != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"message": "工作负载类型或资源配置无效"})
		return
	}
	sdk, err := k8s.NewK8sClient().Channel(token)
	if err != nil {
		self.JsonResponseWithServerError(ctx, err)
		return
	}
	c, err := sdk.ToSigClient()
	if err != nil {
		self.JsonResponseWithServerError(ctx, err)
		return
	}
	key := client.ObjectKey{Namespace: ctx.Param("namespace"), Name: ctx.Param("name")}
	result, err := appgroup.AdjustPodResources(ctx.Request.Context(), c, key, kind, change)
	if err != nil {
		code := http.StatusInternalServerError
		if status, ok := err.(apierrors.APIStatus); ok && status.Status().Code >= 400 && status.Status().Code <= 599 {
			code = int(status.Status().Code)
		}
		ctx.JSON(code, gin.H{"message": err.Error()})
		return
	}
	ctx.JSON(http.StatusOK, result)
}
