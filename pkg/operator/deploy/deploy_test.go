package deploy

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	configv1 "github.com/openshift/api/config/v1"
	operatorv1 "github.com/openshift/api/operator/v1"
	cloudcredentialv1 "github.com/openshift/cloud-credential-operator/pkg/apis/cloudcredential/v1"

	"github.com/Azure/ARO-RP/pkg/api"
	pkgoperator "github.com/Azure/ARO-RP/pkg/operator"
	arov1alpha1 "github.com/Azure/ARO-RP/pkg/operator/apis/aro.openshift.io/v1alpha1"
	"github.com/Azure/ARO-RP/pkg/util/azureclient"
	"github.com/Azure/ARO-RP/pkg/util/clienthelper"
	"github.com/Azure/ARO-RP/pkg/util/cmp"
	mock_env "github.com/Azure/ARO-RP/pkg/util/mocks/env"
	testclienthelper "github.com/Azure/ARO-RP/test/util/clienthelper"
	utilerror "github.com/Azure/ARO-RP/test/util/error"
	testlog "github.com/Azure/ARO-RP/test/util/log"
)

func TestCheckIngressIP(t *testing.T) {
	type test struct {
		name       string
		oc         func() *api.OpenShiftClusterProperties
		want       string
		wantErrMsg string
	}

	for _, tt := range []*test{
		{
			name: "default IngressProfile",
			oc: func() *api.OpenShiftClusterProperties {
				return &api.OpenShiftClusterProperties{
					IngressProfiles: []api.IngressProfile{
						{
							Name: "default",
							IP:   "1.2.3.4",
						},
					},
				}
			},
			want: "1.2.3.4",
		},
		{
			name: "Multiple IngressProfiles, pick default",
			oc: func() *api.OpenShiftClusterProperties {
				return &api.OpenShiftClusterProperties{
					IngressProfiles: []api.IngressProfile{
						{
							Name: "custom-ingress",
							IP:   "1.1.1.1",
						},
						{
							Name: "default",
							IP:   "1.2.3.4",
						},
						{
							Name: "not-default",
							IP:   "1.1.2.2",
						},
					},
				}
			},
			want: "1.2.3.4",
		},
		{
			name: "Single Ingress Profile, No Default",
			oc: func() *api.OpenShiftClusterProperties {
				return &api.OpenShiftClusterProperties{
					IngressProfiles: []api.IngressProfile{
						{
							Name: "custom-ingress",
							IP:   "1.1.1.1",
						},
					},
				}
			},
			want: "1.1.1.1",
		},
		{
			name: "Multiple Ingress Profiles, No Default",
			oc: func() *api.OpenShiftClusterProperties {
				return &api.OpenShiftClusterProperties{
					IngressProfiles: []api.IngressProfile{
						{
							Name: "custom-ingress",
							IP:   "1.1.1.1",
						},
						{
							Name: "not-default",
							IP:   "1.1.2.2",
						},
					},
				}
			},
			want: "1.1.1.1",
		},
		{
			name: "Single IngressProfile with empty IP, Error",
			oc: func() *api.OpenShiftClusterProperties {
				return &api.OpenShiftClusterProperties{
					IngressProfiles: []api.IngressProfile{
						{
							Name: "default",
							IP:   "",
						},
					},
				}
			},
			wantErrMsg: "ingress IP is empty",
		},
		{
			name: "Multiple IngressProfiles, default has empty IP, Error",
			oc: func() *api.OpenShiftClusterProperties {
				return &api.OpenShiftClusterProperties{
					IngressProfiles: []api.IngressProfile{
						{
							Name: "custom-ingress",
							IP:   "1.1.1.1",
						},
						{
							Name: "default",
							IP:   "",
						},
					},
				}
			},
			wantErrMsg: "ingress IP is empty",
		},
		{
			name: "No Ingresses in IngressProfiles, Error",
			oc: func() *api.OpenShiftClusterProperties {
				return &api.OpenShiftClusterProperties{
					IngressProfiles: []api.IngressProfile{},
				}
			},
			wantErrMsg: "no Ingress Profiles found",
		},
		{
			name: "Nil IngressProfiles, Error",
			oc: func() *api.OpenShiftClusterProperties {
				return &api.OpenShiftClusterProperties{}
			},
			wantErrMsg: "no Ingress Profiles found",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			oc := tt.oc()
			ingressIP, err := checkIngressIP(oc.IngressProfiles)

			utilerror.AssertErrorMessage(t, err, tt.wantErrMsg)

			if tt.want != ingressIP {
				t.Error(cmp.Diff(ingressIP, tt.want))
			}
		})
	}
}

func TestGatewayTelemetryDomain(t *testing.T) {
	for _, tt := range []struct {
		name      string
		location  string
		appSuffix string
		want      string
	}{
		{
			name:      "public cloud endpoint",
			location:  "eastus",
			appSuffix: "aro.azure.com",
			want:      "telemetry.eastus.aro.azure.com",
		},
		{
			name:      "us gov endpoint",
			location:  "usgovvirginia",
			appSuffix: "aro.azure.us",
			want:      "telemetry.usgovvirginia.aro.azure.us",
		},
		{
			name:      "returns empty for missing location",
			location:  "",
			appSuffix: "aro.azure.com",
			want:      "",
		},
		{
			name:      "returns empty for missing app suffix",
			location:  "eastus",
			appSuffix: "",
			want:      "",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := gatewayTelemetryDomain(tt.location, tt.appSuffix)
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCreateDeploymentData(t *testing.T) {
	operatorImageTag := "v20071110"
	operatorImageUntagged := "arosvc.azurecr.io/aro"
	operatorImageWithTag := operatorImageUntagged + ":" + operatorImageTag

	for _, tt := range []struct {
		name                    string
		mock                    func(*mock_env.MockInterface, *api.OpenShiftCluster)
		operatorVersionOverride string
		clusterVersion          string
		expected                deploymentData
		wantErr                 string
	}{
		{
			name: "no image override, use default",
			mock: func(env *mock_env.MockInterface, oc *api.OpenShiftCluster) {
				env.EXPECT().
					AROOperatorImage().
					Return(operatorImageWithTag)
			},
			clusterVersion: "4.10.0",
			expected: deploymentData{
				Image:   operatorImageWithTag,
				Version: operatorImageTag,
			},
		},
		{
			name: "no image tag, use latest version",
			mock: func(env *mock_env.MockInterface, oc *api.OpenShiftCluster) {
				env.EXPECT().
					AROOperatorImage().
					Return(operatorImageUntagged)
			},
			clusterVersion: "4.10.0",
			expected: deploymentData{
				Image:   operatorImageUntagged,
				Version: "latest",
			},
		},
		{
			name: "OperatorVersion override set",
			mock: func(env *mock_env.MockInterface, oc *api.OpenShiftCluster) {
				env.EXPECT().
					AROOperatorImage().
					Return(operatorImageUntagged)
				env.EXPECT().
					ACRDomain().
					Return("docker.io")

				oc.Properties.OperatorVersion = "override"
			},
			clusterVersion: "4.10.0",
			expected: deploymentData{
				Image:   "docker.io/aro:override",
				Version: "override",
			},
		},
		{
			name: "version supports pod security admission",
			mock: func(env *mock_env.MockInterface, oc *api.OpenShiftCluster) {
				env.EXPECT().
					AROOperatorImage().
					Return(operatorImageWithTag)
			},
			clusterVersion: "4.11.0",
			expected: deploymentData{
				Image:                        operatorImageWithTag,
				Version:                      operatorImageTag,
				SupportsPodSecurityAdmission: true,
			},
		},
		{
			name: "workload identity detected",
			mock: func(env *mock_env.MockInterface, oc *api.OpenShiftCluster) {
				env.EXPECT().
					AROOperatorImage().
					Return(operatorImageWithTag)
				// set so that UsesWorkloadIdentity() returns true
				oc.Properties.PlatformWorkloadIdentityProfile = &api.PlatformWorkloadIdentityProfile{}
			},
			clusterVersion: "4.10.0",
			expected: deploymentData{
				Image:                  operatorImageWithTag,
				Version:                operatorImageTag,
				UsesWorkloadIdentity:   true,
				TokenVolumeMountPath:   filepath.Dir(pkgoperator.OperatorTokenFile),
				FederatedTokenFilePath: pkgoperator.OperatorTokenFile,
			},
		},
		{
			name: "service principal detected",
			mock: func(env *mock_env.MockInterface, oc *api.OpenShiftCluster) {
				env.EXPECT().
					AROOperatorImage().
					Return(operatorImageWithTag)
				// set so that UsesWorkloadIdentity() returns false
				oc.Properties.ServicePrincipalProfile = &api.ServicePrincipalProfile{}
			},
			clusterVersion: "4.10.0",
			expected: deploymentData{
				Image:                operatorImageWithTag,
				Version:              operatorImageTag,
				UsesWorkloadIdentity: false,
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, log := testlog.LogForTesting(t)

			ctx := context.Background()
			controller := gomock.NewController(t)

			env := mock_env.NewMockInterface(controller)
			env.EXPECT().IsLocalDevelopmentMode().Return(tt.expected.IsLocalDevelopment).AnyTimes()

			oc := &api.OpenShiftCluster{Properties: api.OpenShiftClusterProperties{}}
			tt.mock(env, oc)

			cv := &configv1.ClusterVersion{
				ObjectMeta: metav1.ObjectMeta{
					Name: "version",
				},
				Spec: configv1.ClusterVersionSpec{},
				Status: configv1.ClusterVersionStatus{
					History: []configv1.UpdateHistory{
						{
							State:   configv1.CompletedUpdate,
							Version: tt.clusterVersion,
						},
					},
				},
			}

			o := operator{
				oc:     oc,
				env:    env,
				client: clienthelper.NewWithClient(log, testclienthelper.NewAROFakeClientBuilder(cv).Build()),
			}

			deploymentData, err := o.createDeploymentData(ctx)
			utilerror.AssertErrorMessage(t, err, tt.wantErr)
			if !reflect.DeepEqual(deploymentData, tt.expected) {
				t.Errorf("actual deployment: %v, expected %v", deploymentData, tt.expected)
			}
		})
	}
}

func TestOperatorVersion(t *testing.T) {
	type test struct {
		name           string
		clusterVersion string
		oc             func() *api.OpenShiftClusterProperties
		wantVersion    string
		wantPullspec   string
	}

	for _, tt := range []*test{
		{
			name:           "default",
			clusterVersion: "4.10.0",
			oc: func() *api.OpenShiftClusterProperties {
				return &api.OpenShiftClusterProperties{}
			},
			wantVersion:  "latest",
			wantPullspec: "defaultaroimagefromenv",
		},
		{
			name:           "overridden",
			clusterVersion: "4.10.0",
			oc: func() *api.OpenShiftClusterProperties {
				return &api.OpenShiftClusterProperties{
					OperatorVersion: "v20220101.0",
				}
			},
			wantVersion:  "v20220101.0",
			wantPullspec: "intsvcdomain/aro:v20220101.0",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			oc := tt.oc()

			controller := gomock.NewController(t)

			_env := mock_env.NewMockInterface(controller)
			_env.EXPECT().ACRDomain().AnyTimes().Return("intsvcdomain")
			_env.EXPECT().AROOperatorImage().AnyTimes().Return("defaultaroimagefromenv")
			_env.EXPECT().IsLocalDevelopmentMode().AnyTimes().Return(false)

			cv := &configv1.ClusterVersion{
				ObjectMeta: metav1.ObjectMeta{
					Name: "version",
				},
				Spec: configv1.ClusterVersionSpec{},
				Status: configv1.ClusterVersionStatus{
					History: []configv1.UpdateHistory{
						{
							State:   configv1.CompletedUpdate,
							Version: tt.clusterVersion,
						},
					},
				},
			}

			_, log := testlog.LogForTesting(t)
			builder := testclienthelper.NewAROFakeClientBuilder(cv)
			ch := clienthelper.NewWithClient(log, testclienthelper.NewHookingClient(builder.Build()))

			o := &operator{
				oc:     &api.OpenShiftCluster{Properties: *oc},
				env:    _env,
				client: ch,
			}

			staticResources, err := o.createObjects(ctx)
			if err != nil {
				t.Error(err)
			}

			var deployments []*appsv1.Deployment
			for _, i := range staticResources {
				if d, ok := i.(*appsv1.Deployment); ok {
					deployments = append(deployments, d)
				}
			}

			if len(deployments) != 2 {
				t.Errorf("found %d deployments, not 2", len(deployments))
			}

			for _, d := range deployments {
				if d.Labels["version"] != tt.wantVersion {
					t.Errorf("Got %q, not %q for label \"version\"", d.Labels["version"], tt.wantVersion)
				}

				if len(d.Spec.Template.Spec.Containers) != 1 {
					t.Errorf("found %d containers, not 1", len(d.Spec.Template.Spec.Containers))
				}

				image := d.Spec.Template.Spec.Containers[0].Image
				if image != tt.wantPullspec {
					t.Errorf("Got %q, not %q for the image", image, tt.wantPullspec)
				}
			}
		})
	}
}

func TestOperatorResourceRequests(t *testing.T) {
	controller := gomock.NewController(t)

	_env := mock_env.NewMockInterface(controller)
	_env.EXPECT().ACRDomain().AnyTimes().Return("intsvcdomain")
	_env.EXPECT().AROOperatorImage().AnyTimes().Return("defaultaroimagefromenv")
	_env.EXPECT().IsLocalDevelopmentMode().AnyTimes().Return(false)

	cv := &configv1.ClusterVersion{
		ObjectMeta: metav1.ObjectMeta{
			Name: "version",
		},
		Status: configv1.ClusterVersionStatus{
			History: []configv1.UpdateHistory{
				{
					State:   configv1.CompletedUpdate,
					Version: "4.10.0",
				},
			},
		},
	}

	_, log := testlog.LogForTesting(t)
	builder := testclienthelper.NewAROFakeClientBuilder(cv)
	ch := clienthelper.NewWithClient(log, testclienthelper.NewHookingClient(builder.Build()))

	o := &operator{
		oc:     &api.OpenShiftCluster{Properties: api.OpenShiftClusterProperties{}},
		env:    _env,
		client: ch,
	}

	staticResources, err := o.createObjects(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	deployments := map[string]*appsv1.Deployment{}
	for _, i := range staticResources {
		if d, ok := i.(*appsv1.Deployment); ok {
			deployments[d.Name] = d
		}
	}

	for _, tt := range []struct {
		name       string
		wantCPU    resource.Quantity
		wantMemory resource.Quantity
	}{
		{
			name:       "aro-operator-master",
			wantCPU:    resource.MustParse("10m"),
			wantMemory: resource.MustParse("250Mi"),
		},
		{
			name:       "aro-operator-worker",
			wantCPU:    resource.MustParse("10m"),
			wantMemory: resource.MustParse("100Mi"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, ok := deployments[tt.name]
			if !ok {
				t.Fatalf("deployment %q not found", tt.name)
			}

			if len(d.Spec.Template.Spec.Containers) != 1 {
				t.Fatalf("found %d containers, expected 1", len(d.Spec.Template.Spec.Containers))
			}

			reqs := d.Spec.Template.Spec.Containers[0].Resources
			if reqs.Requests == nil {
				t.Fatal("resource requests not set")
			}

			if !reqs.Requests.Cpu().Equal(tt.wantCPU) {
				t.Errorf("CPU request: got %s, want %s", reqs.Requests.Cpu(), tt.wantCPU.String())
			}
			if !reqs.Requests.Memory().Equal(tt.wantMemory) {
				t.Errorf("memory request: got %s, want %s", reqs.Requests.Memory(), tt.wantMemory.String())
			}
			if len(reqs.Limits) != 0 {
				t.Errorf("resource limits should not be set, got %v", reqs.Limits)
			}
		})
	}
}

func TestCheckOperatorDeploymentVersion(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name           string
		deployment     *appsv1.Deployment
		desiredVersion string
		want           bool
		wantErrMsg     string
	}{
		{
			name: "arooperator deployment has correct version",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "arooperator-deploy",
					Namespace: "openshift-azure-operator",
					Labels: map[string]string{
						"version": "abcde",
					},
				},
			},
			desiredVersion: "abcde",
			want:           true,
		},
		{
			name: "arooperator deployment has incorrect version",
			deployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "arooperator-deploy",
					Namespace: "openshift-azure-operator",
					Labels: map[string]string{
						"version": "unknown",
					},
				},
			},
			desiredVersion: "abcde",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, log := testlog.LogForTesting(t)
			builder := testclienthelper.NewAROFakeClientBuilder(tt.deployment)
			ch := clienthelper.NewWithClient(log, testclienthelper.NewHookingClient(builder.Build()))

			got, err := checkOperatorDeploymentVersion(
				ctx, ch,
				types.NamespacedName{Namespace: "openshift-azure-operator", Name: tt.deployment.Name},
				tt.desiredVersion,
			)
			utilerror.AssertErrorMessage(t, err, tt.wantErrMsg)

			if tt.want != got {
				t.Fatalf("error with CheckOperatorDeploymentVersion test %s: got %v wanted %v", tt.name, got, tt.want)
			}
		})
	}
}

func TestCheckPodImageVersion(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name           string
		pod            *corev1.Pod
		desiredVersion string
		want           bool
		wantErrMsg     string
	}{
		{
			name: "arooperator pod has correct image version",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "arooperator-pod",
					Namespace: "openshift-azure-operator",
					Labels: map[string]string{
						"app": "arooperator-pod",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Image: "random-image:abcde",
						},
					},
				},
			},
			desiredVersion: "abcde",
			want:           true,
		},
		{
			name: "arooperator pod has incorrect image version",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "arooperator-pod",
					Namespace: "openshift-azure-operator",
					Labels: map[string]string{
						"app": "arooperator-pod",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Image: "random-image:unknown",
						},
					},
				},
			},
			desiredVersion: "abcde",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, log := testlog.New()
			builder := testclienthelper.NewAROFakeClientBuilder(tt.pod)
			ch := clienthelper.NewWithClient(log, testclienthelper.NewHookingClient(builder.Build()))

			got, err := checkPodImageVersion(ctx, ch, tt.pod.Name, tt.desiredVersion)
			utilerror.AssertErrorMessage(t, err, tt.wantErrMsg)

			if tt.want != got {
				t.Fatalf("error with CheckPodImageVersion test %s: got %v wanted %v", tt.name, got, tt.want)
			}
		})
	}
}

func TestEnsureUpgradeAnnotation(t *testing.T) {
	UpgradeableTo1 := api.UpgradeableTo("4.14.59")

	for _, tt := range []struct {
		name                 string
		cluster              api.OpenShiftClusterProperties
		annotation           map[string]string
		wantAnnotation       map[string]string
		wantErr              string
		cloudCredentialsName string
	}{
		{
			name: "nil PlatformWorkloadIdentityProfile, no version persisted in cluster document",
		},
		{
			name: "non-nil ServicePrincipalProfile, no version persisted in cluster document",
			cluster: api.OpenShiftClusterProperties{
				ServicePrincipalProfile: &api.ServicePrincipalProfile{
					ClientID:     "",
					ClientSecret: "",
				},
				PlatformWorkloadIdentityProfile: &api.PlatformWorkloadIdentityProfile{},
			},
		},
		{
			name: "upgradeableto not set",
			cluster: api.OpenShiftClusterProperties{
				PlatformWorkloadIdentityProfile: &api.PlatformWorkloadIdentityProfile{
					UpgradeableTo: nil,
				},
			},
		},
		{
			name: "no version persisted in cluster document, persist it",
			cluster: api.OpenShiftClusterProperties{
				PlatformWorkloadIdentityProfile: &api.PlatformWorkloadIdentityProfile{
					UpgradeableTo: &UpgradeableTo1,
				},
			},
			annotation: nil,
			wantAnnotation: map[string]string{
				"cloudcredential.openshift.io/upgradeable-to": "4.14.59",
			},
		},
		{
			name: "cloud credential 'cluster' doesn't exist",
			cluster: api.OpenShiftClusterProperties{
				PlatformWorkloadIdentityProfile: &api.PlatformWorkloadIdentityProfile{
					UpgradeableTo: &UpgradeableTo1,
				},
			},
			cloudCredentialsName: "oh_no",
			annotation:           nil,
			wantAnnotation:       nil,
			wantErr:              `cloudcredentials.operator.openshift.io "cluster" not found`,
		},
		{
			name: "version persisted in cluster document, replace it",
			cluster: api.OpenShiftClusterProperties{
				PlatformWorkloadIdentityProfile: &api.PlatformWorkloadIdentityProfile{
					UpgradeableTo: &UpgradeableTo1,
				},
			},
			annotation: map[string]string{
				"cloudcredential.openshift.io/upgradeable-to": "4.14.02",
			},
			wantAnnotation: map[string]string{
				"cloudcredential.openshift.io/upgradeable-to": "4.14.59",
			},
		},
		{
			name: "annotations exist, append the upgradeable annotation",
			cluster: api.OpenShiftClusterProperties{
				PlatformWorkloadIdentityProfile: &api.PlatformWorkloadIdentityProfile{
					UpgradeableTo: &UpgradeableTo1,
				},
			},
			annotation: map[string]string{
				"foo": "bar",
			},
			wantAnnotation: map[string]string{
				"foo": "bar",
				"cloudcredential.openshift.io/upgradeable-to": "4.14.59",
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			_, log := testlog.New()

			controller := gomock.NewController(t)

			env := mock_env.NewMockInterface(controller)

			oc := &api.OpenShiftCluster{
				Properties: tt.cluster,
			}

			if tt.cloudCredentialsName == "" {
				tt.cloudCredentialsName = "cluster"
			}

			cloudcredentialobject := &operatorv1.CloudCredential{
				ObjectMeta: metav1.ObjectMeta{
					Name:        tt.cloudCredentialsName,
					Annotations: tt.annotation,
				},
			}
			builder := testclienthelper.NewAROFakeClientBuilder(cloudcredentialobject)
			ch := clienthelper.NewWithClient(log, testclienthelper.NewHookingClient(builder.Build()))

			o := operator{
				oc:     oc,
				env:    env,
				client: ch,
			}

			err := o.EnsureUpgradeAnnotation(ctx)
			utilerror.AssertErrorMessage(t, err, tt.wantErr)
			result := &operatorv1.CloudCredentialList{}
			err = ch.List(ctx, result)
			if err != nil {
				t.Error(err)
			}
			for _, v := range result.Items {
				actualAnnotations := v.Annotations
				if !reflect.DeepEqual(actualAnnotations, tt.wantAnnotation) {
					t.Errorf("actual annotation: %v, wanted %v", tt.annotation, tt.wantAnnotation)
				}
			}
		})
	}
}

func TestGenerateOperatorIdentitySecret(t *testing.T) {
	tests := []struct {
		Name           string
		Operator       *operator
		ExpectedSecret *corev1.Secret
	}{
		{
			Name: "valid cluster operator",
			Operator: &operator{
				oc: &api.OpenShiftCluster{
					Location: "eastus1",
					Properties: api.OpenShiftClusterProperties{
						PlatformWorkloadIdentityProfile: &api.PlatformWorkloadIdentityProfile{
							PlatformWorkloadIdentities: map[string]api.PlatformWorkloadIdentity{
								pkgoperator.OperatorIdentityName: {
									ClientID: "11111111-1111-1111-1111-111111111111",
								},
							},
						},
					},
				},
				subscriptiondoc: &api.SubscriptionDocument{
					ID: "00000000-0000-0000-0000-000000000000",
					Subscription: &api.Subscription{
						Properties: &api.SubscriptionProperties{
							TenantID: "22222222-2222-2222-2222-222222222222",
						},
					},
				},
			},
			ExpectedSecret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      pkgoperator.OperatorIdentitySecretName,
					Namespace: pkgoperator.Namespace,
				},
				// StringData is only converted to Data in live kubernetes
				StringData: map[string]string{
					"azure_client_id":            "11111111-1111-1111-1111-111111111111",
					"azure_tenant_id":            "22222222-2222-2222-2222-222222222222",
					"azure_region":               "eastus1",
					"azure_subscription_id":      "00000000-0000-0000-0000-000000000000",
					"azure_federated_token_file": pkgoperator.OperatorTokenFile,
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			actualSecret, err := test.Operator.generateOperatorIdentitySecret()
			if err != nil {
				t.Errorf("generateOperatorIdentitySecret() %s: unexpected error: %s\n", test.Name, err)
			}

			if !reflect.DeepEqual(actualSecret, test.ExpectedSecret) {
				t.Errorf("generateOperatorIdentitySecret() %s:\nexpected:\n%+v\n\ngot:\n%+v\n", test.Name, test.ExpectedSecret, actualSecret)
			}
		})
	}
}

func TestTemplateManifests(t *testing.T) {
	tests := []struct {
		Name           string
		DeploymentData deploymentData
	}{
		{
			Name: "service principal data",
			DeploymentData: deploymentData{
				Image:                        "someImage",
				Version:                      "someVersion",
				IsLocalDevelopment:           false,
				SupportsPodSecurityAdmission: false,
				UsesWorkloadIdentity:         false,
			},
		},
		{
			Name: "workload identity data",
			DeploymentData: deploymentData{
				Image:                        "someImage",
				Version:                      "someVersion",
				IsLocalDevelopment:           false,
				SupportsPodSecurityAdmission: false,
				UsesWorkloadIdentity:         true,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			actualBytes, err := templateManifests(test.DeploymentData)
			if err != nil {
				t.Errorf("templateManifests() %s: unexpected error: %s\n", test.Name, err)
			}

			for _, fileBytes := range actualBytes {
				var resource *kruntime.Object
				err := yaml.Unmarshal(fileBytes, resource)
				if err != nil {
					t.Errorf("templateManifests() %s: unexpected error: %s\n", test.Name, err)
				}
			}
		})
	}
}

func TestTemplateManifestsAzureTokenCredentials(t *testing.T) {
	for _, tt := range []struct {
		name                      string
		usesWorkloadIdentity      bool
		wantAzureTokenCredentials string
	}{
		{
			name:                      "service principal sets AZURE_TOKEN_CREDENTIALS to EnvironmentCredential",
			usesWorkloadIdentity:      false,
			wantAzureTokenCredentials: "EnvironmentCredential",
		},
		{
			name:                      "workload identity sets AZURE_TOKEN_CREDENTIALS to WorkloadIdentityCredential",
			usesWorkloadIdentity:      true,
			wantAzureTokenCredentials: "WorkloadIdentityCredential",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := deploymentData{
				Image:                "someImage",
				Version:              "someVersion",
				UsesWorkloadIdentity: tt.usesWorkloadIdentity,
			}

			actualBytes, err := templateManifests(data)
			if err != nil {
				t.Fatal(err)
			}

			found := false
			for _, fileBytes := range actualBytes {
				var deployment appsv1.Deployment
				if err := yaml.Unmarshal(fileBytes, &deployment); err != nil {
					continue
				}
				if deployment.Kind != "Deployment" || deployment.Name != "aro-operator-master" {
					continue
				}

				for _, env := range deployment.Spec.Template.Spec.Containers[0].Env {
					if env.Name == "AZURE_TOKEN_CREDENTIALS" {
						found = true
						if env.Value != tt.wantAzureTokenCredentials {
							t.Errorf("AZURE_TOKEN_CREDENTIALS = %q, want %q", env.Value, tt.wantAzureTokenCredentials)
						}
					}
				}
			}

			if !found {
				t.Error("AZURE_TOKEN_CREDENTIALS env var not found in master deployment")
			}
		})
	}
}

func TestCredentialsRequest(t *testing.T) {
	ctx := t.Context()
	r := require.New(t)
	_, log := testlog.LogForTesting(t)

	controller := gomock.NewController(t)

	env := mock_env.NewMockInterface(controller)

	oc := &api.OpenShiftCluster{}

	builder := testclienthelper.NewAROFakeClientBuilder()
	ch := clienthelper.NewWithClient(log, testclienthelper.NewHookingClient(builder.Build()))

	o := operator{
		oc:     oc,
		env:    env,
		client: ch,
	}

	err := o.CreateOrUpdateCredentialsRequest(ctx)
	r.NoError(err)
	result := &cloudcredentialv1.CredentialsRequestList{}
	err = ch.List(ctx, result, client.InNamespace("openshift-cloud-credential-operator"))
	if err != nil {
		t.Error(err)
	}

	// Our desired CredentialRequest is made
	r.Len(result.Items, 1)
	r.Equal([]string{"aro-operator-master"}, result.Items[0].Spec.ServiceAccountNames)
}

func TestClusterObject(t *testing.T) {
	const (
		masterSubnetID   = "/subscriptions/sub-id/resourceGroups/rg/providers/Microsoft.Network/virtualNetworks/vnet/subnets/master"
		clusterID        = "test-cluster-id"
		clusterRGID      = "test-cluster-rg-id"
		location         = "eastus"
		subscriptionID   = "sub-id"
		resourceGroup    = "rp-rg"
		acrDomain        = "arosvc.azurecr.io"
		envType          = "production"
		rpParentDomain   = "aro.azure.com"
		gatewayRG        = "gw-rg"
		storageAcct      = "testregistry"
		gatewayIP        = "10.0.0.1"
		ingressIP        = "1.2.3.4"
		apiIntIP         = "10.0.0.2"
		infraID          = "test-infra"
		storageSuffix    = "testsuffix"
		gatewayEnvDomain = "gateway.eastus.aro.azure.com"
		envDomain        = "test.aroenv.com"
	)

	vnetID := "/subscriptions/sub-id/resourceGroups/rg/providers/Microsoft.Network/virtualNetworks/vnet"
	rpPESubnet := "/subscriptions/" + subscriptionID + "/resourceGroups/" + resourceGroup + "/providers/Microsoft.Network/virtualNetworks/rp-pe-vnet-001/subnets/rp-pe-subnet"
	rpSubnet := "/subscriptions/" + subscriptionID + "/resourceGroups/" + resourceGroup + "/providers/Microsoft.Network/virtualNetworks/rp-vnet/subnets/rp-subnet"
	gwSubnet := "/subscriptions/" + subscriptionID + "/resourceGroups/" + gatewayRG + "/providers/Microsoft.Network/virtualNetworks/gateway-vnet/subnets/gateway-subnet"

	internetCheckerURLs := []string{
		"https://" + acrDomain + "/",
		azureclient.PublicCloud.ActiveDirectoryEndpoint,
		azureclient.PublicCloud.ResourceManagerEndpoint,
		azureclient.PublicCloud.GenevaMonitoringEndpoint,
	}

	baseEnvSetup := func(env *mock_env.MockInterface) {
		env.EXPECT().ACRDomain().Return(acrDomain).AnyTimes()
		env.EXPECT().Environment().Return(&azureclient.PublicCloud).AnyTimes()
		env.EXPECT().Location().Return(location).AnyTimes()
		env.EXPECT().SubscriptionID().Return(subscriptionID).AnyTimes()
		env.EXPECT().ResourceGroup().Return(resourceGroup).AnyTimes()
		env.EXPECT().EnvironmentType().Return(envType)
	}

	newOC := func() *api.OpenShiftCluster {
		return &api.OpenShiftCluster{
			ID: clusterID,
			Properties: api.OpenShiftClusterProperties{
				MasterProfile:  api.MasterProfile{SubnetID: masterSubnetID},
				ClusterProfile: api.ClusterProfile{Domain: "example.com", ResourceGroupID: clusterRGID},
				IngressProfiles: []api.IngressProfile{
					{Name: "default", IP: ingressIP},
				},
				APIServerProfile:                api.APIServerProfile{IntIP: apiIntIP},
				InfraID:                         infraID,
				StorageSuffix:                   storageSuffix,
				ImageRegistryStorageAccountName: storageAcct,
			},
		}
	}

	type expectedOpts struct {
		domain                 string
		serviceSubnets         []string
		gatewayDomains         []string
		gatewayTelemetryDomain string
		gatewayPrivateEPIP     string
		operatorFlags          arov1alpha1.OperatorFlags
	}
	buildExpected := func(opts expectedOpts) *arov1alpha1.Cluster {
		return &arov1alpha1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: arov1alpha1.SingletonClusterName},
			Spec: arov1alpha1.ClusterSpec{
				ResourceID:               clusterID,
				ClusterResourceGroupID:   clusterRGID,
				Domain:                   opts.domain,
				ACRDomain:                acrDomain,
				AZEnvironment:            azureclient.PublicCloud.Name,
				Location:                 location,
				InfraID:                  infraID,
				StorageSuffix:            storageSuffix,
				VnetID:                   vnetID,
				ServiceSubnets:           opts.serviceSubnets,
				InternetChecker:          arov1alpha1.InternetCheckerSpec{URLs: internetCheckerURLs},
				APIIntIP:                 apiIntIP,
				IngressIP:                ingressIP,
				GatewayPrivateEndpointIP: opts.gatewayPrivateEPIP,
				GatewayDomains:           opts.gatewayDomains,
				GatewayTelemetryDomain:   opts.gatewayTelemetryDomain,
				OperatorFlags:            opts.operatorFlags,
			},
		}
	}

	baseFlags := arov1alpha1.OperatorFlags{"aro.environment": envType}

	for _, tt := range []struct {
		name        string
		oc          *api.OpenShiftCluster
		mockSetup   func(*mock_env.MockInterface)
		wantCluster *arov1alpha1.Cluster
		wantErrMsg  string
	}{
		// ── Error cases ───────────────────────────────────────────────────────────
		{
			name: "invalid subnetID returns error",
			oc: &api.OpenShiftCluster{
				Properties: api.OpenShiftClusterProperties{
					MasterProfile: api.MasterProfile{SubnetID: "not-a-valid-subnet-id"},
				},
			},
			mockSetup:  func(_ *mock_env.MockInterface) {},
			wantErrMsg: `subnet ID "not-a-valid-subnet-id" has incorrect length`,
		},
		{
			name: "no IngressProfiles returns error",
			oc: &api.OpenShiftCluster{
				Properties: api.OpenShiftClusterProperties{
					MasterProfile:  api.MasterProfile{SubnetID: masterSubnetID},
					ClusterProfile: api.ClusterProfile{Domain: "example.com"},
				},
			},
			mockSetup:  func(_ *mock_env.MockInterface) {},
			wantErrMsg: "no Ingress Profiles found",
		},

		// ── Gateway / GatewayPrivateEndpointIP combinations ──────────────────────
		{
			name:      "(theoretically shouldn't happen after rollout of OTEL logging stack) gateway disabled, no GatewayPrivateEndpointIP: neither GatewayDomains nor GatewayTelemetryDomain populated",
			oc:        newOC(),
			mockSetup: baseEnvSetup,
			wantCluster: buildExpected(expectedOpts{
				domain:         "example.com",
				serviceSubnets: []string{rpPESubnet, rpSubnet},
				gatewayDomains: []string{},
				operatorFlags:  baseFlags,
			}),
		},
		{
			name: "(theoretically shouldn't happen) gateway enabled, no GatewayPrivateEndpointIP: GatewayDomains and service subnet added, no GatewayTelemetryDomain",
			oc: func() *api.OpenShiftCluster {
				oc := newOC()
				oc.Properties.FeatureProfile.GatewayEnabled = true
				return oc
			}(),
			mockSetup: func(env *mock_env.MockInterface) {
				baseEnvSetup(env)
				env.EXPECT().GatewayResourceGroup().Return(gatewayRG)
				env.EXPECT().GatewayDomains().Return([]string{gatewayEnvDomain})
			},
			wantCluster: buildExpected(expectedOpts{
				domain:         "example.com",
				serviceSubnets: []string{rpPESubnet, rpSubnet, gwSubnet},
				gatewayDomains: []string{gatewayEnvDomain, storageAcct + ".blob." + azureclient.PublicCloud.StorageEndpointSuffix},
				operatorFlags:  baseFlags,
			}),
		},
		{
			name: "gateway disabled, GatewayPrivateEndpointIP set: GatewayTelemetryDomain populated, GatewayDomains empty",
			oc: func() *api.OpenShiftCluster {
				oc := newOC()
				oc.Properties.NetworkProfile.GatewayPrivateEndpointIP = gatewayIP
				return oc
			}(),
			mockSetup: func(env *mock_env.MockInterface) {
				baseEnvSetup(env)
				env.EXPECT().RPParentDomainName().Return(rpParentDomain)
			},
			wantCluster: buildExpected(expectedOpts{
				domain:                 "example.com",
				serviceSubnets:         []string{rpPESubnet, rpSubnet},
				gatewayDomains:         []string{},
				gatewayTelemetryDomain: "telemetry." + location + "." + rpParentDomain,
				gatewayPrivateEPIP:     gatewayIP,
				operatorFlags:          baseFlags,
			}),
		},
		{
			name: "gateway enabled and GatewayPrivateEndpointIP set: GatewayDomains and GatewayTelemetryDomain both populated",
			oc: func() *api.OpenShiftCluster {
				oc := newOC()
				oc.Properties.FeatureProfile.GatewayEnabled = true
				oc.Properties.NetworkProfile.GatewayPrivateEndpointIP = gatewayIP
				return oc
			}(),
			mockSetup: func(env *mock_env.MockInterface) {
				baseEnvSetup(env)
				env.EXPECT().RPParentDomainName().Return(rpParentDomain)
				env.EXPECT().GatewayResourceGroup().Return(gatewayRG)
				env.EXPECT().GatewayDomains().Return([]string{gatewayEnvDomain})
			},
			wantCluster: buildExpected(expectedOpts{
				domain:                 "example.com",
				serviceSubnets:         []string{rpPESubnet, rpSubnet, gwSubnet},
				gatewayDomains:         []string{gatewayEnvDomain, storageAcct + ".blob." + azureclient.PublicCloud.StorageEndpointSuffix},
				gatewayTelemetryDomain: "telemetry." + location + "." + rpParentDomain,
				gatewayPrivateEPIP:     gatewayIP,
				operatorFlags:          baseFlags,
			}),
		},

		// ── Domain expansion ──────────────────────────────────────────────────────
		{
			name: "domain without a dot is expanded using env.Domain()",
			oc: func() *api.OpenShiftCluster {
				oc := newOC()
				oc.Properties.ClusterProfile.Domain = "shortdomain"
				return oc
			}(),
			mockSetup: func(env *mock_env.MockInterface) {
				baseEnvSetup(env)
				env.EXPECT().Domain().Return(envDomain)
			},
			wantCluster: buildExpected(expectedOpts{
				domain:         "shortdomain." + envDomain,
				serviceSubnets: []string{rpPESubnet, rpSubnet},
				gatewayDomains: []string{},
				operatorFlags:  baseFlags,
			}),
		},

		// ── OperatorFlags handling ────────────────────────────────────────────────
		{
			name: "pre-existing aro.environment in OperatorFlags is not overwritten, EnvironmentType() is not called",
			oc: func() *api.OpenShiftCluster {
				oc := newOC()
				oc.Properties.OperatorFlags = api.OperatorFlags{"aro.environment": "original-value"}
				return oc
			}(),
			// EnvironmentType() must NOT be called when aro.environment already exists.
			mockSetup: func(env *mock_env.MockInterface) {
				env.EXPECT().ACRDomain().Return(acrDomain).AnyTimes()
				env.EXPECT().Environment().Return(&azureclient.PublicCloud).AnyTimes()
				env.EXPECT().Location().Return(location).AnyTimes()
				env.EXPECT().SubscriptionID().Return(subscriptionID).AnyTimes()
				env.EXPECT().ResourceGroup().Return(resourceGroup).AnyTimes()
			},
			wantCluster: buildExpected(expectedOpts{
				domain:         "example.com",
				serviceSubnets: []string{rpPESubnet, rpSubnet},
				gatewayDomains: []string{},
				operatorFlags:  arov1alpha1.OperatorFlags{"aro.environment": "original-value"},
			}),
		},
		{
			name: "OperatorFlags with other keys but no aro.environment: aro.environment added, other keys preserved",
			oc: func() *api.OpenShiftCluster {
				oc := newOC()
				oc.Properties.OperatorFlags = api.OperatorFlags{"some.flag": "some-value"}
				return oc
			}(),
			mockSetup: baseEnvSetup,
			wantCluster: buildExpected(expectedOpts{
				domain:         "example.com",
				serviceSubnets: []string{rpPESubnet, rpSubnet},
				gatewayDomains: []string{},
				operatorFlags:  arov1alpha1.OperatorFlags{"some.flag": "some-value", "aro.environment": envType},
			}),
		},

		// ── Workload identity (MIWI) ─────────────────────────────────────────────
		{
			name: "workload identity cluster disables StorageAccounts controller",
			oc: func() *api.OpenShiftCluster {
				oc := newOC()
				oc.Properties.PlatformWorkloadIdentityProfile = &api.PlatformWorkloadIdentityProfile{}
				oc.Properties.ServicePrincipalProfile = nil
				return oc
			}(),
			mockSetup: baseEnvSetup,
			wantCluster: buildExpected(expectedOpts{
				domain:         "example.com",
				serviceSubnets: []string{rpPESubnet, rpSubnet},
				gatewayDomains: []string{},
				operatorFlags:  arov1alpha1.OperatorFlags{"aro.environment": envType, pkgoperator.StorageAccountsEnabled: pkgoperator.FlagFalse},
			}),
		},
		{
			name: "non-workload identity cluster does not disable StorageAccounts controller",
			oc: func() *api.OpenShiftCluster {
				oc := newOC()
				oc.Properties.ServicePrincipalProfile = &api.ServicePrincipalProfile{}
				return oc
			}(),
			mockSetup: baseEnvSetup,
			wantCluster: buildExpected(expectedOpts{
				domain:         "example.com",
				serviceSubnets: []string{rpPESubnet, rpSubnet},
				gatewayDomains: []string{},
				operatorFlags:  baseFlags,
			}),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			controller := gomock.NewController(t)
			env := mock_env.NewMockInterface(controller)
			tt.mockSetup(env)

			o := &operator{oc: tt.oc, env: env}

			cluster, err := o.clusterObject()
			utilerror.AssertErrorMessage(t, err, tt.wantErrMsg)

			if diff := cmp.Diff(tt.wantCluster, cluster); diff != "" {
				t.Errorf("clusterObject() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
