package workaround

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	configv1 "github.com/openshift/api/config/v1"
	operatorv1 "github.com/openshift/api/operator/v1"

	"github.com/Azure/ARO-RP/pkg/operator"
	arov1alpha1 "github.com/Azure/ARO-RP/pkg/operator/apis/aro.openshift.io/v1alpha1"
	utillog "github.com/Azure/ARO-RP/pkg/util/log"
	mock_workaround "github.com/Azure/ARO-RP/pkg/util/mocks/operator/controllers/workaround"
	testclienthelper "github.com/Azure/ARO-RP/test/util/clienthelper"
)

func clusterVersion(ver string) *configv1.ClusterVersion {
	return &configv1.ClusterVersion{
		ObjectMeta: metav1.ObjectMeta{
			Name: "version",
		},
		Status: configv1.ClusterVersionStatus{
			Desired: configv1.Release{
				Version: ver,
			},
			History: []configv1.UpdateHistory{
				{
					State:   configv1.CompletedUpdate,
					Version: ver,
				},
			},
		},
	}
}

func TestWorkaroundReconciler(t *testing.T) {
	tests := []struct {
		name    string
		want    ctrl.Result
		mocker  func(mw *mock_workaround.MockWorkaround)
		wantErr bool
	}{
		{
			name: "is required",
			mocker: func(mw *mock_workaround.MockWorkaround) {
				c := mw.EXPECT().IsRequired(gomock.Any(), gomock.Any(), gomock.Any()).Return(true, nil)
				mw.EXPECT().Ensure(gomock.Any()).After(c).Return(nil)
			},
			want: ctrl.Result{RequeueAfter: time.Hour},
		},
		{
			name: "is not required",
			mocker: func(mw *mock_workaround.MockWorkaround) {
				c := mw.EXPECT().IsRequired(gomock.Any(), gomock.Any(), gomock.Any()).Return(false, nil)
				mw.EXPECT().Remove(gomock.Any()).After(c).Return(nil)
			},
			want: ctrl.Result{RequeueAfter: time.Hour},
		},
		{
			name: "has error",
			mocker: func(mw *mock_workaround.MockWorkaround) {
				mw.EXPECT().IsRequired(gomock.Any(), gomock.Any(), gomock.Any()).Return(true, nil)
				mw.EXPECT().Name().Return("test").AnyTimes()
				mw.EXPECT().Ensure(gomock.Any()).Return(fmt.Errorf("oops"))
			},
			want:    ctrl.Result{},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			controller := gomock.NewController(t)

			instance := &arov1alpha1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name: arov1alpha1.SingletonClusterName,
				},
				Spec: arov1alpha1.ClusterSpec{
					OperatorFlags: arov1alpha1.OperatorFlags{
						operator.WorkaroundEnabled: operator.FlagTrue,
					},
				},
			}

			mwa := mock_workaround.NewMockWorkaround(controller)
			r := &Reconciler{
				workarounds: []Workaround{mwa},
				log:         utillog.GetLogger(),
				client:      testclienthelper.NewAROFakeClientBuilder(instance, clusterVersion("4.4.10")).Build(),
			}
			tt.mocker(mwa)
			got, err := r.Reconcile(context.Background(), reconcile.Request{})
			if (err != nil) != tt.wantErr {
				t.Errorf("WorkaroundReconciler.Reconcile() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("WorkaroundReconciler.Reconcile() = %v, want %v", got, tt.want)
			}
		})
	}
}

// failingRESTMapper returns err for every RESTMapping lookup.
type failingRESTMapper struct {
	meta.RESTMapper
	err error
}

func (m failingRESTMapper) RESTMapping(schema.GroupKind, ...string) (*meta.RESTMapping, error) {
	return nil, m.err
}

func TestAPIServed(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, configv1.AddToScheme(scheme))
	require.NoError(t, operatorv1.AddToScheme(scheme))

	servedMapper := meta.NewDefaultRESTMapper(nil)
	servedMapper.Add(configv1.GroupVersion.WithKind("ImageDigestMirrorSet"), meta.RESTScopeRoot)

	mappingErr := errors.New("discovery failed")

	for _, tt := range []struct {
		name       string
		mapper     meta.RESTMapper
		scheme     *runtime.Scheme
		obj        client.Object
		wantKind   string
		wantServed bool
		wantErr    error
	}{
		{
			name:       "kind served by the cluster",
			mapper:     servedMapper,
			scheme:     scheme,
			obj:        &configv1.ImageDigestMirrorSet{},
			wantKind:   "ImageDigestMirrorSet",
			wantServed: true,
		},
		{
			name:     "kind not served by the cluster is skipped without error",
			mapper:   servedMapper,
			scheme:   scheme,
			obj:      &operatorv1.MachineConfiguration{},
			wantKind: "MachineConfiguration",
		},
		{
			name:     "other mapping errors are returned",
			mapper:   failingRESTMapper{err: mappingErr},
			scheme:   scheme,
			obj:      &configv1.ImageDigestMirrorSet{},
			wantKind: "ImageDigestMirrorSet",
			wantErr:  mappingErr,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := require.New(t)

			gvk, served, err := apiServed(tt.mapper, tt.scheme, tt.obj)
			if tt.wantErr != nil {
				r.ErrorIs(err, tt.wantErr)
			} else {
				r.NoError(err)
			}
			r.Equal(tt.wantKind, gvk.Kind)
			r.Equal(tt.wantServed, served)
		})
	}

	t.Run("kind missing from the scheme is an error", func(t *testing.T) {
		_, served, err := apiServed(servedMapper, runtime.NewScheme(), &configv1.ImageDigestMirrorSet{})
		require.Error(t, err)
		require.False(t, served)
	})
}
