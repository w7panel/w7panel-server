package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var SchemeGroupVersion = schema.GroupVersion{Group: "addon.w7panel.com", Version: "v1alpha1"}
var SchemeBuilder = runtime.NewSchemeBuilder(func(s *runtime.Scheme) error {
	s.AddKnownTypeWithName(SchemeGroupVersion.WithKind("Install"), &ZpkInstall{})
	s.AddKnownTypeWithName(SchemeGroupVersion.WithKind("InstallList"), &ZpkInstallList{})
	metav1.AddToGroupVersion(s, SchemeGroupVersion)
	return nil
})
var AddToScheme = SchemeBuilder.AddToScheme
