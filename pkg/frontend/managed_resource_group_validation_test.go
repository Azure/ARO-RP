package frontend

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"go.uber.org/mock/gomock"

	mgmtfeatures "github.com/Azure/azure-sdk-for-go/services/resources/mgmt/2019-07-01/features"
	"github.com/Azure/go-autorest/autorest"

	"github.com/Azure/ARO-RP/pkg/api"
	mock_features "github.com/Azure/ARO-RP/pkg/util/mocks/azureclient/mgmt/features"
	utilerror "github.com/Azure/ARO-RP/test/util/error"
)

func TestValidateManagedResourceGroup(t *testing.T) {
	ctx := context.Background()
	subscriptionID := "00000000-0000-0000-0000-000000000000"
	clusterID := "/subscriptions/" + subscriptionID + "/resourceGroups/host-rg/providers/Microsoft.RedHatOpenShift/openShiftClusters/cluster"
	managedRGID := "/subscriptions/" + subscriptionID + "/resourceGroups/managed-rg"
	managedRGName := "managed-rg"
	location := "eastus"

	cluster := &api.OpenShiftCluster{
		ID:       clusterID,
		Location: location,
		Properties: api.OpenShiftClusterProperties{
			ClusterProfile: api.ClusterProfile{
				ResourceGroupID: managedRGID,
			},
		},
	}

	notFoundErr := autorest.DetailedError{StatusCode: http.StatusNotFound}

	for _, tt := range []struct {
		name     string
		getGroup mgmtfeatures.ResourceGroup
		getErr   error
		wantErr  string
	}{
		{
			name:   "resource group does not exist",
			getErr: notFoundErr,
		},
		{
			name: "resource group already owned by this cluster",
			getGroup: mgmtfeatures.ResourceGroup{
				Name:      &managedRGName,
				Location:  &location,
				ManagedBy: &clusterID,
			},
		},
		{
			name: "resource group owned by another cluster",
			getGroup: mgmtfeatures.ResourceGroup{
				Name:      &managedRGName,
				Location:  &location,
				ManagedBy: new("/subscriptions/" + subscriptionID + "/resourceGroups/other/providers/Microsoft.RedHatOpenShift/openShiftClusters/victim"),
			},
			wantErr: "400: ClusterResourceGroupAlreadyExists: : Resource group " + managedRGID + " must not already exist.",
		},
		{
			name: "resource group exists without managedBy",
			getGroup: mgmtfeatures.ResourceGroup{
				Name:     &managedRGName,
				Location: &location,
			},
			wantErr: "400: ClusterResourceGroupAlreadyExists: : Resource group " + managedRGID + " must not already exist.",
		},
		{
			name: "resource group exists in different location",
			getGroup: mgmtfeatures.ResourceGroup{
				Name:      &managedRGName,
				Location:  new("westeurope"),
				ManagedBy: &clusterID,
			},
			wantErr: "400: ClusterResourceGroupAlreadyExists: : Resource group " + managedRGID + " must not already exist.",
		},
		{
			name:    "get returns unexpected error",
			getErr:  errors.New("arm unavailable"),
			wantErr: "arm unavailable",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			controller := gomock.NewController(t)

			resourceGroups := mock_features.NewMockResourceGroupsClient(controller)
			resourceGroups.EXPECT().Get(gomock.Any(), managedRGName).Return(tt.getGroup, tt.getErr)

			err := validateManagedResourceGroup(ctx, resourceGroups, cluster)
			utilerror.AssertErrorMessage(t, err, tt.wantErr)
		})
	}
}
