package user

import (
	"context"
	"fmt"
	"strings"
	"time"

	userv1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/user/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

type UserController struct{ client.Client }

func SetupUserController(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&userv1alpha1.User{}).
		Complete(&UserController{Client: mgr.GetClient()})
}

func (r *UserController) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	user := &userv1alpha1.User{}
	if err := r.Get(ctx, client.ObjectKey{Name: req.Name}, user); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !user.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	namespace := user.Annotations[userv1alpha1.UserNamespaceAnnotation]
	if namespace == "" {
		return ctrl.Result{}, nil
	}
	if problems := validation.IsDNS1123Label(namespace); len(problems) != 0 {
		return ctrl.Result{}, fmt.Errorf("user %q has invalid namespace annotation %q: %s", user.Name, namespace, strings.Join(problems, ", "))
	}

	current := &corev1.Namespace{}
	err := r.Get(ctx, client.ObjectKey{Name: namespace}, current)
	if err == nil {
		if !current.DeletionTimestamp.IsZero() {
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
		return ctrl.Result{}, nil
	}
	if !apierrors.IsNotFound(err) {
		return ctrl.Result{}, fmt.Errorf("read user namespace %q: %w", namespace, err)
	}

	// Namespaces may be shared; keep their lifecycle independent of any one User.
	if err := r.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("create user namespace %q: %w", namespace, err)
	}
	log.FromContext(ctx).Info("Created user namespace", "user", user.Name, "namespace", namespace)
	return ctrl.Result{}, nil
}
