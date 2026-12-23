package frontend

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"net/http"
	"strings"

	mgmtfeatures "github.com/Azure/azure-sdk-for-go/services/resources/mgmt/2019-07-01/features"
	"github.com/Azure/go-autorest/autorest"

	"github.com/Azure/ARO-RP/pkg/api"
	"github.com/Azure/ARO-RP/pkg/env"
	"github.com/Azure/ARO-RP/pkg/util/azureclient"
	"github.com/Azure/ARO-RP/pkg/util/azureclient/mgmt/features"
	"github.com/Azure/ARO-RP/pkg/util/stringutils"
)

// ManagedResourceGroupValidator rejects cluster creates that reference a
// managed resource group the caller does not own. This closes a
// cross-region authorization confusion where the regional Cosmos unique-key
// check cannot see a victim cluster in another region, but DELETE still
// cleans RBAC on the shared managed group.
type ManagedResourceGroupValidator interface {
	ValidateManagedResourceGroup(ctx context.Context, azEnv *azureclient.AROEnvironment, environment env.Interface, subscriptionID, tenantID string, oc *api.OpenShiftCluster) error
}

type managedResourceGroupValidator struct{}

func (v managedResourceGroupValidator) ValidateManagedResourceGroup(ctx context.Context, azEnv *azureclient.AROEnvironment, environment env.Interface, subscriptionID, tenantID string, oc *api.OpenShiftCluster) error {
	fpAuthorizer, err := environment.FPAuthorizer(tenantID, nil, environment.Environment().ResourceManagerScope)
	if err != nil {
		return err
	}

	resourceGroupsClient := features.NewResourceGroupsClient(azEnv, subscriptionID, fpAuthorizer)
	return validateManagedResourceGroup(ctx, resourceGroupsClient, oc)
}

func validateManagedResourceGroup(ctx context.Context, resourceGroupsClient features.ResourceGroupsClient, oc *api.OpenShiftCluster) error {
	resourceGroupID := oc.Properties.ClusterProfile.ResourceGroupID
	resourceGroupName := stringutils.LastTokenByte(resourceGroupID, '/')

	group, err := resourceGroupsClient.Get(ctx, resourceGroupName)
	if err != nil {
		if detailedErr, ok := err.(autorest.DetailedError); ok && detailedErr.StatusCode == http.StatusNotFound {
			return nil
		}
		return err
	}

	return managedResourceGroupAlreadyExistsError(resourceGroupID, oc, group)
}

func managedResourceGroupAlreadyExistsError(resourceGroupID string, oc *api.OpenShiftCluster, group mgmtfeatures.ResourceGroup) error {
	// Match ensureResourceGroup: an existing group is only acceptable when
	// location and managedBy already belong to this cluster (create retry /
	// idempotent re-PUT after a partial install).
	if group.Location != nil && strings.EqualFold(*group.Location, oc.Location) &&
		group.ManagedBy != nil && strings.EqualFold(*group.ManagedBy, oc.ID) {
		return nil
	}

	return &api.CloudError{
		StatusCode: http.StatusBadRequest,
		CloudErrorBody: &api.CloudErrorBody{
			Code: api.CloudErrorCodeClusterResourceGroupAlreadyExists,
			Message: "Resource group " + resourceGroupID +
				" must not already exist.",
		},
	}
}
