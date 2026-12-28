package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	cloudservice "github.com/w7corp/sdk-open-cloud-go/service"
	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service"
	auditservice "github.com/w7panel/w7panel/common/service/audit"
	"github.com/w7panel/w7panel/common/service/config"
	"github.com/w7panel/w7panel/common/service/console"
	"github.com/w7panel/w7panel/common/service/k8s"
	permissionservice "github.com/w7panel/w7panel/common/service/k8s/permission"
	"github.com/w7panel/w7panel/common/service/k8s/site"
	"github.com/w7panel/w7panel/common/service/panelauth"
	userservice "github.com/w7panel/w7panel/common/service/user"
	configv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/config/v1alpha1"
	"github.com/we7coreteam/w7-rangine-go/v2/pkg/support/facade"
	"github.com/we7coreteam/w7-rangine-go/v2/src/http/controller"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type Auth struct {
	controller.Abstract
}

// UserInfo exposes the current cluster-local user metadata.
func (self Auth) UserInfo(http *gin.Context) {
	username := http.GetString("username")
	if username == "" {
		self.JsonResponseWithoutError(http, map[string]string{})
		return
	}
	sdk := k8s.NewK8sClient().Sdk
	user, err := userservice.Get(http.Request.Context(), sdk, username)
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	sa := userservice.ToServiceAccount(user, sdk.GetNamespace())
	result := map[string]string{"w7.cc/username": sa.Name}
	for key, value := range sa.GetLabels() {
		result[key] = value
	}
	for key, value := range sa.GetAnnotations() {
		if key == "password" || key == "w7.cc/domain-white-list" {
			continue
		}
		result[key] = value
	}
	self.JsonResponseWithoutError(http, result)
}

func (self Auth) DomainWhiteList(http *gin.Context) {
	if helper.IsChildAgent() {
		user, err := userservice.Get(http.Request.Context(), k8s.NewK8sClient().Sdk, http.GetString("username"))
		if err != nil {
			self.JsonResponseWithServerError(http, err)
			return
		}
		whiteList := user.Spec.DomainWhiteList
		if whiteList == nil {
			whiteList = []configv1alpha1.DomainWhiteItem{}
		}
		self.JsonResponseWithoutError(http, whiteList)
		return
	}
	whiteList, err := permissionservice.LoadMainDomainWhiteList(http.Request.Context(), http.GetString("permission_name"))
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	self.JsonResponseWithoutError(http, whiteList)
}

func (self Auth) Login(http *gin.Context) {
	self.login(http, true)
}

func (self Auth) LoginBySign(http *gin.Context) {
	self.login(http, false)
}

func (self Auth) login(http *gin.Context, verifyCaptcha bool) {
	type ParamsValidate struct {
		Username string `form:"username" json:"username" binding:"required"`
		Password string `form:"password" json:"password" binding:"required"`
		Point    string `form:"point" json:"point"`
		Key      string `form:"key" json:"key"`
	}
	loginMethod := "password"
	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}
	if verifyCaptcha && facade.Config.GetBool("captcha.enabled") {
		if params.Point == "" || params.Key == "" {
			err := errors.New("验证码参数缺失")
			auditservice.RecordLoginFailure(http, params.Username, loginMethod, err)
			self.JsonResponseWithError(http, err, 500)
			return
		}
		err := helper.VerifyCaptcha(params.Point, params.Key, true)
		if err != nil {
			err2 := fmt.Errorf("验证码不正确")
			auditservice.RecordLoginFailure(http, params.Username, loginMethod, err2)
			self.JsonResponseWithError(http, err2, 500)
			return
		}
	}

	client := k8s.NewK8sClient()
	u, err := userservice.Login(http.Request.Context(), client.Sdk, params.Username, params.Password)
	if err != nil {
		if k8serrors.IsNotFound(err) {
			err = errors.New("用户不存在")
			auditservice.RecordLoginFailure(http, params.Username, loginMethod, err)
			self.JsonResponseWithError(http, err, 500)
			return
		}
		auditservice.RecordLoginFailure(http, params.Username, loginMethod, err)
		self.JsonResponseWithError(http, err, 500)
		return
	}
	self.dologinUser(client.Sdk, u, http, loginMethod, "")
}

func (self Auth) Register(http *gin.Context) {
	type ParamsValidate struct {
		Username   string `form:"username" json:"username" binding:"required"`
		Password   string `form:"password" json:"password" binding:"required"`
		PolicyName string `form:"policyName" json:"policyName"`
	}
	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}
	sdk := k8s.NewK8sClient().Sdk
	permissionName := params.PolicyName
	if permissionName == "" {
		permissionName = "normal"
	}
	_, err := userservice.Create(http.Request.Context(), sdk, params.Username, params.Password, userservice.Spec{
		UserMode:       "normal",
		Role:           "normal",
		PermissionName: permissionName,
	})
	if err != nil {
		self.JsonResponseWithError(http, err, 500)
		return
	}
	self.JsonSuccessResponse(http)
}

// http://127.0.0.1:9007/k8s/console/oauth?redirect_uri=http://127.0.0.1:9007/k8s/console/login
func (self Auth) ConsoleLogin(http *gin.Context) {
	type ParamsValidate struct {
		Code       string `form:"code" binding:"required"`
		PolicyName string `form:"policyName" json:"policyName"`
	}
	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}
	sdk := k8s.NewK8sClient().Sdk
	w7respo := config.NewW7ConfigRepository(sdk)
	client := console.DefaultClient(false)
	oclient := console.NewOauthClient(client, w7respo)
	accessToken, userInfo, err := oclient.GetUserInfo(params.Code)
	if err != nil {
		auditservice.RecordLoginFailure(http, "", "oauth", err)
		self.JsonResponseWithError(http, err, 500)
		return
	}

	u, err := self.consoleUser(http.Request.Context(), sdk, userInfo, params.PolicyName)
	if err != nil {
		auditservice.RecordLoginFailure(http, strconv.Itoa(userInfo.UserId), "oauth", err)
		self.JsonResponseWithError(http, err, 500)
		return
	}
	_, err = oclient.BindUseAccessToken(u.Name, accessToken)
	if err != nil {
		auditservice.RecordLoginFailure(http, u.Name, "oauth", err)
		self.JsonResponseWithError(http, err, 500)
		return
	}
	self.dologinUser(sdk, u, http, "oauth", "")

}

func (self Auth) consoleUser(ctx context.Context, sdk *k8s.Sdk, userInfo *cloudservice.ResultUserinfo, policyName string) (*userservice.User, error) {
	consoleID := strconv.Itoa(userInfo.UserId)
	if u, err := userservice.GetByConsoleID(ctx, sdk, consoleID); err == nil {
		return self.syncConsoleUser(ctx, sdk, u, consoleID, userInfo)
	} else if !k8serrors.IsNotFound(err) {
		return nil, err
	}

	globalConfig, err := site.GetGlobalMicroAppSetting(ctx, sdk)
	if err != nil {
		return nil, err
	}

	if !globalConfig.Spec.Login.RegistrationEnabled {
		return nil, errors.New("不允许控制台注册")
	}
	permissionName := "normal"

	name := userservice.ThirdPartyName("cloud", consoleID, "")
	nickname, err := userservice.AvailableNickname(ctx, sdk, name, userInfo.Nickname)
	if err != nil {
		return nil, err
	}
	u, err := userservice.CreateWithHash(ctx, sdk, name, userservice.Spec{
		UserMode:       "normal",
		Role:           "normal",
		PermissionName: permissionName,
		Base:           userservice.Base{Login: userservice.BaseLogin{Nickname: nickname}, Info: userservice.BaseInfo{Avatar: userInfo.Avatar}},
		Cloud: &userservice.W7Config{
			UID: consoleID, OpenID: userInfo.OpenId,
			UserInfo: userInfo,
		},
	})
	if k8serrors.IsAlreadyExists(err) {
		u, getErr := userservice.Get(ctx, sdk, name)
		if getErr != nil {
			return nil, getErr
		}
		if u.Spec.CloudUID() != consoleID {
			return nil, errors.New("cloud 用户资源名称冲突")
		}
		return self.syncConsoleUser(ctx, sdk, u, consoleID, userInfo)
	}
	return u, err
}

func (self Auth) syncConsoleUser(ctx context.Context, sdk *k8s.Sdk, u *userservice.User, consoleID string, userInfo *cloudservice.ResultUserinfo) (*userservice.User, error) {
	cloud := u.Spec.Cloud
	if cloud == nil {
		cloud = &userservice.W7Config{}
	}
	cloud.UserInfo = userInfo
	u.Spec.Cloud = cloud
	u.Spec.Cloud.UID = consoleID
	u.Spec.Cloud.OpenID = userInfo.OpenId
	// Keep the local login nickname stable when the passport profile changes.
	return userservice.UpdateSpec(ctx, sdk, u.Name, u.Spec)
}

func (self Auth) dologinUser(sdk *k8s.Sdk, u *userservice.User, http *gin.Context, loginMethod string, ckmName string) {
	seconds := facade.Config.GetInt64("app.login_seconds")
	role := u.Spec.Role
	if role == "" {
		role = u.Spec.UserMode
	}
	token, err := panelauth.Issue(panelauth.Principal{Username: u.Name, PermissionName: u.Spec.PermissionName, Role: role, ConsoleID: u.Spec.CloudUID(), TokenUse: panelauth.TokenUsePanel}, time.Duration(seconds)*time.Second)
	if err != nil {
		auditservice.RecordLoginFailure(http, u.Name, loginMethod, err)
		self.JsonResponseWithError(http, err, 500)
		return
	}
	if helper.IsChildAgent() && loginMethod != "refresh" && loginMethod != "ckm-handoff" {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := syncChildDomainWhiteList(ctx, sdk, u.Name); err != nil {
				slog.Warn("child domain whitelist sync failed", "user", u.Name, "err", err)
			}
		}()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := permissionservice.SyncExclusiveMenus(ctx, sdk); err != nil {
				slog.Warn("child exclusive menus sync failed", "user", u.Name, "err", err)
			}
		}()
	}

	if loginMethod != "ckm-handoff" {
		go func() {
			err := console.RefreshCDTokenUseOpenid(u.Name)
			if err != nil {
				slog.Error("refresh openid error", "err", err)
			}
			// 以来thirdpartyToken 需要前置refreshToken
			if (!helper.IsChildAgent() && u.Spec.Role == "founder") || (helper.IsChildAgent() && u.Name == os.Getenv("K3K_NAME")) {
				go func() {
					if err := console.RegisterLicenseSite(u.Name); err != nil {
						slog.Error("register license site failed", "user", u.Name, "err", err)
					}
				}()
			}
		}()
	}

	rs := service.GetRefreshToken(u.Name, ckmName)
	auditservice.RecordLoginSuccessUser(http, u.Name, loginMethod, u)
	response := gin.H{
		"token":         token,
		"expire":        time.Now().Add(time.Duration(seconds) * time.Second).Unix(),
		"isK3kUser":     false,
		"isClusterUser": false,
		"refreshToken":  rs.Token,
	}
	if id := http.GetString("login_auth_request_id"); id != "" {
		response["authRequestID"] = id
	}
	self.JsonResponseWithoutError(http, response)
}

func syncChildDomainWhiteList(ctx context.Context, sdk *k8s.Sdk, username string) error {
	whiteList, err := permissionservice.FetchMainDomainWhiteList(ctx)
	if err != nil {
		return err
	}
	return userservice.UpdateDomainWhiteList(ctx, sdk, username, whiteList)
}

func (self Auth) RefreshToken2(http *gin.Context) {
	type ParamsValidate struct {
		Token string `form:"refreshToken" binding:"required"`
	}
	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}
	userName, cvmName, err := service.FindUsernameByToken(params.Token)
	if err != nil {
		self.JsonResponseWithError(http, err, 500)
		return
	}
	sdk := k8s.NewK8sClient().Sdk
	u, err := userservice.Get(http.Request.Context(), sdk, userName)
	if err != nil {
		self.JsonResponseWithError(http, err, 500)
		return
	}
	self.dologinUser(sdk, u, http, "refresh", cvmName)
}

func (self Auth) InitUser(http *gin.Context) {

	releaseName := facade.Config.GetString("app.helm_release_name")
	type ParamsValidate struct {
		Username string `form:"username" json:"username" binding:"required"`
		Password string `form:"password" json:"password" binding:"required"`
	}

	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}
	configMapName := releaseName + "-init-user"
	client := k8s.NewK8sClient()
	_, err := client.ClientSet.CoreV1().ConfigMaps(client.GetNamespace()).Get(http, configMapName, v1.GetOptions{})
	if err != nil {
		self.JsonResponseWithError(http, errors.New("已经初始化过用户"), 500)
		return
	}
	_, err = userservice.Create(http.Request.Context(), client.Sdk, params.Username, params.Password, userservice.Spec{
		UserMode:       "founder",
		Role:           "founder",
		PermissionName: "founder",
		Features: configv1alpha1.PermissionFeatures{
			Debug:      true,
			Webshell:   true,
			Fileeditor: true,
		},
	})
	if err != nil && !k8serrors.IsAlreadyExists(err) {
		self.JsonResponseWithError(http, errors.New("初始化用户失败"), 500)
		return
	}
	client.ClientSet.CoreV1().ConfigMaps(client.GetNamespace()).Delete(http, configMapName, metav1.DeleteOptions{})
	self.JsonSuccessResponse(http)

}

/*
*
获取用户信息
*/

/*
*
重置密码功能
*/
func (self Auth) ResetPassword(http *gin.Context) {

	type ParamsValidate struct {
		Username    string `form:"username" json:"username" binding:"required"`
		Password    string `form:"password" json:"password" binding:"required"`
		NewPassword string `form:"newPassword" json:"newPassword" binding:"required"`
	}

	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}
	sdk := k8s.NewK8sClient() //全局用户sdk

	// username := client.GetServiceAccountName()

	loginUser, err := userservice.Login(http.Request.Context(), sdk.Sdk, params.Username, params.Password)
	if err != nil {
		self.JsonResponseWithError(http, fmt.Errorf("原始用户密码错误"), 500)
		return
	}
	err = userservice.ResetPassword(http.Request.Context(), sdk.Sdk, loginUser.Name, params.NewPassword)
	if err != nil {
		self.JsonResponseWithError(http, err, 500)
		return
	}
	self.JsonResponseWithoutError(http, map[string]string{})
}

func (self Auth) ResetPasswordCurrent(http *gin.Context) {

	type ParamsValidate struct {
		Password    string `form:"password" json:"password"`
		NewPassword string `form:"newPassword" json:"newPassword" binding:"required"`
	}

	params := ParamsValidate{}
	if !self.Validate(http, &params) {
		return
	}
	sdk := k8s.NewK8sClient() //全局用户sdk
	userName := http.GetString("username")
	if userName == "" {
		token := http.MustGet("k8s_token").(string)
		k8sToken := k8s.NewK8sToken(token)
		var err error
		userName, err = k8sToken.GetUserName()
		if err != nil {
			self.JsonResponseWithError(http, err, 500)
			return
		}
	}
	if userName == "" {
		self.JsonResponseWithError(http, fmt.Errorf("用户不存在"), 500)
		return
	}
	// username := client.GetServiceAccountName()
	u, err := userservice.Get(http.Request.Context(), sdk.Sdk, userName)
	if err != nil {
		self.JsonResponseWithError(http, err, 500)
		return
	}
	if u.Spec.Base.PasswordHash != "" {
		_, err := userservice.Login(http.Request.Context(), sdk.Sdk, userName, params.Password)
		if err != nil {
			self.JsonResponseWithError(http, fmt.Errorf("原始用户密码错误"), 500)
			return
		}
	}

	err = userservice.ResetPassword(http.Request.Context(), sdk.Sdk, userName, params.NewPassword)
	if err != nil {
		self.JsonResponseWithError(http, err, 500)
		return
	}
	self.JsonResponseWithoutError(http, map[string]string{})
}
