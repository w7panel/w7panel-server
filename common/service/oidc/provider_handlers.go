package oidc

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/w7panel/w7panel/common/service/console"
	"github.com/w7panel/w7panel/common/service/k8s"
	k3ktypes "github.com/w7panel/w7panel/common/service/k8s/user/k3k/types"
	userservice "github.com/w7panel/w7panel/common/service/user"
	zitadeloidc "github.com/zitadel/oidc/v3/pkg/oidc"
	"github.com/zitadel/oidc/v3/pkg/op"
)

func (s *Server) GetClientByClientID(_ context.Context, clientID string) (op.Client, error) {
	client, ok := s.findClient(clientID)
	if !ok {
		return nil, errors.New("client not found")
	}
	return s.newOIDCClient(client), nil
}

func (s *Server) AuthorizeClientIDSecret(_ context.Context, clientID, clientSecret string) error {
	client, ok := s.findClient(clientID)
	if !ok {
		return errors.New("client not found")
	}
	switch client.TokenEndpointAuthMode {
	case "none":
		if clientSecret != "" {
			return errors.New("invalid secret")
		}
	case "client_secret_basic", "client_secret_post":
		if client.ClientSecret == "" || client.ClientSecret != clientSecret {
			return errors.New("invalid secret")
		}
	default:
		return errors.New("invalid auth method")
	}
	return nil
}

func (s *Server) SetUserinfoFromScopes(context.Context, *zitadeloidc.UserInfo, string, string, []string) error {
	return nil
}

func (s *Server) SetUserinfoFromRequest(_ context.Context, userinfo *zitadeloidc.UserInfo, token op.IDTokenRequest, scopes []string) error {
	return s.setUserinfo(userinfo, token.GetSubject(), scopes)
}

func (s *Server) SetUserinfoFromToken(_ context.Context, userinfo *zitadeloidc.UserInfo, tokenID, subject, _ string) error {
	s.tokenMu.Lock()
	token, ok := s.accessTokens[tokenID]
	s.tokenMu.Unlock()
	if !ok || token.Expiration.Before(time.Now()) {
		return errors.New("token is invalid or has expired")
	}
	return s.setUserinfo(userinfo, subject, token.Scopes)
}

func (s *Server) SetIntrospectionFromToken(_ context.Context, introspection *zitadeloidc.IntrospectionResponse, tokenID, subject, clientID string) error {
	s.tokenMu.Lock()
	token, ok := s.accessTokens[tokenID]
	s.tokenMu.Unlock()
	if !ok || token.Expiration.Before(time.Now()) {
		return errors.New("token is invalid or expired")
	}
	validAudience := false
	for _, aud := range token.Audience {
		if aud == clientID {
			validAudience = true
			break
		}
	}
	if !validAudience {
		return errors.New("token is not valid for this client")
	}
	introspection.Expiration = zitadeloidc.FromTime(token.Expiration)
	introspection.Scope = token.Scopes
	introspection.ClientID = token.ApplicationID
	userInfo := new(zitadeloidc.UserInfo)
	if err := s.setUserinfo(userInfo, subject, token.Scopes); err != nil {
		return err
	}
	introspection.SetUserInfo(userInfo)
	return nil
}

func (s *Server) GetPrivateClaimsFromScopes(_ context.Context, userID, clientID string, scopes []string) (map[string]any, error) {
	claims := map[string]any{
		"username":  userID,
		"client_id": clientID,
		"scopes":    scopes,
	}
	return claims, nil
}

func (s *Server) GetKeyByIDAndClientID(_ context.Context, _ string, _ string) (*jose.JSONWebKey, error) {
	return nil, errors.New("private_key_jwt not supported")
}

func (s *Server) ValidateJWTProfileScopes(_ context.Context, _ string, scopes []string) ([]string, error) {
	return scopes, nil
}

func (s *Server) Health(context.Context) error {
	return nil
}

func (s *Server) setUserinfo(userinfo *zitadeloidc.UserInfo, subject string, scopes []string) error {
	started := time.Now()
	for _, scope := range scopes {
		switch scope {
		case zitadeloidc.ScopeOpenID:
			userinfo.Subject = subject
		case zitadeloidc.ScopeProfile:
			userinfo.PreferredUsername = subject
			userinfo.Name = subject
		}
	}
	if userinfo.Subject == "" {
		userinfo.Subject = subject
	}
	lookupUser := s.lookupUser
	if lookupUser == nil {
		lookupUser = lookupK3kUser
	}
	k3kuser, err := lookupUser(context.Background(), userinfo.Subject)
	slog.Info("oidc token user loaded", "elapsed", time.Since(started), "err", err)
	if err != nil {
		return err
	}
	for _, scope := range scopes {
		switch scope {
		case zitadeloidc.ScopeProfile:
			userinfo.Nickname = k3kuser.Spec.Base.Login.Nickname
			userinfo.Picture = k3kuser.Spec.Base.Info.Avatar
		case zitadeloidc.ScopePhone:
			userinfo.PhoneNumber = k3kuser.Spec.Base.Login.Phone
			if identity := k3kuser.Spec.OIDC; identity != nil && identity.UserInfo != nil {
				userinfo.PhoneNumberVerified = zitadeloidc.Bool(identity.UserInfo.PhoneNumberVerified && identity.UserInfo.PhoneNumber == userinfo.PhoneNumber)
			}
		case zitadeloidc.ScopeEmail:
			if identity := k3kuser.Spec.OIDC; identity != nil && identity.UserInfo != nil {
				userinfo.Email = identity.UserInfo.Email
				userinfo.EmailVerified = zitadeloidc.Bool(identity.UserInfo.EmailVerified)
			}
		}
	}
	openId := k3kuser.GetConsoleOpenId()
	userinfo.PreferredUsername = k3kuser.Name
	userinfo.AppendClaims("namespace", k3kuser.GetK3kNamespace())
	userinfo.AppendClaims("role", k3kuser.GetRole())
	userinfo.AppendClaims("is_founder", k3kuser.IsFounder())
	userinfo.AppendClaims("cloud_uid", k3kuser.GetConsoleId())
	userinfo.AppendClaims("cloud_openid", k3kuser.GetConsoleOpenId())
	// userinfo.AppendClaims("nick_name", k3kuser.GetNickName())
	userinfo.AppendClaims("cloud_nickname", k3kuser.GetNickName())
	if openId != "" {
		result, err := console.GetCachedCloudAccessToken(openId)
		slog.Info("oidc token cloud access token loaded", "elapsed", time.Since(started), "err", err)
		if err != nil {
			slog.Warn("failed to get passport token")
		} else {
			userinfo.AppendClaims("cloud_accesstoken", result)
		}

	}

	return nil
}

func lookupK3kUser(ctx context.Context, subject string) (*k3ktypes.K3kUser, error) {
	sdk := k8s.NewK8sClient().Sdk
	u, err := userservice.Get(ctx, sdk, subject)
	if err != nil {
		return nil, err
	}
	return k3ktypes.NewK3kUser(u.ToTyped()), nil
}
