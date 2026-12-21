package apiclient

import (
	"context"

	apiclientv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/apiclient/v1alpha1"
	"k8s.io/client-go/tools/cache"
	ctrlcache "sigs.k8s.io/controller-runtime/pkg/cache"
)

func WatchCache(ctx context.Context, source ctrlcache.Cache) error {
	informer, err := source.GetInformer(ctx, &apiclientv1alpha1.ApiClient{})
	if err != nil {
		return err
	}
	_, err = informer.AddEventHandler(cacheHandlers(defaultCache))
	return err
}

func cacheHandlers(target *apiClientCache) cache.ResourceEventHandlerFuncs {
	upsert := func(object any) {
		if item, ok := object.(*apiclientv1alpha1.ApiClient); ok {
			target.upsert(item)
		}
	}
	return cache.ResourceEventHandlerFuncs{
		AddFunc:    upsert,
		UpdateFunc: func(_, object any) { upsert(object) },
		DeleteFunc: func(object any) {
			if tombstone, ok := object.(cache.DeletedFinalStateUnknown); ok {
				object = tombstone.Obj
			}
			if item, ok := object.(*apiclientv1alpha1.ApiClient); ok {
				target.delete(item.Namespace, item.Name)
			}
		},
	}
}
