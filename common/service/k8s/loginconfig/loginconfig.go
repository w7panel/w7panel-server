package loginconfig

import (
	"context"
	"errors"
	"fmt"

	"github.com/w7panel/w7panel/common/service/k8s"
	loginconfigv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/loginconfig/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

const DefaultName = k8s.LoginConfigName

func Get(ctx context.Context, sdk *k8s.Sdk) (*loginconfigv1alpha1.LoginConfig, error) {
	config := &loginconfigv1alpha1.LoginConfig{}
	obj, err := sdk.DynamicClient().Resource(k8s.SettingGVR).Get(ctx, DefaultName, metav1.GetOptions{})
	if err != nil {
		return config, err
	}
	data, found, err := unstructured.NestedMap(obj.Object, "spec", "data")
	if err != nil {
		return config, fmt.Errorf("read login setting: %w", err)
	}
	if !found {
		return config, errors.New("login setting has no data")
	}
	err = runtime.DefaultUnstructuredConverter.FromUnstructured(data, &config.Spec)
	return config, err
}

func Provider(config *loginconfigv1alpha1.LoginConfig, providerType string) (loginconfigv1alpha1.LoginProvider, bool) {
	if config == nil {
		return loginconfigv1alpha1.LoginProvider{}, false
	}
	for _, provider := range config.Spec.Providers {
		if provider.Type == providerType {
			return provider, true
		}
	}
	return loginconfigv1alpha1.LoginProvider{}, false
}
