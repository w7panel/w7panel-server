package user

import (
	userv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/user/v1alpha1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// syncUserLoginLabels updates only panel-owned indexes and removes cleared aliases.
// This is called by panel writes and explicit migration, never generic admission.
func syncUserLoginLabels(obj *unstructured.Unstructured) error {
	u, err := FromUnstructured(obj)
	if err != nil {
		return err
	}
	values := obj.GetLabels()
	if values == nil {
		values = map[string]string{}
	}
	delete(values, userv1alpha1.LoginNicknameLabel)
	delete(values, userv1alpha1.LoginPhoneLabel)
	for key, value := range u.Spec.Base.Login.Labels() {
		values[key] = value
	}
	obj.SetLabels(values)
	return nil
}
