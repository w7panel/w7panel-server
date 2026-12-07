package controller

import (
	"encoding/base64"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/w7panel/w7panel/common/service/console"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/permission"
	"github.com/w7panel/w7panel/common/service/k8s/site"
	userv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/user/v1alpha1"
	admissionv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const ckmIntegrationLabel = "w7panel.com/ckm-integration"
const ckmAudience = "w7panel-ckm"

var ckmPermissionGVR = schema.GroupVersionResource{Group: k8s.ConfigCRDGroup, Version: k8s.ConfigCRDVersion, Resource: "permissions"}

func CKMInternalAuth(c *gin.Context) {
	sdk := k8s.NewK8sClient().Sdk
	authorization := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
	if sdk == nil || sdk.ClientSet == nil || authorization == c.GetHeader("Authorization") || authorization == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	review, err := sdk.ClientSet.AuthenticationV1().TokenReviews().Create(c, &admissionv1.TokenReview{Spec: admissionv1.TokenReviewSpec{
		Token: authorization, Audiences: []string{ckmAudience},
	}}, metav1.CreateOptions{})
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	if !review.Status.Authenticated || review.Status.Error != "" || !ckmHasAudience(review.Status.Audiences) {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	if review.Status.User.Username != "system:serviceaccount:"+sdk.GetNamespace()+":w7panel-ckm" {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	sa, err := sdk.ClientSet.CoreV1().ServiceAccounts(sdk.GetNamespace()).Get(c, "w7panel-ckm", metav1.GetOptions{})
	if err != nil || !ckmIntegrated(sa) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	c.Set("ckm-sdk", sdk)
	c.Next()
}

func ckmIntegrated(sa *corev1.ServiceAccount) bool {
	return sa.Labels[ckmIntegrationLabel] == "true"
}

func ckmHasAudience(audiences []string) bool {
	for _, audience := range audiences {
		if audience == ckmAudience {
			return true
		}
	}
	return false
}

func ckmSDK(c *gin.Context) *k8s.Sdk { return c.MustGet("ckm-sdk").(*k8s.Sdk) }

func CKMInternalConfig(c *gin.Context) {
	sdk := ckmSDK(c)
	result := gin.H{"license": nil, "capacity": nil, "capacityConfigured": false, "siteSetting": nil, "domainParse": nil, "domainWhiteList": []interface{}{}}
	licenseClient := console.NewLicenseClient(nil, sdk)
	license, err := licenseClient.GetLicense()
	if err != nil && !apierrors.IsNotFound(err) {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	if license != nil {
		cert := ""
		if license.License != nil {
			cert = base64.StdEncoding.EncodeToString(license.License.Raw)
		}
		result["license"] = gin.H{"appId": license.AppId, "appSecret": license.AppSecret, "founderSaName": license.FounderSaName, "license": cert}
	}
	capacity, err := sdk.GetConfigCRD(c, k8s.SettingGVR, k8s.OverSellingConfigName)
	if err != nil && !apierrors.IsNotFound(err) {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	if capacity != nil {
		result["capacity"] = k8s.ParseOverSellingConfigCRDSpec(capacity)
		result["capacityConfigured"] = true
	}
	setting, err := site.GetGlobalMicroAppSetting(c, sdk)
	if err != nil && !apierrors.IsNotFound(err) {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	if setting != nil {
		result["siteSetting"] = setting.Spec
	}
	domain, err := sdk.GetConfigCRD(c, k8s.SettingGVR, k8s.DomainParseConfigName)
	if err != nil && !apierrors.IsNotFound(err) {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	if domain != nil {
		result["domainParse"] = k8s.ParseDomainParseConfigCRDSpec(domain)
	}
	normal, err := permission.Get(c, sdk, permission.NormalPermissionName)
	if err != nil && !apierrors.IsNotFound(err) {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	if normal != nil && normal.Spec.DomainWhiteList != nil {
		result["domainWhiteList"] = normal.Spec.DomainWhiteList
	}
	c.JSON(http.StatusOK, result)
}

func CKMInternalCapacity(c *gin.Context) {
	var capacity struct {
		CPU, Memory, Storage, Bandwidth, BandwidthNum int32
	}
	if err := c.ShouldBindJSON(&capacity); err != nil || capacity.CPU < 100 || capacity.Memory < 100 || capacity.Storage < 100 || capacity.Bandwidth < 100 || capacity.BandwidthNum <= 0 {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	sdk := ckmSDK(c)
	resource := sdk.DynamicClient().Resource(k8s.SettingGVR)
	obj, err := resource.Get(c, k8s.OverSellingConfigName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		obj = &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": k8s.ConfigCRDGroup + "/" + k8s.ConfigCRDVersion, "kind": "Setting",
			"metadata": map[string]interface{}{"name": k8s.OverSellingConfigName},
		}}
	} else if err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	data := map[string]interface{}{"cpu": int64(capacity.CPU), "memory": int64(capacity.Memory), "storage": int64(capacity.Storage), "bandwidth": int64(capacity.Bandwidth), "bandwidthNum": int64(capacity.BandwidthNum)}
	if err := unstructured.SetNestedMap(obj.Object, data, "spec", "data"); err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	if obj.GetResourceVersion() == "" {
		_, err = resource.Create(c, obj, metav1.CreateOptions{})
	} else {
		_, err = resource.Update(c, obj, metav1.UpdateOptions{})
	}
	if err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	c.Status(http.StatusOK)
}

func CKMInternalUserBundle(c *gin.Context) {
	sdk := ckmSDK(c)
	name := c.Param("name")
	if name == "" {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	user, err := sdk.DynamicClient().Resource(userv1alpha1.GVR).Get(c, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			c.AbortWithStatus(http.StatusNotFound)
		} else {
			c.AbortWithStatus(http.StatusInternalServerError)
		}
		return
	}
	permissions := []gin.H{}
	seen := map[string]bool{}
	var visit func(string) error
	visit = func(name string) error {
		name = permission.NormalizePermissionName(name)
		if name == "" || seen[name] {
			return nil
		}
		seen[name] = true
		obj, err := sdk.DynamicClient().Resource(ckmPermissionGVR).Get(c, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		parent, _, _ := unstructured.NestedString(obj.Object, "spec", "parentPermission")
		if err := visit(parent); err != nil {
			return err
		}
		permissions = append(permissions, ckmResource(ckmPermissionGVR, obj))
		return nil
	}
	if err := visit(permission.FounderPermissionName); err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	user = ckmFounderUser(user)
	c.JSON(http.StatusOK, gin.H{"username": name, "user": ckmResource(userv1alpha1.GVR, user), "permissions": permissions})
}

func ckmFounderUser(user *unstructured.Unstructured) *unstructured.Unstructured {
	copy := ckmCopy(user)
	for _, field := range []string{"permissionName", "role", "userMode"} {
		_ = unstructured.SetNestedField(copy.Object, permission.FounderPermissionName, "spec", field)
	}
	return copy
}

func ckmResource(gvr schema.GroupVersionResource, obj *unstructured.Unstructured) gin.H {
	return gin.H{"group": gvr.Group, "version": gvr.Version, "resource": gvr.Resource, "object": ckmCopy(obj)}
}

func ckmCopy(obj *unstructured.Unstructured) *unstructured.Unstructured {
	copy := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": obj.GetAPIVersion(), "kind": obj.GetKind(), "metadata": map[string]interface{}{"name": obj.GetName()}}}
	if obj.GetLabels() != nil {
		copy.SetLabels(obj.GetLabels())
	}
	if obj.GetAnnotations() != nil {
		copy.SetAnnotations(obj.GetAnnotations())
	}
	if spec, found, _ := unstructured.NestedFieldCopy(obj.Object, "spec"); found {
		_ = unstructured.SetNestedField(copy.Object, spec, "spec")
	}
	return copy
}
