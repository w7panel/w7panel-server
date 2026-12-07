package v1alpha1

import (
	"crypto/sha256"
	"encoding/hex"

	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	LoginNicknameLabel = "w7panel.com/nickname"
	LoginPhoneLabel    = "w7panel.com/phone"
	LoginIndexLabel    = "w7panel.com/login-index"
	LoginIndexVersion  = "1"
)

// LoginLabelValue keeps label-safe identifiers readable, encoding other values
// as a stable index. Callers must verify the actual login identifier after lookup.
func LoginLabelValue(value string) string {
	if len(validation.IsValidLabelValue(value)) == 0 {
		return value
	}
	digest := sha256.Sum256([]byte(value))
	return "sha256-" + hex.EncodeToString(digest[:24])
}

func (login UserLogin) Labels() map[string]string {
	result := map[string]string{LoginIndexLabel: LoginIndexVersion}
	if login.Nickname != "" {
		result[LoginNicknameLabel] = LoginLabelValue(login.Nickname)
	}
	if login.Phone != "" {
		result[LoginPhoneLabel] = LoginLabelValue(login.Phone)
	}
	return result
}
