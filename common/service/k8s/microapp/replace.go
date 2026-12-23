package microapp

import (
	"context"
	"log/slog"
	"strings"

	"github.com/go-resty/resty/v2"
	"github.com/w7panel/w7panel/common/service/console"
	"github.com/w7panel/w7panel/common/service/k8s/user/k3k"
	k3ktypes "github.com/w7panel/w7panel/common/service/k8s/user/k3k/types"
	"github.com/w7panel/w7panel/common/service/oidc"
	microapp "github.com/w7panel/w7panel/k8s/pkg/apis/microapp/v1alpha1"
	"github.com/zitadel/oidc/v3/pkg/op"
)

const microAppTokenIssuer = "http://w7panel-offline.default.svc.cluster.local:8000/panel-api/v1/oidc"

type MicroAppReplace struct {
	*k3ktypes.K3kUser
}

func NewMicroAppReplace(token string) (*MicroAppReplace, error) {
	k3kuser, err := k3k.TokenToK3kUser(token)
	if err != nil {
		return nil, err
	}
	return &MicroAppReplace{
		K3kUser: k3kuser,
	}, nil
}

/*
*
appid

userid

openid

nickname

role

is_installer

access_token
*/
func (m *MicroAppReplace) Replace(ctx context.Context, data map[string]string, role string, microapp *microapp.MicroApp) map[string]string {
	result := map[string]string{}
	requireAccessToken := false
	requireCloudAccessToken := false
	for _, v := range data {
		if strings.Contains(v, "${system.access_token}") {
			requireAccessToken = true
		}
		if strings.Contains(v, "${system.cloud_accesstoken}") {
			requireCloudAccessToken = true
		}
	}
	accessToken := ""
	if requireAccessToken {
		token, err := m.GetAccessToken(ctx)
		if err != nil {
			return result
		}
		accessToken = token
	}
	cloudAccToken := ""
	if requireCloudAccessToken {
		token, err := GetCloudAccessToken(m.GetConsoleOpenId())
		if err != nil {
			slog.Error("GetCloudAccessToken", "err", err)
		}
		cloudAccToken = token
	}
	for k, v := range data {
		newVal := v
		newVal = strings.ReplaceAll(newVal, "${system.group}", microapp.Labels[resourceGroupLabel])
		newVal = strings.ReplaceAll(newVal, "${system.userid}", m.Name)
		newVal = strings.ReplaceAll(newVal, "${system.openid}", m.GetConsoleOpenId())
		newVal = strings.ReplaceAll(newVal, "${system.nickname}", m.GetNickName())
		newVal = strings.ReplaceAll(newVal, "${system.role}", role)
		newVal = strings.ReplaceAll(newVal, "${system.url}", microapp.RoleServerUrl(role))
		// newVal = strings.ReplaceAll(newVal, "${system.installer}", m.Name)
		newVal = strings.ReplaceAll(newVal, "${system.access_token}", accessToken)
		newVal = strings.ReplaceAll(newVal, "${system.cloud_uid}", m.GetConsoleId())
		newVal = strings.ReplaceAll(newVal, "${system.cloud_accesstoken}", cloudAccToken)
		result[k] = newVal
	}
	return result
}

// frontpros 前端js获取 issuer默认是外网地址 制品库获取用户信息走的内网导致issuer不一致
// 改为强制内网地址先
// GetAccessToken creates an OIDC access token for the current micro-app user.
func (m *MicroAppReplace) GetAccessToken(ctx context.Context) (string, error) {
	server, err := oidc.GetServer()
	if err != nil {
		return "", err
	}
	return server.CreateDefaultAccessToken(op.ContextWithIssuer(ctx, microAppTokenIssuer), m.Name)
}

func GetCloudAccessToken(openId string) (string, error) {
	return console.GetCachedCloudAccessToken(openId)
}

// SetCloudAccessTokenHeader adds the cloud credential required by ZPK requests.
// Invalid or incomplete panel tokens are ignored to preserve public ZPK access.
func SetCloudAccessTokenHeader(req *resty.Request, panelToken string) {
	if req == nil || panelToken == "" {
		slog.Error("req nil or panelToken nil", "panelToken", panelToken)
		return
	}
	replace, err := NewMicroAppReplace(panelToken)
	if err != nil || replace.GetConsoleOpenId() == "" {
		slog.Error("replace err", "err", err, "panelToken", panelToken)
		return
	}
	cloudAccessToken, err := GetCloudAccessToken(replace.GetConsoleOpenId())
	if err != nil {
		slog.Error("GetCloudAccessToken err", "err", err, "panelToken", panelToken)
		return
	}
	req.SetHeader("X-Cloud-AccessToken", cloudAccessToken)
}
