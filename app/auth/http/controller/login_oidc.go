package controller

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/k8s"
	loginconfig "github.com/w7panel/w7panel/common/service/k8s/loginconfig"
	"github.com/w7panel/w7panel/common/service/k8s/site"
	userservice "github.com/w7panel/w7panel/common/service/user"
	"github.com/we7coreteam/w7-rangine-go/v2/src/http/controller"
	"github.com/zitadel/oidc/v3/pkg/client/rp"
	zitadeloidc "github.com/zitadel/oidc/v3/pkg/oidc"
	"golang.org/x/oauth2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

const oidcLoginStateCookie = "w7panel_oidc_login_state"

type oidcLoginState struct {
	nonce, verifier string
	authRequestID   string
	expiresAt       time.Time
}

var oidcLoginStates = struct {
	sync.Mutex
	values map[string]oidcLoginState
}{values: map[string]oidcLoginState{}}

type LoginOIDC struct{ controller.Abstract }

func (LoginOIDC) Start(ctx *gin.Context) {
	if helper.IsChildAgent() && os.Getenv("CKM_PANEL_HANDOFF_KEY") != "" {
		oidcLoginError(ctx, errors.New("请从 CKM 登录子面板"))
		return
	}
	if !helper.IsChildAgent() {
		oidcLoginError(ctx, errors.New("OIDC 登录仅支持子集群"))
		return
	}
	relyingParty, err := oidcLoginProvider(ctx, "")
	if err != nil {
		oidcLoginError(ctx, err)
		return
	}
	state, err := oidcRandomValue()
	if err != nil {
		oidcLoginError(ctx, err)
		return
	}
	nonce, err := oidcRandomValue()
	if err != nil {
		oidcLoginError(ctx, err)
		return
	}
	verifier, err := oidcRandomValue()
	if err != nil {
		oidcLoginError(ctx, err)
		return
	}
	oidcLoginStates.Lock()
	for key, item := range oidcLoginStates.values {
		if time.Now().After(item.expiresAt) {
			delete(oidcLoginStates.values, key)
		}
	}
	oidcLoginStates.values[state] = oidcLoginState{nonce: nonce, verifier: verifier, authRequestID: ctx.Query("authRequestID"), expiresAt: time.Now().Add(5 * time.Minute)}
	oidcLoginStates.Unlock()
	ctx.SetCookie(oidcLoginStateCookie, state, 300, "/", "", oidcSecure(ctx), true)
	ctx.Redirect(http.StatusFound, rp.AuthURL(state, relyingParty,
		rp.WithCodeChallenge(zitadeloidc.NewSHACodeChallenge(verifier)),
		func() []oauth2.AuthCodeOption { return []oauth2.AuthCodeOption{oauth2.SetAuthURLParam("nonce", nonce)} },
	))
}

func (LoginOIDC) Callback(ctx *gin.Context) {
	started := time.Now()
	if helper.IsChildAgent() && os.Getenv("CKM_PANEL_HANDOFF_KEY") != "" {
		ctx.JSON(http.StatusForbidden, gin.H{"error": "请从 CKM 登录子面板"})
		return
	}
	if !helper.IsChildAgent() {
		oidcLoginError(ctx, errors.New("OIDC 登录仅支持子集群"))
		return
	}
	params := struct {
		Code  string `json:"code" binding:"required"`
		State string `json:"state" binding:"required"`
		Error string `json:"error"`
	}{}
	if err := ctx.ShouldBindJSON(&params); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"code": http.StatusBadRequest, "error": "OIDC 回调参数无效"})
		return
	}
	state, err := ctx.Cookie(oidcLoginStateCookie)
	if err != nil || state == "" || state != params.State {
		ctx.JSON(http.StatusUnauthorized, gin.H{"code": http.StatusUnauthorized, "error": "OIDC 登录状态无效或已过期"})
		return
	}
	oidcLoginStates.Lock()
	loginState, ok := oidcLoginStates.values[state]
	delete(oidcLoginStates.values, state)
	oidcLoginStates.Unlock()
	ctx.SetCookie(oidcLoginStateCookie, "", -1, "/", "", oidcSecure(ctx), true)
	if !ok || time.Now().After(loginState.expiresAt) {
		ctx.JSON(http.StatusUnauthorized, gin.H{"code": http.StatusUnauthorized, "error": "OIDC 登录状态无效或已过期"})
		return
	}
	if params.Error != "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"code": http.StatusBadRequest, "error": params.Error})
		return
	}
	relyingParty, err := oidcLoginProvider(ctx, loginState.nonce)
	slog.Info("oidc callback provider ready", "elapsed", time.Since(started), "err", err)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"code": http.StatusBadRequest, "error": err.Error()})
		return
	}
	tokens, err := rp.CodeExchange[*zitadeloidc.IDTokenClaims](ctx.Request.Context(), params.Code, relyingParty, rp.WithCodeVerifier(loginState.verifier))
	slog.Info("oidc callback code exchanged", "elapsed", time.Since(started), "err", err)
	if err != nil || tokens.IDTokenClaims == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"code": http.StatusUnauthorized, "error": "OIDC 授权码或身份令牌校验失败"})
		return
	}
	username := strings.TrimSpace(tokens.IDTokenClaims.PreferredUsername)
	if username == "" {
		username = strings.TrimSpace(tokens.IDTokenClaims.Subject)
	}
	// A founder authenticates with the root OIDC provider but is not copied to
	// every child panel.  On a child panel the cluster itself is the delegated
	// identity, so bind that login to the tenant user and its normal privilege.
	delegatedUsername := oidcDelegatedUsername(tokens.IDTokenClaims.Claims, helper.IsChildAgent(), os.Getenv("K3K_NAME"))
	delegatedFounder := delegatedUsername != ""
	if delegatedFounder {
		username = delegatedUsername
	}
	if username == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"code": http.StatusUnauthorized, "error": "OIDC 身份令牌缺少用户标识"})
		return
	}
	sdk := k8s.NewK8sClient().Sdk
	var user *userservice.User
	if delegatedFounder {
		user, err = userservice.Get(ctx.Request.Context(), sdk, username)
	} else {
		settings, settingErr := site.GetGlobalMicroAppSetting(ctx.Request.Context(), sdk)
		if settingErr != nil && !apierrors.IsNotFound(settingErr) {
			slog.Error("oidc registration settings load failed", "err", settingErr)
			ctx.JSON(http.StatusInternalServerError, gin.H{"code": http.StatusInternalServerError, "error": "读取 OIDC 注册配置失败"})
			return
		}
		registrationEnabled := settingErr == nil && settings != nil && settings.Spec.Login.RegistrationEnabled
		nickname := strings.TrimSpace(tokens.IDTokenClaims.Nickname)
		if nickname == "" {
			nickname = username
		}
		user, err = userservice.ResolveOIDC(ctx.Request.Context(), sdk, tokens.IDTokenClaims.Issuer, tokens.IDTokenClaims.Subject, username, nickname, registrationEnabled)
	}
	slog.Info("oidc callback user loaded", "elapsed", time.Since(started), "err", err)
	if err != nil {
		oidcUserLoadError(ctx, err, delegatedFounder)
		return
	}
	if !delegatedFounder {
		claims := tokens.IDTokenClaims
		user, err = userservice.SyncOIDCProfile(ctx.Request.Context(), sdk, user, &userservice.OIDCProfile{
			PreferredUsername: claims.PreferredUsername, Name: claims.Name, Email: claims.Email, EmailVerified: bool(claims.EmailVerified),
			PhoneNumber: claims.PhoneNumber, PhoneNumberVerified: bool(claims.PhoneNumberVerified), Picture: claims.Picture,
		})
		if err != nil {
			slog.Error("oidc profile sync failed", "err", err)
			ctx.JSON(http.StatusInternalServerError, gin.H{"code": http.StatusInternalServerError, "error": "同步 OIDC 用户资料失败"})
			return
		}
	}
	ctx.Set("login_auth_request_id", loginState.authRequestID)
	Auth{}.dologinUser(sdk, user, ctx, "oidc", "")
	slog.Info("oidc callback response written", "elapsed", time.Since(started))
}

// Only a founder delegated to a specific child tenant reuses its local account.
func oidcDelegatedUsername(claims map[string]any, child bool, tenant string) string {
	if child && oidcFounder(claims) {
		return strings.TrimSpace(tenant)
	}
	return ""
}

func oidcUserLoadError(ctx *gin.Context, err error, delegatedFounder bool) {
	status, message := http.StatusInternalServerError, "加载或创建 OIDC 用户失败"
	if errors.Is(err, userservice.ErrOIDCRegistrationDisabled) {
		status, message = http.StatusForbidden, userservice.ErrOIDCRegistrationDisabled.Error()
	} else if delegatedFounder && apierrors.IsNotFound(err) {
		status, message = http.StatusForbidden, "当前子面板的用户尚未创建"
	}
	ctx.JSON(status, gin.H{"code": status, "error": message})
}

func oidcFounder(claims map[string]any) bool {
	value, ok := claims["is_founder"]
	if !ok {
		return false
	}
	founder, ok := value.(bool)
	return ok && founder
}

func oidcLoginProvider(ctx *gin.Context, nonce string) (rp.RelyingParty, error) {
	config, err := loginconfig.Get(ctx.Request.Context(), k8s.NewK8sClient().Sdk)
	if err != nil {
		return nil, errors.New("OIDC 登录配置不存在")
	}
	provider, ok := loginconfig.Provider(config, "oidc")
	if !ok || !provider.Enabled || strings.TrimSpace(provider.DiscoveryURL) == "" || strings.TrimSpace(provider.ClientID) == "" {
		return nil, errors.New("OIDC 登录未启用或配置不完整")
	}
	issuer := strings.TrimSuffix(strings.TrimSpace(provider.DiscoveryURL), "/.well-known/openid-configuration")
	if issuer == provider.DiscoveryURL {
		return nil, errors.New("OIDC Discovery URL 格式不正确")
	}
	scopes := provider.Scopes
	if len(scopes) == 0 {
		scopes = []string{"openid", "profile"}
	}
	options := []rp.Option{rp.WithCustomDiscoveryUrl(provider.DiscoveryURL)}
	if nonce != "" {
		options = append(options, rp.WithVerifierOpts(rp.WithNonce(func(_ context.Context) string { return nonce })))
	}
	relyingParty, err := rp.NewRelyingPartyOIDC(ctx.Request.Context(), issuer, provider.ClientID, "", oidcCallbackURL(ctx), scopes, options...)
	return relyingParty, err
}

func oidcCallbackURL(ctx *gin.Context) string {
	scheme := "http"
	if oidcSecure(ctx) {
		scheme = "https"
	}
	return scheme + "://" + ctx.Request.Host + "/login/oidc/callback"
}
func oidcSecure(ctx *gin.Context) bool {
	return ctx.Request.TLS != nil || strings.EqualFold(ctx.GetHeader("X-Forwarded-Proto"), "https")
}
func oidcRandomValue() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
func oidcLoginError(ctx *gin.Context, err error) {
	ctx.Redirect(http.StatusFound, "/login?oidc_error="+url.QueryEscape(err.Error()))
}
