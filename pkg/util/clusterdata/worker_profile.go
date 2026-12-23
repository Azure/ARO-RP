package clusterdata

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/sirupsen/logrus"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"

	"github.com/Azure/go-autorest/autorest/azure"

	machinev1beta1 "github.com/openshift/api/machine/v1beta1"
	configclient "github.com/openshift/client-go/config/clientset/versioned"
	machineclient "github.com/openshift/client-go/machine/clientset/versioned"
	operatorclient "github.com/openshift/client-go/operator/clientset/versioned"

	"github.com/Azure/ARO-RP/pkg/api"
	apisubnet "github.com/Azure/ARO-RP/pkg/api/util/subnet"
	"github.com/Azure/ARO-RP/pkg/api/validate"
	_ "github.com/Azure/ARO-RP/pkg/util/scheme"
)

type machineClientEnricher struct{}

const (
	workerMachineSetsNamespace = "openshift-machine-api"
)

func (ce machineClientEnricher) Enrich(
	ctx context.Context,
	log *logrus.Entry,
	oc *api.OpenShiftCluster,
	k8scli kubernetes.Interface,
	configcli configclient.Interface,
	machinecli machineclient.Interface,
	operatorcli operatorclient.Interface,
) error {
	r, err := azure.ParseResourceID(oc.ID)
	if err != nil {
		return err
	}

	machinesets, err := machinecli.MachineV1beta1().MachineSets(workerMachineSetsNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}

	if !validate.RxSubnetID.MatchString(oc.Properties.MasterProfile.SubnetID) {
		return fmt.Errorf("invalid master subnet ID %q", oc.Properties.MasterProfile.SubnetID)
	}

	masterVnetID, masterSubnetName, err := apisubnet.Split(oc.Properties.MasterProfile.SubnetID)
	if err != nil {
		return fmt.Errorf("parsing master subnet ID: %w", err)
	}

	masterDiskEncryptionSetID := oc.Properties.MasterProfile.DiskEncryptionSetID

	workerProfiles := make([]api.WorkerProfile, len(machinesets.Items))
	for i, machineset := range machinesets.Items {
		workerCount := 1
		if machineset.Spec.Replicas != nil {
			workerCount = int(*machineset.Spec.Replicas)
		}

		workerProfiles[i] = api.WorkerProfile{
			Name:  machineset.Name,
			Count: workerCount,
		}

		if machineset.Status.ReadyReplicas == 0 {
			log.Infof("no ready replicas in machine set %q", machineset.Name)
			continue
		}

		if machineset.Spec.Template.Spec.ProviderSpec.Value == nil {
			log.Infof("provider spec is missing in the machine set %q", machineset.Name)
			continue
		}

		machineProviderSpec, err := safeUnmarshalProviderSpec(machineset.Spec.Template.Spec.ProviderSpec.Value.Raw)
		if err != nil {
			log.Infof("failed to read provider spec from the machine set %q: %v", machineset.Name, err)
			continue
		}

		subnetID := fmt.Sprintf(
			"/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/virtualNetworks/%s/subnets/%s",
			r.SubscriptionID, machineProviderSpec.NetworkResourceGroup, machineProviderSpec.Vnet, machineProviderSpec.Subnet,
		)
		if !enrichedSubnetIDIsValid(subnetID, r.SubscriptionID, masterVnetID, masterSubnetName) {
			log.Warnf("ignoring machine set %q with invalid enriched worker subnet ID %q", machineset.Name, subnetID)
			continue
		}

		diskEncryptionSetID := ""
		if machineProviderSpec.OSDisk.ManagedDisk.DiskEncryptionSet != nil {
			diskEncryptionSetID = machineProviderSpec.OSDisk.ManagedDisk.DiskEncryptionSet.ID
		}
		if !enrichedDiskEncryptionSetIDIsValid(diskEncryptionSetID, r.SubscriptionID, masterDiskEncryptionSetID) {
			log.Warnf("ignoring machine set %q with invalid enriched worker disk encryption set ID %q", machineset.Name, diskEncryptionSetID)
			continue
		}

		encryptionAtHost := api.EncryptionAtHostDisabled
		if machineProviderSpec.SecurityProfile != nil &&
			machineProviderSpec.SecurityProfile.EncryptionAtHost != nil &&
			*machineProviderSpec.SecurityProfile.EncryptionAtHost {
			encryptionAtHost = api.EncryptionAtHostEnabled
		}

		workerProfiles[i].VMSize = api.VMSize(machineProviderSpec.VMSize)
		workerProfiles[i].DiskSizeGB = int(machineProviderSpec.OSDisk.DiskSizeGB)
		workerProfiles[i].SubnetID = subnetID
		workerProfiles[i].EncryptionAtHost = encryptionAtHost
		workerProfiles[i].DiskEncryptionSetID = diskEncryptionSetID
	}

	sort.Slice(workerProfiles, func(i, j int) bool { return workerProfiles[i].Name < workerProfiles[j].Name })

	oc.Lock.Lock()
	defer oc.Lock.Unlock()

	oc.Properties.WorkerProfilesStatus = workerProfiles
	return nil
}

func enrichedSubnetIDIsValid(subnetID, subscriptionID, masterVnetID, masterSubnetName string) bool {
	if !validate.RxSubnetID.MatchString(subnetID) {
		return false
	}

	r, err := azure.ParseResourceID(subnetID)
	if err != nil {
		return false
	}
	if !strings.EqualFold(r.SubscriptionID, subscriptionID) {
		return false
	}

	workerVnetID, workerSubnetName, err := apisubnet.Split(subnetID)
	if err != nil {
		return false
	}

	return strings.EqualFold(workerVnetID, masterVnetID) &&
		!strings.EqualFold(workerSubnetName, masterSubnetName)
}

func enrichedDiskEncryptionSetIDIsValid(diskEncryptionSetID, subscriptionID, masterDiskEncryptionSetID string) bool {
	if !strings.EqualFold(diskEncryptionSetID, masterDiskEncryptionSetID) {
		return false
	}
	if diskEncryptionSetID == "" {
		return true
	}
	if !validate.RxDiskEncryptionSetID.MatchString(diskEncryptionSetID) {
		return false
	}

	r, err := azure.ParseResourceID(diskEncryptionSetID)
	if err != nil {
		return false
	}

	return strings.EqualFold(r.SubscriptionID, subscriptionID)
}

// Azure availability zones are expected to be strings despite being numeric.
// YAML conversion can cause these numeric values to be parsed as ints unless
// they are explicitly wrapped with "". We forcibly convert the zone field
// to a string on the unstructured object here before converting it to the
// typed spec instance.
func safeUnmarshalProviderSpec(raw []byte) (*machinev1beta1.AzureMachineProviderSpec, error) {
	u := unstructured.Unstructured{}
	if err := u.UnmarshalJSON(raw); err != nil {
		return nil, err
	}
	zoneRaw, hasZone, err := unstructured.NestedFieldNoCopy(u.Object, "zone")
	if err != nil {
		return nil, err
	}
	if hasZone {
		if err := unstructured.SetNestedField(u.Object, fmt.Sprintf("%v", zoneRaw), "zone"); err != nil {
			return nil, err
		}
	}

	tagsRaw, hasTags, err := unstructured.NestedMap(u.Object, "tags")
	if err != nil {
		return nil, err
	}
	if hasTags {
		tagsAsString := map[string]any{}
		for k, v := range tagsRaw {
			tagsAsString[k] = fmt.Sprintf("%v", v)
		}
		if err := unstructured.SetNestedMap(u.Object, tagsAsString, "tags"); err != nil {
			return nil, err
		}
	}

	providerSpec := &machinev1beta1.AzureMachineProviderSpec{}
	err = kruntime.DefaultUnstructuredConverter.FromUnstructured(u.Object, providerSpec)

	return providerSpec, err
}
