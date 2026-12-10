package workaround

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sirupsen/logrus"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	configv1 "github.com/openshift/api/config/v1"
	operatorv1 "github.com/openshift/api/operator/v1"

	"github.com/Azure/ARO-RP/pkg/operator"
	arov1alpha1 "github.com/Azure/ARO-RP/pkg/operator/apis/aro.openshift.io/v1alpha1"
	"github.com/Azure/ARO-RP/pkg/operator/predicates"
	"github.com/Azure/ARO-RP/pkg/util/version"
)

const (
	ControllerName = "Workaround"
)

// Reconciler the point of the workaround controller is to apply
// workarounds that we have unitl upstream fixes are available.
type Reconciler struct {
	log *logrus.Entry

	workarounds []Workaround

	client client.Client
}

func NewReconciler(log *logrus.Entry, client client.Client) *Reconciler {
	return &Reconciler{
		log:         log,
		workarounds: []Workaround{NewSystemReserved(log, client), NewCopyFailWorkaround(log, client), NewDirtyfragWorkaround(log, client), NewCVE202698432Workaround(log, client), NewManagedBootImagesWorkaround(log, client), NewIDMSWorkaround(log, client)},
		client:      client,
	}
}

// Reconcile makes sure that the workarounds are applied or removed as per the OpenShift version.
func (r *Reconciler) Reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	instance := &arov1alpha1.Cluster{}
	err := r.client.Get(ctx, types.NamespacedName{Name: arov1alpha1.SingletonClusterName}, instance)
	if err != nil {
		return reconcile.Result{}, err
	}

	if !instance.Spec.OperatorFlags.GetSimpleBoolean(operator.WorkaroundEnabled) {
		r.log.Debug("controller is disabled")
		return reconcile.Result{}, nil
	}

	r.log.Debug("running")

	cv := &configv1.ClusterVersion{}
	err = r.client.Get(ctx, types.NamespacedName{Name: "version"}, cv)
	if err != nil {
		return reconcile.Result{}, err
	}

	clusterVersion, err := version.GetClusterVersion(cv)
	if err != nil {
		r.log.Errorf("error getting the OpenShift version: %v", err)
		return reconcile.Result{}, err
	}
	errs := []error{}
	for _, wa := range r.workarounds {
		req, err := wa.IsRequired(ctx, clusterVersion, instance)
		if err != nil {
			errs = append(errs, fmt.Errorf("workaround %s failed checking requirement: %w", wa.Name(), err))
			continue
		}

		if req {
			err = wa.Ensure(ctx)
		} else {
			err = wa.Remove(ctx)
		}

		if err != nil {
			_err := fmt.Errorf("workaround %s returned error: %w", wa.Name(), err)
			errs = append(errs, _err)
			r.log.Error(_err.Error())
		}
	}
	if len(errs) > 0 {
		return reconcile.Result{}, errors.Join(errs...)
	}

	return reconcile.Result{RequeueAfter: time.Hour}, nil
}

// SetupWithManager setup our manager
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(&arov1alpha1.Cluster{}, builder.WithPredicates(predicate.And(predicates.AROCluster, predicate.GenerationChangedPredicate{}))).
		Watches(&configv1.ClusterVersion{}, &handler.EnqueueRequestForObject{}, builder.WithPredicates(predicates.ClusterVersion)).
		Named(ControllerName)

	// Re-reconcile quickly when these are changed or deleted. MachineConfiguration
	// is not served on every cluster this operator runs on, and
	// ImageDigestMirrorSet only exists from 4.13.
	for _, obj := range []client.Object{&operatorv1.MachineConfiguration{}, &configv1.ImageDigestMirrorSet{}} {
		gvk, served, err := apiServed(mgr.GetRESTMapper(), mgr.GetScheme(), obj)
		if err != nil {
			return err
		}
		if !served {
			r.log.Infof("skipping %s watch because the API is unavailable", gvk.Kind)
			continue
		}
		b = b.Watches(obj, &handler.EnqueueRequestForObject{})
	}

	return b.Complete(r)
}

// apiServed reports whether the cluster serves the API of obj. Watching a kind
// the cluster does not serve would fail the cache sync and crash the operator.
func apiServed(mapper meta.RESTMapper, scheme *runtime.Scheme, obj client.Object) (schema.GroupVersionKind, bool, error) {
	gvk, err := apiutil.GVKForObject(obj, scheme)
	if err != nil {
		return schema.GroupVersionKind{}, false, err
	}

	_, err = mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	switch {
	case meta.IsNoMatchError(err):
		return gvk, false, nil
	case err != nil:
		return gvk, false, fmt.Errorf("mapping %s API: %w", gvk.Kind, err)
	}

	return gvk, true, nil
}
