package appgroup

import (
	"testing"

	"github.com/stretchr/testify/assert"
	v1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	appsv1lister "k8s.io/client-go/listers/apps/v1"
	"k8s.io/client-go/tools/cache"
)

func TestGetResourceGroupNamesSupportsPrimaryGroup(t *testing.T) {
	obj := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{
				"group": "owner",
			},
		},
	}

	assert.Equal(t, []string{"owner"}, getResourceGroupNames(obj))
	assert.True(t, resourceVisibleInGroup(obj, "owner"))
	assert.False(t, resourceVisibleInGroup(obj, "other"))
}

func TestGetResourceGroupNamesSupportsHelmMetadata(t *testing.T) {
	obj := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{
				"app.kubernetes.io/instance": "helm-instance",
			},
			Annotations: map[string]string{
				"meta.helm.sh/release-name": "helm-release",
			},
		},
	}

	assert.Equal(t, []string{"helm-release"}, getResourceGroupNames(obj))
	assert.True(t, resourceVisibleInGroup(obj, "helm-release"))
}

func TestCrossNamespaceHelmTracking(t *testing.T) {
	index := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	tracker := NewAppGroupItemResourceTracked()
	tracker.RegisterDeployment(appsv1lister.NewDeploymentLister(index))
	assert.NoError(t, index.Add(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Name: "batch-worker", Namespace: "default", Annotations: map[string]string{v1alpha1.GroupNameKey: "demo"},
	}}))
	for ns, owner := range map[string]string{"default": "default", "monitoring": "default", "buyer": "buyer", "foreign": ""} {
		obj := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: ns, Annotations: map[string]string{"meta.helm.sh/release-name": "demo", "meta.helm.sh/release-namespace": owner}, Labels: map[string]string{"w7panel.com/group-name": "demo"}}}
		assert.NoError(t, index.Add(obj))
	}
	group := NewAppGroupWrapper(CreateAppGroup("demo", "default"), true)
	_, err := tracker.scanAppGroupResourceTracked(group)
	assert.NoError(t, err)
	var namespaces []string
	for _, item := range group.Status.Runtime.Items {
		namespaces = append(namespaces, item.Namespace)
	}
	assert.ElementsMatch(t, []string{"default", "default", "monitoring"}, namespaces)
	group.changed = false
	changed, err := tracker.scanAppGroupResourceTracked(group)
	assert.NoError(t, err)
	assert.False(t, changed || group.IsChange(), "stable scan should not trigger an update")
	obj, _, _ := index.GetByKey("monitoring/web")
	assert.NoError(t, index.Delete(obj))
	_, err = tracker.scanAppGroupResourceTracked(group)
	assert.NoError(t, err)
	if assert.Len(t, group.Status.Runtime.Items, 2) {
		assert.Equal(t, "default", group.Status.Runtime.Items[0].Namespace)
	}
}

func TestBatchListGroupTracksExplicitBindings(t *testing.T) {
	queue := NewDefaultEventQueue(func(any) error { return nil })
	defer queue.queue.ShutDown()
	group := &v1alpha1.AppGroup{ObjectMeta: metav1.ObjectMeta{
		Name: "render", Namespace: "team", Labels: map[string]string{v1alpha1.ResourceTypeLabel: "batch"},
	}}
	queue.OnAdd(group.ClusterCopy(), false)
	assert.Equal(t, 1, queue.queue.Len())
	worker := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Name: "render", Namespace: "default", Annotations: map[string]string{v1alpha1.GroupNameKey: "render"},
	}}
	assert.Equal(t, []string{"default/render"}, resourceGroupKeys(worker))
	assert.NoError(t, (&WorkloadManager{}).HandleWorkload(NewWorkloadWrapper(worker), false))
	worker.Annotations["meta.helm.sh/release-name"] = "web"
	assert.Equal(t, []string{"default/web", "default/render"}, resourceGroupKeys(worker))
}

func disabledScanAppGroupResourceTrackedPrunesMissingTrackedItems(t *testing.T) {
	manager := NewAppGroupItemResourceTracked()
	manager.RegisterScanner(appGroupResourceTrackedScanner{
		APIVersion: "networking.k8s.io/v1",
		Kind:       "Ingress",
		Get: func(namespace, name string) (metav1.Object, error) {
			return nil, nil
		},
		List: func(namespace string, selector labels.Selector) ([]metav1.Object, error) {
			return []metav1.Object{
				&networkingv1.Ingress{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kept",
						Namespace: namespace,
						Labels: map[string]string{
							"group": "demo",
						},
					},
				},
			}, nil
		},
	})
	group := &v1alpha1.AppGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
		},
		Status: v1alpha1.AppGroupStatus{
			Runtime: v1alpha1.RuntimeStatus{Items: []v1alpha1.AppGroupItemStatus{
				{ApiVersion: "networking.k8s.io/v1", Kind: "Ingress", Name: "kept", Ready: true},
				{ApiVersion: "networking.k8s.io/v1", Kind: "Ingress", Name: "stale", Ready: true},
				{ApiVersion: "apps/v1", Kind: "Deployment", Name: "workload", Ready: true},
			}},
		},
	}

	changed, err := manager.scanAppGroupResourceTracked(NewAppGroupWrapper(group, true))

	assert.NoError(t, err)
	assert.True(t, changed)
	assert.ElementsMatch(t, []v1alpha1.AppGroupItemStatus{
		{
			ApiVersion:        "networking.k8s.io/v1",
			Kind:              "Ingress",
			Name:              "kept",
			Title:             "kept",
			Ready:             true,
			CreationTimestamp: metav1.Time{},
			DeployStatus:      v1alpha1.StatusDeployed,
		},
		{ApiVersion: "apps/v1", Kind: "Deployment", Name: "workload", Ready: true},
	}, group.Status.Runtime.Items)
}

func disabledScanAppGroupResourceTrackedUsesWorkloadScannerStatus(t *testing.T) {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-workload",
			Namespace: "default",
			Labels: map[string]string{
				"group": "demo",
			},
			Annotations: map[string]string{
				"title": "Demo Workload",
			},
			CreationTimestamp: metav1.Unix(10, 0),
		},
		Status: appsv1.DeploymentStatus{
			Replicas:      1,
			ReadyReplicas: 1,
		},
	}
	assert.NoError(t, indexer.Add(deployment))

	manager := NewAppGroupItemResourceTracked()
	manager.RegisterDeployment(appsv1lister.NewDeploymentLister(indexer))
	group := &v1alpha1.AppGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
		},
	}

	changed, err := manager.scanAppGroupResourceTracked(NewAppGroupWrapper(group, true))

	assert.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, []v1alpha1.AppGroupItemStatus{
		{
			ApiVersion:        "apps/v1",
			Kind:              "Deployment",
			Name:              "demo-workload",
			Title:             "Demo Workload",
			Ready:             true,
			CreationTimestamp: metav1.Unix(10, 0),
			DeployStatus:      v1alpha1.StatusDeployed,
		},
	}, group.Status.Runtime.Items)
}
