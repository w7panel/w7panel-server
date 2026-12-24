package webhook

import (
	"encoding/json"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	rootCAInjectionAnnotation   = "app.w7panel.com/inject-root-ca"
	rootCABundleImageAnnotation = "app.w7panel.com/root-ca-bundle-image"
)

func TestHandlePodInjectsRootCAOutsideDefaultNamespace(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "demo",
			Namespace:   "tenant-a",
			Annotations: map[string]string{rootCAInjectionAnnotation: "true"},
		},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "iptables", Image: "example.invalid/init"}},
			Containers:     []corev1.Container{{Name: "app", Image: "example.invalid/app"}},
		},
	}
	raw, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	mutator := NewResourceMutator(nil, nil)
	response := mutator.handlePod(t.Context(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Namespace: "tenant-a",
		Object:    runtime.RawExtension{Raw: raw},
	}})
	if !response.Allowed {
		t.Fatalf("admission denied: %#v", response.Result)
	}
	patch, err := json.Marshal(response.Patches)
	if err != nil {
		t.Fatal(err)
	}
	patchText := string(patch)
	for _, expected := range []string{
		rootCASourceVolumeName,
		rootCABundleVolumeName,
		rootCABundleInitContainerName,
		rootCASourceMountPath,
		rootCAMountPath,
		rootCAFileName,
		"SSL_CERT_FILE",
		"SSL_CERT_DIR",
		"CURL_CA_BUNDLE",
		"REQUESTS_CA_BUNDLE",
		"NODE_EXTRA_CA_CERTS",
	} {
		if !strings.Contains(patchText, expected) {
			t.Fatalf("admission patch does not contain %q: %s", expected, patchText)
		}
	}
}

func TestInjectRootCA(t *testing.T) {
	t.Setenv("IMAGE_REPO", "zpk.example/w7panel")
	t.Setenv("HELM_VERSION", "v8")
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{rootCAInjectionAnnotation: "true"}},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "init"}},
			Containers:     []corev1.Container{{Name: "app"}},
		},
	}

	if !isRootCAInjectionEnabled(pod) {
		t.Fatal("expected root CA injection annotation to be enabled")
	}
	if !injectRootCA(pod) {
		t.Fatal("expected root CA injection to modify pod")
	}
	if len(pod.Spec.Volumes) != 2 {
		t.Fatalf("injected volumes = %#v, want source and bundle volumes", pod.Spec.Volumes)
	}
	sourceVolume := findVolume(pod.Spec.Volumes, rootCASourceVolumeName)
	if sourceVolume == nil || sourceVolume.CSI == nil {
		t.Fatalf("CSI source volume was not injected: %#v", pod.Spec.Volumes)
	}
	attributes := sourceVolume.CSI.VolumeAttributes
	if got := attributes["csi.cert-manager.io/issuer-name"]; got != rootCAIssuerName {
		t.Fatalf("issuer name = %q, want %q", got, rootCAIssuerName)
	}
	if got := attributes["csi.cert-manager.io/ca-file"]; got != rootCAFileName {
		t.Fatalf("CA file = %q, want %q", got, rootCAFileName)
	}
	bundleVolume := findVolume(pod.Spec.Volumes, rootCABundleVolumeName)
	if bundleVolume == nil || bundleVolume.EmptyDir == nil {
		t.Fatalf("bundle emptyDir volume was not injected: %#v", pod.Spec.Volumes)
	}
	if len(pod.Spec.InitContainers) != 2 || pod.Spec.InitContainers[0].Name != rootCABundleInitContainerName {
		t.Fatalf("bundle init container must run first: %#v", pod.Spec.InitContainers)
	}
	assertRootCABundleInitContainer(t, pod.Spec.InitContainers[0], "zpk.example/w7panel:v8")
	assertRootCAMounted(t, pod.Spec.InitContainers[1])
	assertRootCAMounted(t, pod.Spec.Containers[0])

	if injectRootCA(pod) {
		t.Fatal("expected repeated root CA injection to be a no-op")
	}
}

func TestInjectRootCAUsesPanelImageForBundle(t *testing.T) {
	t.Setenv("IMAGE_REPO", "zpk.example/w7panel")
	t.Setenv("HELM_VERSION", "v9")
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{
		{Name: "app", Image: "example.invalid/app"},
		{Name: "unrelated-sidecar", Image: "example.invalid/sidecar"},
	}}}

	if !injectRootCA(pod) {
		t.Fatal("expected root CA injection to modify pod")
	}
	assertRootCABundleInitContainer(t, pod.Spec.InitContainers[0], "zpk.example/w7panel:v9")
}

func TestInjectRootCAAllowsBundleImageOverride(t *testing.T) {
	const bundleImage = "zpk.example/ca-bundle:v2"
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{rootCABundleImageAnnotation: bundleImage}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
	}

	if !injectRootCA(pod) {
		t.Fatal("expected root CA injection to modify pod")
	}
	assertRootCABundleInitContainer(t, pod.Spec.InitContainers[0], bundleImage)
}

func TestInjectRootCADoesNotChangeExistingSSLCertDir(t *testing.T) {
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{
		Name: "app",
		Env:  []corev1.EnvVar{{Name: "SSL_CERT_DIR", Value: "/custom/certs"}},
	}}}}

	if !injectRootCA(pod) {
		t.Fatal("expected root CA injection to modify pod")
	}
	if got := envValue(pod.Spec.Containers[0], "SSL_CERT_DIR"); got != "/custom/certs" {
		t.Fatalf("SSL_CERT_DIR = %q", got)
	}
	if got := envValue(pod.Spec.Containers[0], "SSL_CERT_FILE"); got != rootCAMountPath {
		t.Fatalf("SSL_CERT_FILE = %q, want %q", got, rootCAMountPath)
	}
}

func TestInjectRootCAReplacesExistingSSLCertFile(t *testing.T) {
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{
		Name: "app",
		Env:  []corev1.EnvVar{{Name: "SSL_CERT_FILE", Value: "/old/ca.crt"}},
	}}}}

	if !injectRootCA(pod) {
		t.Fatal("expected root CA injection to modify pod")
	}
	if got := envValue(pod.Spec.Containers[0], "SSL_CERT_FILE"); got != rootCAMountPath {
		t.Fatalf("SSL_CERT_FILE = %q, want %q", got, rootCAMountPath)
	}
}

func TestInjectRootCAReplacesRuntimeCAEnvironmentVariables(t *testing.T) {
	for _, name := range rootCAEnvironmentVariables {
		t.Run(name, func(t *testing.T) {
			pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "app",
				Env: []corev1.EnvVar{{
					Name: name,
					ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: "old-ca"},
						Key:                  "path",
					}},
				}},
			}}}}

			if !injectRootCA(pod) {
				t.Fatal("expected root CA injection to modify pod")
			}
			env := findEnv(pod.Spec.Containers[0], name)
			if env == nil || env.Value != rootCAMountPath || env.ValueFrom != nil {
				t.Fatalf("%s = %#v, want literal %q", name, env, rootCAMountPath)
			}
		})
	}
}

func assertRootCAMounted(t *testing.T, container corev1.Container) {
	t.Helper()
	if len(container.VolumeMounts) != 1 {
		t.Fatalf("container %s volume mounts = %#v", container.Name, container.VolumeMounts)
	}
	mount := container.VolumeMounts[0]
	if mount.Name != rootCABundleVolumeName || mount.MountPath != rootCAMountPath || mount.SubPath != rootCAFileName || !mount.ReadOnly {
		t.Fatalf("container %s root CA mount = %#v", container.Name, mount)
	}
	if got := envValue(container, "SSL_CERT_DIR"); got != rootCASSLCertDir {
		t.Fatalf("container %s SSL_CERT_DIR = %q, want %q", container.Name, got, rootCASSLCertDir)
	}
	for _, name := range rootCAEnvironmentVariables {
		if got := envValue(container, name); got != rootCAMountPath {
			t.Fatalf("container %s %s = %q, want %q", container.Name, name, got, rootCAMountPath)
		}
	}
}

func assertRootCABundleInitContainer(t *testing.T, container corev1.Container, image string) {
	t.Helper()
	if container.Name != rootCABundleInitContainerName || container.Image != image {
		t.Fatalf("bundle init container = %#v, want image %q", container, image)
	}
	if len(container.Command) != 3 || !strings.Contains(container.Command[2], "/etc/ssl/certs/ca-certificates.crt") ||
		!strings.Contains(container.Command[2], rootCASourceMountPath) || !strings.Contains(container.Command[2], rootCAMountPath) {
		t.Fatalf("bundle init command does not merge system and injected CA: %#v", container.Command)
	}
	if len(container.VolumeMounts) != 2 {
		t.Fatalf("bundle init mounts = %#v", container.VolumeMounts)
	}
	if container.SecurityContext == nil {
		t.Fatal("bundle init security context is required")
	}
	if container.SecurityContext.RunAsUser != nil || container.SecurityContext.RunAsGroup != nil ||
		container.SecurityContext.RunAsNonRoot != nil {
		t.Fatalf("bundle init must not force a user or group: %#v", container.SecurityContext)
	}
}

func findVolume(volumes []corev1.Volume, name string) *corev1.Volume {
	for i := range volumes {
		if volumes[i].Name == name {
			return &volumes[i]
		}
	}
	return nil
}

func envValue(container corev1.Container, name string) string {
	env := findEnv(container, name)
	if env != nil {
		return env.Value
	}
	return ""
}

func findEnv(container corev1.Container, name string) *corev1.EnvVar {
	for _, env := range container.Env {
		if env.Name == name {
			return &env
		}
	}
	return nil
}

func TestInjectRootCAReadsLegacyPodUnlessOverridden(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"w7.cc/inject-root-ca": "true"}}}
	if !isRootCAInjectionEnabled(pod) {
		t.Fatal("old templates must still enable root CA injection")
	}
	pod.Annotations[rootCAInjectionAnnotation] = "false"
	if isRootCAInjectionEnabled(pod) {
		t.Fatal("explicit current CA annotations must win")
	}
}
