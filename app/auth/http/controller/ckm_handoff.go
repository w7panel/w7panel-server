package controller

import (
	"crypto/subtle"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/site"
	userservice "github.com/w7panel/w7panel/common/service/user"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

type CKMHandoff struct{}

type ckmHandoffIdentity struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Issuer    string `json:"issuer"`
	Subject   string `json:"subject"`
	Username  string `json:"username"`
	Founder   bool   `json:"founder"`
	ExpiresAt int64  `json:"expiresAt"`
}

func (CKMHandoff) Login(ctx *gin.Context) {
	key := os.Getenv("CKM_PANEL_HANDOFF_KEY")
	provided := ctx.GetHeader("X-W7Panel-CKM-Login-Key")
	if !helper.IsChildAgent() || len(key) < 40 || len(provided) != len(key) || subtle.ConstantTimeCompare([]byte(provided), []byte(key)) != 1 {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "invalid CKM handoff credential"})
		return
	}
	var identity ckmHandoffIdentity
	ctx.Request.Body = http.MaxBytesReader(ctx.Writer, ctx.Request.Body, 4096)
	if err := ctx.ShouldBindJSON(&identity); err != nil || identity.Name != os.Getenv("CKM_NAME") ||
		identity.Namespace != os.Getenv("K3K_NAMESPACE") || strings.TrimSpace(identity.Issuer) == "" ||
		strings.TrimSpace(identity.Subject) == "" || strings.TrimSpace(identity.Username) == "" ||
		identity.ExpiresAt <= time.Now().Unix() || identity.ExpiresAt > time.Now().Add(60*time.Second).Unix()+1 {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "invalid CKM handoff identity"})
		return
	}
	sdk := k8s.NewK8sClient().Sdk
	if sdk == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "child panel is unavailable"})
		return
	}
	username := identity.Username
	if identity.Founder {
		username = os.Getenv("K3K_NAME")
	}
	var user *userservice.User
	var err error
	if identity.Founder {
		user, err = userservice.Get(ctx.Request.Context(), sdk, username)
	} else {
		settings, settingErr := site.GetGlobalMicroAppSetting(ctx.Request.Context(), sdk)
		if settingErr != nil && !apierrors.IsNotFound(settingErr) {
			ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "child login settings are unavailable"})
			return
		}
		allowRegistration := settingErr == nil && settings != nil && settings.Spec.Login.RegistrationEnabled
		user, err = userservice.ResolveOIDC(ctx.Request.Context(), sdk, identity.Issuer, identity.Subject, username, username, allowRegistration)
	}
	if err != nil || user == nil {
		ctx.JSON(http.StatusForbidden, gin.H{"error": "child panel user is unavailable"})
		return
	}
	ctx.Header("Cache-Control", "no-store")
	Auth{}.dologinUser(sdk, user, ctx, "ckm-handoff", "")
}
