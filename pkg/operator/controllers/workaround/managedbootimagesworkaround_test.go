package workaround

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1 "github.com/openshift/api/config/v1"
	operatorv1 "github.com/openshift/api/operator/v1"

	"github.com/Azure/ARO-RP/pkg/operator"
	arov1alpha1 "github.com/Azure/ARO-RP/pkg/operator/apis/aro.openshift.io/v1alpha1"
	"github.com/Azure/ARO-RP/pkg/util/version"
	testclienthelper "github.com/Azure/ARO-RP/test/util/clienthelper"
	testlog "github.com/Azure/ARO-RP/test/util/log"
)

func completedClusterVersion(ver string) *configv1.ClusterVersion {
	return &configv1.ClusterVersion{
		ObjectMeta: metav1.ObjectMeta{Name: "version"},
		Status: configv1.ClusterVersionStatus{
			History: []configv1.UpdateHistory{{
				State:   configv1.CompletedUpdate,
				Version: ver,
			}},
		},
	}
}

func upgradingClusterVersion() *configv1.ClusterVersion {
	return &configv1.ClusterVersion{
		ObjectMeta: metav1.ObjectMeta{Name: "version"},
		Status: configv1.ClusterVersionStatus{
			History: []configv1.UpdateHistory{
				{State: configv1.PartialUpdate, Version: "4.22.0"},
				{State: configv1.CompletedUpdate, Version: "4.21.22"},
			},
		},
	}
}

func machineConfiguration(managers ...operatorv1.MachineManager) *operatorv1.MachineConfiguration {
	return &operatorv1.MachineConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: machineConfigurationName},
		Spec: operatorv1.MachineConfigurationSpec{
			ManagedBootImages: operatorv1.ManagedBootImages{
				MachineManagers: managers,
			},
		},
	}
}

func workerMachineSetManager(mode operatorv1.MachineManagerSelectorMode) operatorv1.MachineManager {
	return operatorv1.MachineManager{
		Resource: operatorv1.MachineSets,
		APIGroup: operatorv1.MachineAPI,
		Selection: operatorv1.MachineManagerSelector{
			Mode: mode,
		},
	}
}

func partialWorkerMachineSetManager() operatorv1.MachineManager {
	m := workerMachineSetManager(operatorv1.Partial)
	m.Selection.Partial = &operatorv1.PartialSelector{
		MachineResourceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"boot-images": "managed"}},
	}
	return m
}

func TestManagedBootImagesWorkaround(t *testing.T) {
	errFail := errors.New("failed client")
	enabled := map[string]string{
		operator.ManagedBootImagesWorkaroundEnabled: operator.FlagTrue,
	}

	testCases := []struct {
		desc               string
		clusterFlags       map[string]string
		clusterVersion     version.Version
		objects            []client.Object
		addHooks           func(*testclienthelper.HookingClient)
		expectedIsRequired bool
		expectedManagers   []operatorv1.MachineManager
		expectedErr        error
	}{
		{
			desc:           "absent flag disables workaround and leaves MachineConfiguration unchanged",
			clusterFlags:   map[string]string{},
			clusterVersion: version.NewVersion(4, 21, 22),
			objects:        []client.Object{completedClusterVersion("4.21.22"), machineConfiguration()},
		},
		{
			desc: "explicitly disabled flag leaves MachineConfiguration unchanged",
			clusterFlags: map[string]string{
				operator.ManagedBootImagesWorkaroundEnabled: operator.FlagFalse,
			},
			clusterVersion: version.NewVersion(4, 21, 22),
			objects:        []client.Object{completedClusterVersion("4.21.22"), machineConfiguration()},
		},
		{
			desc:               "explicitly enabled flag opts in on a stable 4.21 cluster",
			clusterFlags:       enabled,
			clusterVersion:     version.NewVersion(4, 21, 22),
			objects:            []client.Object{completedClusterVersion("4.21.22"), machineConfiguration()},
			expectedIsRequired: true,
			expectedManagers:   []operatorv1.MachineManager{workerMachineSetManager(operatorv1.All)},
		},
		{
			desc:           "not required before 4.21",
			clusterFlags:   enabled,
			clusterVersion: version.NewVersion(4, 20, 22),
			objects:        []client.Object{machineConfiguration()},
		},
		{
			desc:           "not required on 4.22, empty spec is left empty",
			clusterFlags:   enabled,
			clusterVersion: version.NewVersion(4, 22, 0),
			objects:        []client.Object{machineConfiguration()},
		},
		{
			desc:             "not required while 4.21 is upgrading",
			clusterFlags:     enabled,
			clusterVersion:   version.NewVersion(4, 21, 22),
			objects:          []client.Object{upgradingClusterVersion(), machineConfiguration()},
			expectedManagers: nil,
		},
		{
			desc:               "get ClusterVersion error",
			clusterFlags:       enabled,
			clusterVersion:     version.NewVersion(4, 21, 22),
			expectedIsRequired: false,
			expectedErr:        errors.New("error getting the ClusterVersion"),
		},
		{
			desc:               "MachineConfiguration missing",
			clusterFlags:       enabled,
			clusterVersion:     version.NewVersion(4, 21, 22),
			objects:            []client.Object{completedClusterVersion("4.21.22")},
			expectedIsRequired: true,
			expectedErr:        errors.New("getting MachineConfiguration"),
		},
		{
			desc:               "update error",
			clusterFlags:       enabled,
			clusterVersion:     version.NewVersion(4, 21, 22),
			objects:            []client.Object{completedClusterVersion("4.21.22"), machineConfiguration()},
			expectedIsRequired: true,
			expectedErr:        errFail,
			addHooks: func(hc *testclienthelper.HookingClient) {
				hc.WithPrePatchHook(func(obj client.Object) error {
					return errFail
				})
			},
		},
		{
			desc:               "existing worker mode None is left alone",
			clusterFlags:       enabled,
			clusterVersion:     version.NewVersion(4, 21, 22),
			objects:            []client.Object{completedClusterVersion("4.21.22"), machineConfiguration(workerMachineSetManager(operatorv1.None))},
			expectedIsRequired: true,
			expectedManagers:   []operatorv1.MachineManager{workerMachineSetManager(operatorv1.None)},
		},
		{
			desc:               "existing worker mode Partial is left alone",
			clusterFlags:       enabled,
			clusterVersion:     version.NewVersion(4, 21, 22),
			objects:            []client.Object{completedClusterVersion("4.21.22"), machineConfiguration(partialWorkerMachineSetManager())},
			expectedIsRequired: true,
			expectedManagers:   []operatorv1.MachineManager{partialWorkerMachineSetManager()},
		},
		{
			desc:           "control plane entry is kept and worker opt-in is appended",
			clusterFlags:   enabled,
			clusterVersion: version.NewVersion(4, 21, 22),
			objects: []client.Object{
				completedClusterVersion("4.21.22"),
				machineConfiguration(operatorv1.MachineManager{
					Resource: operatorv1.ControlPlaneMachineSets,
					APIGroup: operatorv1.MachineAPI,
					Selection: operatorv1.MachineManagerSelector{
						Mode: operatorv1.None,
					},
				}),
			},
			expectedIsRequired: true,
			expectedManagers: []operatorv1.MachineManager{
				{
					Resource: operatorv1.ControlPlaneMachineSets,
					APIGroup: operatorv1.MachineAPI,
					Selection: operatorv1.MachineManagerSelector{
						Mode: operatorv1.None,
					},
				},
				workerMachineSetManager(operatorv1.All),
			},
		},
	}

	for _, tC := range testCases {
		t.Run(tC.desc, func(t *testing.T) {
			r := require.New(t)
			_, log := testlog.LogForTesting(t)

			cl := testclienthelper.NewHookingClient(testclienthelper.NewAROFakeClientBuilder(tC.objects...).Build())
			if tC.addHooks != nil {
				tC.addHooks(cl)
			}

			workaround := NewManagedBootImagesWorkaround(log, cl)
			isRequired, err := workaround.IsRequired(t.Context(), tC.clusterVersion, &arov1alpha1.Cluster{
				Spec: arov1alpha1.ClusterSpec{OperatorFlags: tC.clusterFlags},
			})
			if tC.expectedErr != nil && !tC.expectedIsRequired {
				r.ErrorContains(err, tC.expectedErr.Error())
				return
			}
			r.NoError(err)
			r.Equal(tC.expectedIsRequired, isRequired)

			if isRequired {
				err = workaround.Ensure(t.Context())
			} else {
				err = workaround.Remove(t.Context())
			}
			if tC.expectedErr != nil {
				r.ErrorContains(err, tC.expectedErr.Error())
				return
			}
			r.NoError(err)

			got := &operatorv1.MachineConfiguration{}
			err = cl.Get(t.Context(), types.NamespacedName{Name: machineConfigurationName}, got)
			if tC.expectedManagers == nil && len(tC.objects) == 0 {
				return
			}
			if !containsMachineConfiguration(tC.objects) && tC.expectedManagers == nil {
				return
			}
			r.NoError(err)
			r.Equal(tC.expectedManagers, got.Spec.ManagedBootImages.MachineManagers)
		})
	}
}

func TestManagedBootImagesPatchLeavesNodeDisruptionPolicy(t *testing.T) {
	r := require.New(t)
	_, log := testlog.LogForTesting(t)

	mc := machineConfiguration()
	mc.Spec.NodeDisruptionPolicy.Files = []operatorv1.NodeDisruptionPolicySpecFile{{
		Path: "/etc/foo",
		Actions: []operatorv1.NodeDisruptionPolicySpecAction{{
			Type: operatorv1.NoneSpecAction,
		}},
	}}

	cl := testclienthelper.NewHookingClient(testclienthelper.NewAROFakeClientBuilder(mc).Build())
	workaround := NewManagedBootImagesWorkaround(log, cl)
	r.NoError(workaround.Ensure(t.Context()))

	got := &operatorv1.MachineConfiguration{}
	r.NoError(cl.Get(t.Context(), types.NamespacedName{Name: machineConfigurationName}, got))
	r.Equal([]operatorv1.MachineManager{workerMachineSetManager(operatorv1.All)}, got.Spec.ManagedBootImages.MachineManagers)
	r.Equal(mc.Spec.NodeDisruptionPolicy.Files, got.Spec.NodeDisruptionPolicy.Files)
}

func TestManagedBootImagesPatchOnlyTouchesMachineManagers(t *testing.T) {
	r := require.New(t)

	patchBytes, err := managedBootImagesPatch("42", []operatorv1.MachineManager{workerMachineSetManager(operatorv1.All)})
	r.NoError(err)
	r.NotContains(string(patchBytes), "nodeDisruptionPolicy")
	r.NotContains(string(patchBytes), "sshkey")

	var patch map[string]any
	r.NoError(json.Unmarshal(patchBytes, &patch))
	spec, ok := patch["spec"].(map[string]any)
	r.True(ok)
	r.Equal([]string{"managedBootImages"}, mapKeys(spec))

	metadata, ok := patch["metadata"].(map[string]any)
	r.True(ok)
	r.Equal(map[string]any{"resourceVersion": "42"}, metadata)
}

// An explicit choice written after Ensure reads MachineConfiguration must not be
// overwritten by the stale manager list. The patch must fail with a conflict so
// that the reconcile is retried against the newer object.
func TestManagedBootImagesConcurrentChangeIsNotOverwritten(t *testing.T) {
	r := require.New(t)
	_, log := testlog.LogForTesting(t)

	fake := testclienthelper.NewAROFakeClientBuilder(machineConfiguration()).Build()
	cl := testclienthelper.NewHookingClient(fake).WithPrePatchHook(func(client.Object) error {
		mc := &operatorv1.MachineConfiguration{}
		err := fake.Get(t.Context(), types.NamespacedName{Name: machineConfigurationName}, mc)
		if err != nil {
			return err
		}
		mc.Spec.ManagedBootImages.MachineManagers = []operatorv1.MachineManager{workerMachineSetManager(operatorv1.None)}
		return fake.Update(t.Context(), mc)
	})

	err := NewManagedBootImagesWorkaround(log, cl).Ensure(t.Context())
	r.True(kerrors.IsConflict(err), "expected a conflict, got %v", err)

	got := &operatorv1.MachineConfiguration{}
	r.NoError(fake.Get(t.Context(), types.NamespacedName{Name: machineConfigurationName}, got))
	r.Equal([]operatorv1.MachineManager{workerMachineSetManager(operatorv1.None)}, got.Spec.ManagedBootImages.MachineManagers)
}

func mapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	return keys
}

func containsMachineConfiguration(objects []client.Object) bool {
	for _, obj := range objects {
		if _, ok := obj.(*operatorv1.MachineConfiguration); ok {
			return true
		}
	}
	return false
}
