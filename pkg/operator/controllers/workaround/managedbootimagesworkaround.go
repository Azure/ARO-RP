package workaround

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sirupsen/logrus"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1 "github.com/openshift/api/config/v1"
	operatorv1 "github.com/openshift/api/operator/v1"

	"github.com/Azure/ARO-RP/pkg/operator"
	arov1alpha1 "github.com/Azure/ARO-RP/pkg/operator/apis/aro.openshift.io/v1alpha1"
	"github.com/Azure/ARO-RP/pkg/util/version"
)

const machineConfigurationName = "cluster"

// managedBootImagesWorkaround records an explicit worker MachineSet boot image
// choice on MachineConfiguration/cluster.
//
// OpenShift 4.21 blocks a non-forced upgrade to 4.22 on Azure when
// spec.managedBootImages has no machinesets entry (AdminAckRequired). Status
// showing mode None is only the platform default and does not clear the gate.
// mode All is the explicit opt-in: it adopts the OpenShift 4.22 default where
// the MCO keeps worker MachineSet boot images up to date. MCO-managed boot
// images were confirmed not to trip MCO boot image skew enforcement or the ARO
// operator's MachineValid image publisher/offer check on marketplace-image
// clusters (ARO-30849). An entry that is already present, of any mode, is an
// explicit choice and is left alone.
type managedBootImagesWorkaround struct {
	log    *logrus.Entry
	client client.Client
}

var _ Workaround = &managedBootImagesWorkaround{}

func NewManagedBootImagesWorkaround(log *logrus.Entry, client client.Client) *managedBootImagesWorkaround {
	return &managedBootImagesWorkaround{log: log, client: client}
}

// Name implements [Workaround].
func (w *managedBootImagesWorkaround) Name() string {
	return "MachineConfiguration managedBootImages opt-in for worker MachineSets"
}

// IsRequired implements [Workaround].
//
// It is required on 4.21 only. Before 4.21 the field is not part of the upgrade
// gate. On 4.22 and later an empty spec already means the platform default,
// which is worker boot image updates enabled, so nothing needs to be written.
// It is also not applied while the cluster is upgrading.
func (w *managedBootImagesWorkaround) IsRequired(ctx context.Context, clusterVersion version.Version, cluster *arov1alpha1.Cluster) (bool, error) {
	if !managedBootImagesEnabled(cluster.Spec.OperatorFlags) {
		return false, nil
	}

	if clusterVersion.Lt(version.NewVersion(4, 21, 0)) || !clusterVersion.Lt(version.NewVersion(4, 22, 0)) {
		return false, nil
	}

	cv := &configv1.ClusterVersion{}
	err := w.client.Get(ctx, types.NamespacedName{Name: "version"}, cv)
	if err != nil {
		return false, fmt.Errorf("error getting the ClusterVersion: %w", err)
	}

	return !version.IsClusterUpgrading(cv), nil
}

// managedBootImagesEnabled reports whether the workaround is enabled. Unlike most
// operator flags, an absent flag means enabled: existing clusters keep their
// persisted operator flags and never receive new defaults, so treating a missing
// key as false would leave the repair off on exactly the clusters that need it.
// Only an explicit value can turn it off.
func managedBootImagesEnabled(flags arov1alpha1.OperatorFlags) bool {
	if _, ok := flags[operator.ManagedBootImagesWorkaroundEnabled]; !ok {
		return true
	}

	return flags.GetSimpleBoolean(operator.ManagedBootImagesWorkaroundEnabled)
}

// Ensure implements [Workaround]. It appends a worker MachineSet manager with
// mode All when that resource is absent. Control plane machine sets and any
// existing worker entry are not changed.
func (w *managedBootImagesWorkaround) Ensure(ctx context.Context) error {
	mc := &operatorv1.MachineConfiguration{}
	err := w.client.Get(ctx, types.NamespacedName{Name: machineConfigurationName}, mc)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return fmt.Errorf("getting MachineConfiguration %s: %w", machineConfigurationName, err)
		}
		return err
	}

	if hasMachineSetManager(mc.Spec.ManagedBootImages.MachineManagers) {
		return nil
	}

	w.log.Info("setting MachineConfiguration worker MachineSet boot image management to All")
	managers := append(mc.Spec.ManagedBootImages.MachineManagers, operatorv1.MachineManager{
		Resource: operatorv1.MachineSets,
		APIGroup: operatorv1.MachineAPI,
		Selection: operatorv1.MachineManagerSelector{
			Mode: operatorv1.All,
		},
	})
	// A full Update reserializes nodeDisruptionPolicy. Its Go fields have no
	// omitempty, so an unset sshkey is written back as actions: null and the
	// API rejects the whole object (sshkey.actions is required). Patch only
	// the boot image list.
	patchBytes, err := managedBootImagesPatch(mc.ResourceVersion, managers)
	if err != nil {
		return err
	}
	return w.client.Patch(ctx, mc, client.RawPatch(types.MergePatchType, patchBytes))
}

// managedBootImagesPatch returns a merge patch that replaces the machine manager
// list. A merge patch replaces lists wholesale, so it carries the resourceVersion
// that was read: if the object has changed since (the read may also come from a
// stale cache), the API server rejects the patch with a conflict instead of
// overwriting the newer entries, and the reconcile is retried.
func managedBootImagesPatch(resourceVersion string, managers []operatorv1.MachineManager) ([]byte, error) {
	patchBytes, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"resourceVersion": resourceVersion,
		},
		"spec": map[string]any{
			"managedBootImages": map[string]any{
				"machineManagers": managers,
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encoding MachineConfiguration patch: %w", err)
	}
	return patchBytes, nil
}

// Remove implements [Workaround]. The spec entry is intentionally never removed.
// Removing it would put a 4.21 cluster back behind the upgrade gate, and on 4.22
// it would discard an explicit choice.
func (w *managedBootImagesWorkaround) Remove(ctx context.Context) error {
	return nil
}

func hasMachineSetManager(managers []operatorv1.MachineManager) bool {
	for _, manager := range managers {
		if manager.Resource == operatorv1.MachineSets && manager.APIGroup == operatorv1.MachineAPI {
			return true
		}
	}
	return false
}
