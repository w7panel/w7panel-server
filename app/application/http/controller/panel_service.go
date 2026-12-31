package controller

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/w7panel/w7panel/common/middleware"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	panelmetrics "github.com/w7panel/w7panel/common/service/k8s/metrics"
	"github.com/w7panel/w7panel/common/service/k8s/metrics/collector"
	"github.com/we7coreteam/w7-rangine-go/v2/src/http/controller"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type PanelService struct{ controller.Abstract }

func (self PanelService) List(ctx *gin.Context) {
	if ctx.Param("namespace") == "" || ctx.Param("group") == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "缺少应用分组信息"})
		return
	}
	token := ctx.GetString("k8s_token")
	if token == "" {
		ctx.JSON(http.StatusForbidden, gin.H{"msg": "缺少 Kubernetes 凭据"})
		return
	}
	sdk, err := k8s.NewK8sClient().Channel(token)
	if err != nil {
		self.JsonResponseWithServerError(ctx, err)
		return
	}
	services, err := appgroup.ListAppGroupServices(ctx.Request.Context(), sdk.ClientSet, ctx.Param("namespace"), ctx.Param("group"))
	if err != nil {
		self.JsonResponseWithError(ctx, err, http.StatusBadRequest)
		return
	}
	self.JsonResponseWithoutError(ctx, services)
}

func usageScope(ctx *gin.Context, token string) string {
	// 面板每次请求都重新签发 Kubernetes token，连续采样须使用稳定的登录会话。
	if session := middleware.PanelSessionScope(ctx); session != "" {
		return session
	}
	return fmt.Sprintf("user-%x", sha256.Sum256([]byte(token)))
}

func (self PanelService) Usage(ctx *gin.Context) {
	namespace, name := ctx.Param("namespace"), ctx.Param("group")
	if namespace == "" || name == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "缺少应用分组信息"})
		return
	}
	token := ctx.GetString("k8s_token")
	if token == "" {
		ctx.JSON(http.StatusForbidden, gin.H{"msg": "缺少 Kubernetes 凭据"})
		return
	}
	sdk, err := k8s.NewK8sClient().Channel(token)
	if err != nil {
		self.JsonResponseWithServerError(ctx, err)
		return
	}
	reader, err := sdk.ToSigClient()
	if err != nil {
		self.JsonResponseWithServerError(ctx, err)
		return
	}
	query, cancel := context.WithTimeout(ctx.Request.Context(), 10*time.Second)
	defer cancel()
	scope := usageScope(ctx, token)
	summary := collector.NewSummaryReader(sdk.ClientSet.CoreV1().RESTClient(), scope, sdk.GetNamespace(), sdk.RunExecOutput)
	usage := appgroup.UsageReader{SummaryReader: summary}
	usage.WithBandwidthQuery(func(ctx context.Context, expr string) ([]byte, error) {
		return panelmetrics.Query(ctx, sdk, map[string]string{"query": expr})
	})
	fallback := func(ctx context.Context, ns string) (map[string]corev1.ResourceList, error) {
		metrics, err := sdk.ToMetricsClient()
		if err != nil {
			return nil, err
		}
		return appgroup.NewPodUsageReader(metrics, scope)(ctx, ns)
	}
	values, err := appgroup.ReadUsage(query, reader, namespace, name, fallback, &usage)
	if err != nil {
		code := http.StatusServiceUnavailable
		if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
			code = http.StatusForbidden
		}
		if apierrors.IsBadRequest(err) {
			code = http.StatusBadRequest
		}
		if apierrors.IsNotFound(err) {
			code = http.StatusNotFound
		}
		ctx.JSON(code, gin.H{"msg": "当前无法读取应用组资源用量"})
		return
	}
	ctx.Header("Cache-Control", "no-store")
	self.JsonResponseWithoutError(ctx, values)
}

func (self PanelService) Reconcile(ctx *gin.Context) {
	namespace, kind, name := ctx.Param("namespace"), ctx.Param("kind"), ctx.Param("name")
	if namespace == "" || name == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "缺少工作负载信息"})
		return
	}
	token := ctx.GetString("k8s_token")
	if token == "" {
		ctx.JSON(http.StatusForbidden, gin.H{"msg": "缺少 Kubernetes 凭据"})
		return
	}
	sdk, err := k8s.NewK8sClient().Channel(token)
	if err != nil {
		self.JsonResponseWithServerError(ctx, err)
		return
	}
	var workload metav1.Object
	var template corev1.PodTemplateSpec
	var ownerKind string
	switch kind {
	case "deployments":
		ownerKind = "Deployment"
		item, getErr := sdk.ClientSet.AppsV1().Deployments(namespace).Get(ctx.Request.Context(), name, metav1.GetOptions{})
		err = getErr
		if err == nil {
			workload, template = item, item.Spec.Template
		}
	case "statefulsets":
		ownerKind = "StatefulSet"
		item, getErr := sdk.ClientSet.AppsV1().StatefulSets(namespace).Get(ctx.Request.Context(), name, metav1.GetOptions{})
		err = getErr
		if err == nil {
			workload, template = item, item.Spec.Template
		}
	case "daemonsets":
		ownerKind = "DaemonSet"
		item, getErr := sdk.ClientSet.AppsV1().DaemonSets(namespace).Get(ctx.Request.Context(), name, metav1.GetOptions{})
		err = getErr
		if err == nil {
			workload, template = item, item.Spec.Template
		}
	default:
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "不支持的工作负载类型"})
		return
	}
	if err != nil {
		self.JsonResponseWithError(ctx, err, http.StatusBadRequest)
		return
	}
	service, err := appgroup.ReconcilePanelService(ctx.Request.Context(), sdk.ClientSet, workload, ownerKind, template)
	if err != nil {
		self.JsonResponseWithError(ctx, err, http.StatusConflict)
		return
	}
	self.JsonResponseWithoutError(ctx, service)
}
