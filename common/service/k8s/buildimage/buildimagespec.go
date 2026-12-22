package buildimage

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/containerd/nerdctl/v2/pkg/referenceutil"
	"github.com/w7panel/w7panel/common/helper"
	corev1 "k8s.io/api/core/v1"
)

const (
	defaultDomain                   = "registry.local.w7.cc"
	registryServiceAccountTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"
)

type Source struct {
	DownloadURL    string `json:"downloadUrl"`
	DockerfilePath string `json:"dockerfilePath"`
	DockerContext  string `json:"dockerContext,omitempty"`
}
type TargetImage struct {
	Address string `json:"address"`
	Auth    Auth   `json:"auth"`
}
type Auth struct {
	Username string `json:"username"`
	Password string `json:"password"`
}
type BuildImageSpec struct {
	TaskID             string      `json:"taskId,omitempty"`
	Namespace          string      `json:"namespace,omitempty"`
	ServiceAccountName string      `json:"serviceAccountName,omitempty"`
	Source             Source      `json:"source"`
	TargetImage        TargetImage `json:"targetImage"`
	NotifyURL          string      `json:"notifyUrl,omitempty"`
}

func (b *BuildImageSpec) GetBuildJobName() string {
	buildJobName := "zpk-" + strings.ToLower(helper.RandomString(10))
	if b.TaskID != "" {
		buildJobName = b.TaskID
	}
	return buildJobName
}
func (b *BuildImageSpec) GetPushDomain() string {
	ref, err := referenceutil.Parse(b.TargetImage.Address)
	if err != nil {
		return ""
	}
	return ref.Domain

}

// 实际推送地址
func (b *BuildImageSpec) GetRealPushImage(panelDomain string) string {
	if b.IsPushToDefault() {
		return strings.ReplaceAll(b.TargetImage.Address, "registry.local.w7.cc", panelDomain)
	}
	return b.TargetImage.Address
}

func (b *BuildImageSpec) IsPushToDefault() bool {
	ref, err := referenceutil.Parse(b.TargetImage.Address)
	if err != nil {
		return false
	}
	if ref.Domain == "registry.local.w7.cc" {
		return true
	}
	return false
}
func (m *BuildImageSpec) GetDockerFilePath() string {

	if m.Source.DockerfilePath == "" {
		m.Source.DockerfilePath = "./Dockerfile"
	}
	if strings.HasPrefix(m.Source.DockerContext, "/workspace") {
		return m.Source.DockerfilePath
	}
	return filepath.Clean(filepath.Join("/workspace", m.Source.DockerfilePath))
}
func (m *BuildImageSpec) GetBuildContext() string {

	if m.Source.DockerContext == "" {
		return filepath.Dir(m.GetDockerFilePath())
	}
	if m.Source.DockerContext == "." {
		return "/workspace/"
	}
	if m.Source.DockerContext != "" {
		if strings.HasPrefix(m.Source.DockerContext, "/workspace") {
			return m.Source.DockerContext
		}
		return filepath.Join("/workspace", m.Source.DockerContext)
	}
	return "/workspace/"
}
func (m *BuildImageSpec) GetInsecure() string {
	if m.IsPushToDefault() {
		return "--insecure --insecure-pull"
	}
	return ""
}
func (d *BuildImageSpec) ToMap() map[string]string {

	return map[string]string{
		"USER_AGENT":  "release",
		"DOCKER_AUTH": d.GetAuthJsonString(),
		// "PUSH_IMAGE":            d.GetRealPushImage(),
		"INSECURE":              d.GetInsecure(),
		"DOWNLOAD_URL":          d.Source.DownloadURL,
		"NOTIFY_COMPLETION_URL": d.NotifyURL,
		"NOTIFY_FAILED_URL":     d.NotifyURL,
		"CURL_CA_BUNDLE":        "/kaniko/ssl/certs/ca-certificates.crt",
		"CONTEXT":               d.GetBuildContext(),
		"DOCKER_FILE":           d.GetDockerFilePath(),
		// "KANIKO_REGISTRY_MAP":   d.registryMap(),
		"EMBED": "false",
	}
}

func (d BuildImageSpec) ToEnv(registryHost string) []corev1.EnvVar {
	var envs []corev1.EnvVar
	for k, v := range d.ToMap() {
		envVar := corev1.EnvVar{Name: k, Value: v}
		envs = append(envs, envVar)
	}
	realPushImage := d.GetRealPushImage(registryHost)
	envs = append(envs, corev1.EnvVar{Name: "PUSH_IMAGE", Value: realPushImage})
	envs = append(envs, corev1.EnvVar{Name: "KANIKO_REGISTRY_MAP", Value: mirrorMapToStr(registryHost)})
	if d.IsPushToDefault() {
		envs = append(envs, corev1.EnvVar{Name: "REGISTRY_SERVICE_ACCOUNT_TOKEN_FILE", Value: registryServiceAccountTokenFile})
	}
	return envs
}

func (d BuildImageSpec) GetAuthJsonString() string {

	auth := fmt.Sprintf("%s:%s", d.TargetImage.Auth.Username, d.TargetImage.Auth.Password)
	base64_encode := func(s string) string {
		return base64.StdEncoding.EncodeToString([]byte(s))
	}
	host := d.GetPushDomain()
	jsonVal := map[string]interface{}{
		"auths": map[string]interface{}{
			host: map[string]interface{}{
				"auth": base64_encode(auth),
			},
		},
	}
	result, err := json.Marshal(jsonVal)
	if err != nil {
		return ""
	}
	return string(result)
}
