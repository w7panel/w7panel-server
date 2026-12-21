package apiclient

import (
	"testing"
	"time"

	apiclientv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/apiclient/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
)

func TestCacheTracksCommittedApiClients(t *testing.T) {
	target := newApiClientCache(time.Hour)
	handlers := cacheHandlers(target)
	item := &apiclientv1alpha1.ApiClient{ObjectMeta: metav1.ObjectMeta{Name: "client", Namespace: "default", ResourceVersion: "1"}}
	item.Spec.ClientID = "client-id"
	handlers.OnAdd(item, true)
	updated := item.DeepCopy()
	updated.ResourceVersion = "2"
	handlers.OnUpdate(item, updated)
	if got := target.lookupByClientID("default", "client-id"); got == nil || got.ResourceVersion != "2" {
		t.Fatalf("cache missed committed update: %v", got)
	}
	handlers.OnDelete(cache.DeletedFinalStateUnknown{Key: "default/client", Obj: updated})
	if target.lookupByClientID("default", "client-id") != nil {
		t.Fatal("cache retained deleted client")
	}
}
