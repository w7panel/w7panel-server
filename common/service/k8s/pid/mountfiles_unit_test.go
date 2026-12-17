package pid

import (
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestParseFileMode(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    int32
		wantErr bool
	}{
		{name: "octal", input: "0644", want: 0o644},
		{name: "three-digit octal", input: "777", want: 0o777},
		{name: "invalid digit", input: "888", wantErr: true},
		{name: "empty", input: "", wantErr: true},
		{name: "invalid", input: "08ab", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseFileMode(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got mode=%d", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("expected %d, got %d", tt.want, got)
			}
		})
	}
}

func TestApplyModeToMountedFileConfigMapItem(t *testing.T) {
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{{
			Name: "app",
			VolumeMounts: []corev1.VolumeMount{{
				Name:      "cfg",
				MountPath: "/etc/app",
			}},
		}},
		Volumes: []corev1.Volume{{
			Name: "cfg",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: "demo"},
					Items: []corev1.KeyToPath{{
						Key:  "app.yaml",
						Path: "config.yaml",
					}},
				},
			},
		}},
	}

	if err := applyModeToMountedFile(podSpec, "", "/etc/app/config.yaml", 0o600); err != nil {
		t.Fatal(err)
	}
	got := podSpec.Volumes[0].ConfigMap.Items[0].Mode
	if got == nil || *got != 0o600 {
		t.Fatalf("expected item mode 0600, got %#v", got)
	}
}

func TestApplyModeToMountedFileContainerSelection(t *testing.T) {
	const filePath = "/shared.conf"
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{
			{Name: "first", VolumeMounts: []corev1.VolumeMount{{Name: "first", MountPath: filePath, SubPath: "config"}}},
			{Name: "second", VolumeMounts: []corev1.VolumeMount{{Name: "second", MountPath: filePath, SubPath: "config"}}},
			{Name: "empty"},
		},
		InitContainers: []corev1.Container{
			{Name: "init", VolumeMounts: []corev1.VolumeMount{{Name: "init", MountPath: filePath, SubPath: "config"}}},
		},
	}
	for _, name := range []string{"first", "second", "init"} {
		podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: "same-configmap"},
				Items: []corev1.KeyToPath{
					{Key: "other", Path: "other"},
					{Key: "config", Path: "config"},
				},
			}},
		})
	}

	tests := []struct {
		name, container, path, wantVolume, wantError string
		shared                                       bool
	}{
		{name: "second container only", container: "second", path: filePath, wantVolume: "second"},
		{name: "init container only", container: "init", path: filePath, wantVolume: "init"},
		{name: "unknown container", container: "missing", path: filePath, wantError: `container "missing" not found`},
		{name: "no fallback to other containers", container: "empty", path: filePath, wantError: `没有挂载在容器 "empty" 中`},
		{name: "path not in selected container", container: "second", path: "/elsewhere.conf", wantError: `没有挂载在容器 "second" 中`},
		{name: "legacy distinct targets", path: filePath, wantError: "specify containerName"},
		{name: "legacy shared target", path: filePath, shared: true, wantVolume: "first"},
		{name: "explicit shared target", container: "second", path: filePath, shared: true, wantVolume: "first"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := podSpec.DeepCopy()
			if tt.shared {
				spec.Containers[1].VolumeMounts[0].Name = "first"
				spec.InitContainers[0].VolumeMounts[0].Name = "first"
			}

			err := applyModeToMountedFile(spec, tt.container, tt.path, 0o600)
			if tt.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("expected error containing %q, got %v", tt.wantError, err)
			}

			for _, volume := range spec.Volumes {
				if volume.ConfigMap.Items[0].Mode != nil {
					t.Errorf("updated unrelated item in volume %q", volume.Name)
				}
				got := volume.ConfigMap.Items[1].Mode
				if volume.Name == tt.wantVolume {
					if got == nil || *got != 0o600 {
						t.Errorf("volume %q: expected mode 0600, got %v", volume.Name, got)
					}
				} else if got != nil {
					t.Errorf("updated unrelated volume %q", volume.Name)
				}
			}
		})
	}
}

func TestApplyModeToMountedFileDoesNotUseShadowedMount(t *testing.T) {
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{{
			Name: "app",
			VolumeMounts: []corev1.VolumeMount{
				{Name: "config", MountPath: "/etc/app"},
				{Name: "data", MountPath: "/etc/app/private"},
			},
		}},
		Volumes: []corev1.Volume{
			{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{}}},
			{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		},
	}

	if err := applyModeToMountedFile(podSpec, "app", "/etc/app/private/config", 0o600); err == nil {
		t.Fatal("expected error for file under the data mount")
	}
	if podSpec.Volumes[0].ConfigMap.DefaultMode != nil {
		t.Fatal("updated the shadowed config mount")
	}
}

func TestMountFilesRevisionPatch(t *testing.T) {
	patchBytes, err := mountFilesRevisionPatch("2026-10-30T12:00:00Z")
	if err != nil {
		t.Fatalf("build revision patch: %v", err)
	}
	patch := map[string]interface{}{}
	if err := json.Unmarshal(patchBytes, &patch); err != nil {
		t.Fatalf("decode revision patch: %v", err)
	}
	annotations, found, err := unstructured.NestedStringMap(patch, "spec", "template", "metadata", "annotations")
	if err != nil {
		t.Fatalf("read revision patch annotations: %v", err)
	}
	if !found || len(annotations) != 1 || annotations["w7.cc/mountfiles-revision"] != "2026-10-30T12:00:00Z" {
		t.Fatalf("unexpected revision patch annotations: %#v", annotations)
	}
}

func TestApplyModeToMountedFileProjectedDefaultMode(t *testing.T) {
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{{
			Name: "app",
			VolumeMounts: []corev1.VolumeMount{{
				Name:      "projected",
				MountPath: "/var/run/config",
			}},
		}},
		Volumes: []corev1.Volume{{
			Name: "projected",
			VolumeSource: corev1.VolumeSource{
				Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{{
						Secret: &corev1.SecretProjection{
							LocalObjectReference: corev1.LocalObjectReference{Name: "demo"},
						},
					}},
				},
			},
		}},
	}

	if err := applyModeToMountedFile(podSpec, "", "/var/run/config/token", 0o640); err != nil {
		t.Fatal(err)
	}
	got := podSpec.Volumes[0].Projected.DefaultMode
	if got == nil || *got != 0o640 {
		t.Fatalf("expected projected default mode 0640, got %#v", got)
	}
}

func TestFindCreateMountTarget(t *testing.T) {
	result := &MountFilesResult{
		Mounts: []MountFileDescription{
			{
				ContainerName: "app",
				ContainerType: "container",
				MountPath:     "/etc/app",
				Files: []MountFileEntry{
					{
						Path:         "/etc/app/app.yaml",
						RelativePath: "app.yaml",
						SourceType:   "configMap",
						SourceName:   "demo",
						Key:          "app.yaml",
					},
				},
			},
		},
	}

	target, err := findCreateMountTarget(result, "/etc/app/new.yaml")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if target.ContainerName != "app" || target.ContainerType != "container" || target.MountPath != "/etc/app" {
		t.Fatalf("unexpected target: %#v", target)
	}
}

func TestFindCreateMountTargetFromPodSpecEmptyMount(t *testing.T) {
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{{
			Name: "app",
			VolumeMounts: []corev1.VolumeMount{{
				Name:      "cfg",
				MountPath: "/etc/app",
			}},
		}},
	}

	target, err := findCreateMountTargetFromPodSpec(podSpec, "/etc/app/new.yaml", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if target.ContainerName != "app" || target.ContainerType != "container" || target.MountPath != "/etc/app" {
		t.Fatalf("unexpected target: %#v", target)
	}
}

func TestFindCreateMountTargetFromPodSpecRejectsSubPathChild(t *testing.T) {
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{{
			Name: "app",
			VolumeMounts: []corev1.VolumeMount{{
				Name:      "cfg",
				MountPath: "/etc/app/config.yaml",
				SubPath:   "config.yaml",
			}},
		}},
	}

	if _, err := findCreateMountTargetFromPodSpec(podSpec, "/etc/app/config.yaml/child", ""); err == nil {
		t.Fatal("expected subPath file mount child path to be rejected")
	}
}

func TestFindCreateMountTargetFromPodSpecStandalonePath(t *testing.T) {
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{{
			Name: "app",
		}},
	}

	target, err := findCreateMountTargetFromPodSpec(podSpec, "/tmp/test1234.txt", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if target.ContainerName != "app" || target.ContainerType != "container" || target.MountPath != "/tmp/test1234.txt" {
		t.Fatalf("unexpected target: %#v", target)
	}
}

func TestFindCreateMountTargetFromPodSpecStandalonePathRequiresSingleContainer(t *testing.T) {
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{
			{Name: "app-1"},
			{Name: "app-2"},
		},
	}

	if _, err := findCreateMountTargetFromPodSpec(podSpec, "/tmp/test1234.txt", ""); err == nil {
		t.Fatal("expected standalone path to require a single container")
	}
}

func TestFindCreateMountTargetFromPodSpecStandalonePathWithContainerName(t *testing.T) {
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{
			{Name: "app-1"},
			{Name: "app-2"},
		},
	}

	target, err := findCreateMountTargetFromPodSpec(podSpec, "/tmp/test1234.txt", "app-2")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if target.ContainerName != "app-2" || target.ContainerType != "container" || target.MountPath != "/tmp/test1234.txt" {
		t.Fatalf("unexpected target: %#v", target)
	}
}

func TestAttachCreatedFileToPodSpec(t *testing.T) {
	podSpec := &corev1.PodSpec{
		Containers: []corev1.Container{{
			Name: "app",
		}},
		Volumes: []corev1.Volume{{
			Name: "cfg",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: "demo"},
				},
			},
		}},
	}

	err := attachCreatedFileToPodSpec(podSpec, createMountTarget{
		ContainerName: "app",
		ContainerType: "container",
	}, "mountfile-new", "cm-new", "new.yaml", "/etc/app/new.yaml", 0o640)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(podSpec.Volumes) != 2 {
		t.Fatalf("expected 2 volumes, got %d", len(podSpec.Volumes))
	}
	if podSpec.Volumes[1].Name != "mountfile-new" {
		t.Fatalf("unexpected volume: %#v", podSpec.Volumes[1])
	}
	if len(podSpec.Volumes[1].ConfigMap.Items) != 1 {
		t.Fatalf("expected 1 configmap item, got %d", len(podSpec.Volumes[1].ConfigMap.Items))
	}
	if podSpec.Volumes[1].ConfigMap.Items[0].Key != "new.yaml" || podSpec.Volumes[1].ConfigMap.Items[0].Path != "new.yaml" {
		t.Fatalf("unexpected item: %#v", podSpec.Volumes[1].ConfigMap.Items[0])
	}
	if got := podSpec.Volumes[1].ConfigMap.Items[0].Mode; got == nil || *got != 0o640 {
		t.Fatalf("expected item mode 0640, got %#v", got)
	}
	if len(podSpec.Containers[0].VolumeMounts) != 1 {
		t.Fatalf("expected 1 volume mount, got %d", len(podSpec.Containers[0].VolumeMounts))
	}
	if podSpec.Containers[0].VolumeMounts[0].MountPath != "/etc/app/new.yaml" || podSpec.Containers[0].VolumeMounts[0].SubPath != "new.yaml" {
		t.Fatalf("unexpected volume mount: %#v", podSpec.Containers[0].VolumeMounts[0])
	}
}
