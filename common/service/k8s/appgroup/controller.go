package appgroup

import (
	"context"
	"log/slog"

	"github.com/w7panel/w7panel/common/helper"
	helmservice "github.com/w7panel/w7panel/common/service/helm"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/user/k3k"
	applicationversiond "github.com/w7panel/w7panel/k8s/pkg/client/appgroup/clientset/versioned"
	appInformer "github.com/w7panel/w7panel/k8s/pkg/client/appgroup/informers/externalversions"
	v1alpha1Lister "github.com/w7panel/w7panel/k8s/pkg/client/appgroup/listers/appgroup/v1alpha1"
	v1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	appsv1lister "k8s.io/client-go/listers/apps/v1"
	batchv1lister "k8s.io/client-go/listers/batch/v1"
	corev1lister "k8s.io/client-go/listers/core/v1"
	networkingv1lister "k8s.io/client-go/listers/networking/v1"
	"k8s.io/client-go/tools/cache"
)

type AppController struct {
	*k8s.Sdk
	KubeInformerFactory        informers.SharedInformerFactory
	ApplicationInformerFactory appInformer.SharedInformerFactory
	HelmApi                    *helmservice.Helm
	AppGroupClientSet          *applicationversiond.Clientset
	AppGroupApi                *AppGroupApi
	WorkloadManager            *WorkloadManager
	AppGroupInformer           cache.SharedIndexInformer
	AppGroupLister             v1alpha1Lister.AppGroupLister
	DeploymentInformer         cache.SharedIndexInformer
	DaemonSetInformer          cache.SharedIndexInformer
	StatefulSetInformer        cache.SharedIndexInformer
	JobInformer                cache.SharedIndexInformer
	SecretInformer             cache.SharedIndexInformer
	IngressInformer            cache.SharedIndexInformer
	EventInformer              cache.SharedIndexInformer
	DeploymentLister           appsv1lister.DeploymentLister
	DaemonSetLister            appsv1lister.DaemonSetLister
	StatefulSetLister          appsv1lister.StatefulSetLister
	JobLister                  batchv1lister.JobLister
	SecretLister               corev1lister.SecretLister
	IngressLister              networkingv1lister.IngressLister
	queue                      *EventQueue
	helmworkload               *HelmWorkload
}

func Watch() {
	sdk := k8s.NewK8sClient().GetSdk()
	appController, err := NewAppController(sdk)
	if err != nil {
		return
	}
	err = appController.Start()
	if err != nil {
		return
	}
}

func NewAppController(sdk *k8s.Sdk) (*AppController, error) {
	kubeInformerFactory := informers.NewSharedInformerFactory(sdk.ClientSet, 0)
	config, err := sdk.ToRESTConfig()
	if err != nil {
		slog.Error("failed to get rest config", slog.String("error", err.Error()))
		return nil, err
	}
	appClientset, err := applicationversiond.NewForConfig(config)
	if err != nil {
		slog.Error("failed to get app clientset", slog.String("error", err.Error()))
		return nil, err
	}
	applicationInformerFactory := appInformer.NewSharedInformerFactory(appClientset, 0)
	helmApi := helmservice.NewHelm(sdk)

	gctrl := &AppController{
		Sdk:                        sdk,
		KubeInformerFactory:        kubeInformerFactory,
		HelmApi:                    helmApi,
		ApplicationInformerFactory: applicationInformerFactory,
		AppGroupClientSet:          appClientset,
	}

	groupApi, err := NewAppGroupApi(sdk)
	if err != nil {
		slog.Error("failed to get app api", slog.String("error", err.Error()))
		return nil, err
	}
	gctrl.AppGroupApi = groupApi

	gctrl.WatchDeployment()
	gctrl.WatchDaemonset()
	gctrl.WatchStatefulSets()
	gctrl.WatchJob()
	gctrl.WatchSecret()
	gctrl.WatchIngress()
	gctrl.WatchAppGroup()

	manager := NewWorkloadManagerWithLister(groupApi, helmApi, gctrl.AppGroupLister,
		gctrl.DeploymentLister, gctrl.StatefulSetLister, gctrl.DaemonSetLister, gctrl.JobLister, gctrl.SecretLister)
	groupApi.SetLister(gctrl.AppGroupLister)
	manager.cleanupClient, err = sdk.ToSigClient()
	if err != nil {
		return nil, err
	}
	manager.IngressLister = gctrl.IngressLister
	manager.AppGroupItemResourceTracked.RegisterIngress(gctrl.IngressLister)
	gctrl.WorkloadManager = manager

	gctrl.queue = NewDefaultEventQueue(manager.HandleQueue)
	gctrl.helmworkload = NewHelmWorkload(helmApi, gctrl.AppGroupLister, gctrl.queue, groupApi)
	manager.helmworkload = gctrl.helmworkload

	gctrl.DeploymentInformer.AddEventHandler(gctrl.queue)
	gctrl.DaemonSetInformer.AddEventHandler(gctrl.queue)
	gctrl.StatefulSetInformer.AddEventHandler(gctrl.queue)
	gctrl.JobInformer.AddEventHandler(gctrl.queue)
	gctrl.SecretInformer.AddEventHandler(gctrl.queue)
	gctrl.IngressInformer.AddEventHandler(gctrl.queue)
	gctrl.AppGroupInformer.AddEventHandler(gctrl.queue)

	return gctrl, nil
}

func (s *AppController) Start() error {
	stopCh := make(chan struct{})
	defer close(stopCh)

	s.KubeInformerFactory.Start(stopCh)
	s.ApplicationInformerFactory.Start(stopCh)

	informers := []cache.InformerSynced{
		s.AppGroupInformer.HasSynced,
		s.DeploymentInformer.HasSynced,
		s.DaemonSetInformer.HasSynced,
		s.StatefulSetInformer.HasSynced,
		s.JobInformer.HasSynced,
		s.SecretInformer.HasSynced,
		s.IngressInformer.HasSynced,
	}

	if !helper.WaitForNamedCacheSync("groupcontroller", stopCh, informers...) {
		slog.Error("Failed to sync cache")
		return nil
	}
	go s.queue.Run(5, stopCh)
	s.helmworkload.Sync()

	<-stopCh
	return nil
}

func (s *AppController) WatchDaemonset() {
	informer := s.KubeInformerFactory.Apps().V1().DaemonSets()
	s.DaemonSetInformer = informer.Informer()
	s.DaemonSetLister = appsv1lister.NewDaemonSetLister(s.DaemonSetInformer.GetIndexer())
}

func (s *AppController) WatchDeployment() {
	informer := s.KubeInformerFactory.Apps().V1().Deployments()
	s.DeploymentInformer = informer.Informer()
	s.DeploymentLister = appsv1lister.NewDeploymentLister(s.DeploymentInformer.GetIndexer())
}

func (s *AppController) WatchStatefulSets() {
	informer := s.KubeInformerFactory.Apps().V1().StatefulSets()
	s.StatefulSetInformer = informer.Informer()
	s.StatefulSetLister = appsv1lister.NewStatefulSetLister(s.StatefulSetInformer.GetIndexer())
}

func (s *AppController) WatchJob() {
	informer := s.KubeInformerFactory.Batch().V1().Jobs()
	s.JobInformer = informer.Informer()
	s.JobLister = batchv1lister.NewJobLister(s.JobInformer.GetIndexer())
}

func (s *AppController) WatchSecret() {
	informer := s.KubeInformerFactory.Core().V1().Secrets()
	s.SecretInformer = informer.Informer()
	s.SecretLister = corev1lister.NewSecretLister(s.SecretInformer.GetIndexer())
}

func (s *AppController) WatchIngress() {
	informer := s.KubeInformerFactory.Networking().V1().Ingresses()
	s.IngressInformer = informer.Informer()
	s.IngressLister = networkingv1lister.NewIngressLister(s.IngressInformer.GetIndexer())
}

func (s *AppController) WatchAppGroup() {
	informer := s.ApplicationInformerFactory.Appgroup().V1alpha1().AppGroups()
	s.AppGroupInformer = informer.Informer()
	s.AppGroupLister = v1alpha1Lister.NewAppGroupLister(s.AppGroupInformer.GetIndexer())
}

func (s *AppController) WatchEvent() {
	informer := s.KubeInformerFactory.Core().V1().Events()
	s.EventInformer = informer.Informer()
	s.EventInformer.AddEventHandler(cache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(obj interface{}, isInit bool) {
			if isInit {
				return
			}
			v1Event, ok := obj.(*v1.Event)
			if !ok {
				slog.Error("Failed to assert object to *v1.Event in AddFunc", "object", obj)
				return
			}
			if v1Event.InvolvedObject.Kind == "Cluster" && v1Event.InvolvedObject.APIVersion == "apps.kubeblocks.io/v1alpha1" &&
				v1Event.Reason == "DeletingCR" {
				err := s.AppGroupApi.DeleteAppGroup(v1Event.InvolvedObject.Namespace, v1Event.InvolvedObject.Name)
				if err != nil {
					slog.Error("Failed to delete app group", "error", err)
				}
			}
		},
	})
}

func (w *AppController) WatchIngressEvents() cache.SharedIndexInformer {
	informer := w.KubeInformerFactory.Networking().V1().Ingresses().Informer()
	informer.AddEventHandler(cache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(obj interface{}, init bool) {
			if !init {
				ingress, ok := obj.(*networkingv1.Ingress)
				if !ok {
					return
				}
				if helper.IsChildAgent() {
					slog.Debug("Ingress created: %s/%s\n", ingress.Namespace, ingress.Name)
					k3k.SyncIngressHttp(ingress)
				}
			}
		},
		UpdateFunc: func(oldObj, newObj interface{}) {
			ingress, ok := newObj.(*networkingv1.Ingress)
			if !ok {
				return
			}
			if helper.IsChildAgent() {
				slog.Debug("Ingress updated: %s/%s\n", ingress.Namespace, ingress.Name)
				k3k.SyncIngressHttp(ingress)
			}
		},
		DeleteFunc: func(obj interface{}) {

			ingress := obj.(*networkingv1.Ingress)
			slog.Debug("Ingress deleted: %s/%s\n", ingress.Namespace, ingress.Name)
			clientset := w.ClientSet
			// 清理与 Ingress 相关的 Secret
			for _, tls := range ingress.Spec.TLS {
				secretName := tls.SecretName
				if secretName != "" {
					// 检查是否有其他 Ingress 引用了该 Secret
					if isSecretReferencedByOtherIngress(clientset, ingress, secretName) {
						slog.Info("secret is still referenced by other ingresses, skipping deletion", "namespace", ingress.Namespace, "secret", secretName)
						continue
					}
					// 删除 Secret
					err := clientset.CoreV1().Secrets(ingress.Namespace).Delete(context.TODO(), secretName, metav1.DeleteOptions{})
					if err != nil {
						slog.Warn("failed to delete secret", "namespace", ingress.Namespace, "secret", secretName, "err", err)
					}
				}
			}
			if helper.IsChildAgent() {
				k3k.SyncIngressHttp(ingress)
			}
		},
	})

	return informer
}

func isSecretReferencedByOtherIngress(clientset *kubernetes.Clientset, deletedIngress *networkingv1.Ingress, secretName string) bool {
	ingresses, err := clientset.NetworkingV1().Ingresses(deletedIngress.Namespace).List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		slog.Warn("failed to list ingresses", "namespace", deletedIngress.Namespace, "err", err)
		return false
	}

	for _, ingress := range ingresses.Items {
		// 跳过已删除的 Ingress
		if ingress.Name == deletedIngress.Name && ingress.Namespace == deletedIngress.Namespace {
			continue
		}

		// 检查当前 Ingress 是否引用了指定的 Secret
		for _, tls := range ingress.Spec.TLS {
			if tls.SecretName == secretName {
				return true
			}
		}
	}

	return false
}

func (w *AppController) WatchConfigmap() cache.SharedIndexInformer {
	informer := w.KubeInformerFactory.Core().V1().ConfigMaps().Informer()
	informer.AddEventHandler(cache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(obj interface{}, init bool) {
			if !init {
				configmap, ok := obj.(*v1.ConfigMap)
				if !ok {
					return
				}
				if helper.IsChildAgent() {
					k3k.SyncConfigmapHttp(configmap)
				}
			}
		},
		UpdateFunc: func(oldObj, newObj interface{}) {
			configmap, ok := newObj.(*v1.ConfigMap)
			if !ok {
				return
			}
			if helper.IsChildAgent() {
				k3k.SyncConfigmapHttp(configmap)
			}
		},
		DeleteFunc: func(obj interface{}) {
			configmap, ok := obj.(*v1.ConfigMap)
			if !ok {
				return
			}
			if helper.IsChildAgent() {
				k3k.SyncConfigmapHttp(configmap)
			}
		},
	})
	return informer
}
