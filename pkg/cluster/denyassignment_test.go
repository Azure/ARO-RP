package cluster

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"fmt"
	"testing"

	"go.uber.org/mock/gomock"

	mgmtauthorization "github.com/Azure/azure-sdk-for-go/services/preview/authorization/mgmt/2018-09-01-preview/authorization"
	mgmtfeatures "github.com/Azure/azure-sdk-for-go/services/resources/mgmt/2019-07-01/features"

	"github.com/Azure/ARO-RP/pkg/api"
	"github.com/Azure/ARO-RP/pkg/env"
	"github.com/Azure/ARO-RP/pkg/util/arm"
	mock_features "github.com/Azure/ARO-RP/pkg/util/mocks/azureclient/mgmt/features"
	mock_env "github.com/Azure/ARO-RP/pkg/util/mocks/env"
	utilerror "github.com/Azure/ARO-RP/test/util/error"
	testlog "github.com/Azure/ARO-RP/test/util/log"
)

func TestCreateOrUpdateDenyAssignment(t *testing.T) {
	ctx := context.Background()
	clusterRGName := "test-cluster"
	_, log := testlog.LogForTesting(t)
	m := &manager{
		log: log,
	}

	for _, tt := range []struct {
		name          string
		doc           *api.OpenShiftClusterDocument
		mocks         func(*mock_features.MockDeploymentsClient)
		wantErr       string
		wantOneOfErrs []string
	}{
		{
			name: "needs create - ServicePrincipalProfile",
			doc: &api.OpenShiftClusterDocument{
				OpenShiftCluster: &api.OpenShiftCluster{
					Properties: api.OpenShiftClusterProperties{
						ClusterProfile: api.ClusterProfile{
							ResourceGroupID: fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
						},
						ServicePrincipalProfile: &api.ServicePrincipalProfile{
							SPObjectID: fakeClusterSPObjectId,
						},
					},
				},
			},
			mocks: func(client *mock_features.MockDeploymentsClient) {
				var parameters map[string]any
				client.EXPECT().CreateOrUpdateAndWait(gomock.Any(), clusterRGName, gomock.Any(), mgmtfeatures.Deployment{
					Properties: &mgmtfeatures.DeploymentProperties{
						Template: &arm.Template{
							Schema:         "https://schema.management.azure.com/schemas/2015-01-01/deploymentTemplate.json#",
							ContentVersion: "1.0.0.0",
							Resources: []*arm.Resource{
								m.denyAssignment(),
							},
						},
						Parameters: parameters,
						Mode:       mgmtfeatures.Incremental,
					},
				}).Return(nil)
			},
		},
		{
			name: "needs create - ServicePrincipalProfile - missing ServicePrincipalProfile",
			doc: &api.OpenShiftClusterDocument{
				OpenShiftCluster: &api.OpenShiftCluster{
					Properties: api.OpenShiftClusterProperties{
						ClusterProfile: api.ClusterProfile{
							ResourceGroupID: fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
						},
					},
				},
			},
			mocks:   func(client *mock_features.MockDeploymentsClient) {},
			wantErr: "createOrUpdateDenyAssignment failed: ServicePrincipalProfile is empty",
		},
		{
			name: "needs create - ServicePrincipalProfile - missing SPObjectID",
			doc: &api.OpenShiftClusterDocument{
				OpenShiftCluster: &api.OpenShiftCluster{
					Properties: api.OpenShiftClusterProperties{
						ClusterProfile: api.ClusterProfile{
							ResourceGroupID: fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
						},
						ServicePrincipalProfile: &api.ServicePrincipalProfile{},
					},
				},
			},
			mocks:   func(client *mock_features.MockDeploymentsClient) {},
			wantErr: "createOrUpdateDenyAssignment failed: SPObjectID is empty",
		},
		{
			name: "needs create - PlatformWorkloadIdentityProfile",
			doc: &api.OpenShiftClusterDocument{
				OpenShiftCluster: &api.OpenShiftCluster{
					Properties: api.OpenShiftClusterProperties{
						ClusterProfile: api.ClusterProfile{
							ResourceGroupID: fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
						},
						PlatformWorkloadIdentityProfile: &api.PlatformWorkloadIdentityProfile{
							PlatformWorkloadIdentities: map[string]api.PlatformWorkloadIdentity{
								"anything": {
									ObjectID:   "00000000-0000-0000-0000-000000000000",
									ClientID:   "11111111-1111-1111-1111-111111111111",
									ResourceID: "/subscriptions/22222222-2222-2222-2222-222222222222/resourceGroups/something/providers/Microsoft.ManagedIdentity/userAssignedIdentities/identity-name",
								},
							},
						},
					},
				},
			},
			mocks: func(client *mock_features.MockDeploymentsClient) {
				var parameters map[string]any
				client.EXPECT().CreateOrUpdateAndWait(gomock.Any(), clusterRGName, gomock.Any(), mgmtfeatures.Deployment{
					Properties: &mgmtfeatures.DeploymentProperties{
						Template: &arm.Template{
							Schema:         "https://schema.management.azure.com/schemas/2015-01-01/deploymentTemplate.json#",
							ContentVersion: "1.0.0.0",
							Resources: []*arm.Resource{
								m.denyAssignment(),
							},
						},
						Parameters: parameters,
						Mode:       mgmtfeatures.Incremental,
					},
				}).Return(nil)
			},
		},
		{
			name: "needs create - PlatformWorkloadIdentityProfile with per-operator deny assignments",
			doc: &api.OpenShiftClusterDocument{
				OpenShiftCluster: &api.OpenShiftCluster{
					Properties: api.OpenShiftClusterProperties{
						ClusterProfile: api.ClusterProfile{
							ResourceGroupID: fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
						},
						PlatformWorkloadIdentityProfile: &api.PlatformWorkloadIdentityProfile{
							PlatformWorkloadIdentities: map[string]api.PlatformWorkloadIdentity{
								"aro-operator": {
									ObjectID:   "11111111-1111-1111-1111-111111111111",
									ClientID:   "22222222-2222-2222-2222-222222222222",
									ResourceID: "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ManagedIdentity/userAssignedIdentities/aro-operator",
								},
								"image-registry": {
									ObjectID:   "55555555-5555-5555-5555-555555555555",
									ClientID:   "66666666-6666-6666-6666-666666666666",
									ResourceID: "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ManagedIdentity/userAssignedIdentities/image-registry",
								},
								"file-csi-driver": {
									ObjectID:   "33333333-3333-3333-3333-333333333333",
									ClientID:   "44444444-4444-4444-4444-444444444444",
									ResourceID: "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ManagedIdentity/userAssignedIdentities/file-csi-driver",
								},
							},
						},
					},
				},
			},
			mocks: func(client *mock_features.MockDeploymentsClient) {
				client.EXPECT().CreateOrUpdateAndWait(gomock.Any(), clusterRGName, gomock.Any(), gomock.Any()).DoAndReturn(
					func(ctx context.Context, resourceGroupName string, deploymentName string, parameters mgmtfeatures.Deployment) error {
						template, ok := parameters.Properties.Template.(*arm.Template)
						if !ok {
							t.Fatalf("unexpected template type %T", parameters.Properties.Template)
						}
						if len(template.Resources) != 4 {
							t.Fatalf("expected 4 resources (1 deny + 3 per-operator deny), got %d", len(template.Resources))
						}

						wantDenyAssignments := map[string]struct {
							principalID string
							scope       string
							actions     []string
						}{
							"ARO Service Operator storage deny": {
								principalID: "11111111-1111-1111-1111-111111111111",
								scope:       fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
								actions:     []string{"Microsoft.Storage/storageAccounts/listKeys/action", "Microsoft.Storage/storageAccounts/delete"},
							},
							"ARO Image Registry Operator listKeys deny": {
								principalID: "55555555-5555-5555-5555-555555555555",
								scope:       fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
								actions:     []string{"Microsoft.Storage/storageAccounts/listKeys/action"},
							},
							"ARO File Storage Operator delete deny": {
								principalID: "33333333-3333-3333-3333-333333333333",
								scope:       fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
								actions:     []string{"Microsoft.Storage/storageAccounts/delete"},
							},
						}

						for _, r := range template.Resources {
							da, ok := r.Resource.(*mgmtauthorization.DenyAssignment)
							if !ok {
								continue
							}
							desc := ""
							if da.Description != nil {
								desc = *da.Description
							}
							expected, exists := wantDenyAssignments[desc]
							if !exists {
								continue
							}
							principals := *da.Principals
							if len(principals) != 1 || *principals[0].ID != expected.principalID {
								t.Errorf("deny %q: wrong principal, got %v want %s", desc, principals, expected.principalID)
							}
							if da.Scope == nil || *da.Scope != expected.scope {
								t.Errorf("deny %q: wrong scope, got %v want %s", desc, da.Scope, expected.scope)
							}
							perms := *da.Permissions
							if len(perms) != 1 {
								t.Errorf("deny %q: expected 1 permission block, got %d", desc, len(perms))
							} else {
								gotActions := *perms[0].Actions
								if len(gotActions) != len(expected.actions) {
									t.Errorf("deny %q: expected %d actions, got %d", desc, len(expected.actions), len(gotActions))
								}
								for i, a := range expected.actions {
									if i < len(gotActions) && gotActions[i] != a {
										t.Errorf("deny %q: action[%d] got %s want %s", desc, i, gotActions[i], a)
									}
								}
							}
							delete(wantDenyAssignments, desc)
						}
						for desc := range wantDenyAssignments {
							t.Errorf("deny assignment %q not found in template", desc)
						}
						return nil
					},
				)
			},
		},
		{
			name: "needs create - PlatformWorkloadIdentityProfile - missing ObjectID",
			doc: &api.OpenShiftClusterDocument{
				OpenShiftCluster: &api.OpenShiftCluster{
					Properties: api.OpenShiftClusterProperties{
						ClusterProfile: api.ClusterProfile{
							ResourceGroupID: fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
						},
						PlatformWorkloadIdentityProfile: &api.PlatformWorkloadIdentityProfile{
							PlatformWorkloadIdentities: map[string]api.PlatformWorkloadIdentity{
								"anything": {
									ClientID:   "11111111-1111-1111-1111-111111111111",
									ResourceID: "/subscriptions/22222222-2222-2222-2222-222222222222/resourceGroups/something/providers/Microsoft.ManagedIdentity/userAssignedIdentities/identity-name",
								},
							},
						},
					},
				},
			},
			mocks:   func(client *mock_features.MockDeploymentsClient) {},
			wantErr: "createOrUpdateDenyAssignment failed: ObjectID for identity anything is empty",
		},
		{
			name: "needs create - PlatformWorkloadIdentityProfile - multiple missing ObjectIDs",
			doc: &api.OpenShiftClusterDocument{
				OpenShiftCluster: &api.OpenShiftCluster{
					Properties: api.OpenShiftClusterProperties{
						ClusterProfile: api.ClusterProfile{
							ResourceGroupID: fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
						},
						PlatformWorkloadIdentityProfile: &api.PlatformWorkloadIdentityProfile{
							PlatformWorkloadIdentities: map[string]api.PlatformWorkloadIdentity{
								"identity-1": {
									ClientID:   "11111111-1111-1111-1111-111111111111",
									ResourceID: "/subscriptions/22222222-2222-2222-2222-222222222222/resourceGroups/something/providers/Microsoft.ManagedIdentity/userAssignedIdentities/identity-1",
								},
								"identity-2": {
									ClientID:   "33333333-3333-3333-3333-333333333333",
									ResourceID: "/subscriptions/22222222-2222-2222-2222-222222222222/resourceGroups/something/providers/Microsoft.ManagedIdentity/userAssignedIdentities/identity-2",
								},
							},
						},
					},
				},
			},
			mocks: func(client *mock_features.MockDeploymentsClient) {},
			wantOneOfErrs: []string{
				"createOrUpdateDenyAssignment failed: ObjectID for identity identity-1 is empty\nObjectID for identity identity-2 is empty",
				"createOrUpdateDenyAssignment failed: ObjectID for identity identity-2 is empty\nObjectID for identity identity-1 is empty",
			},
		},
		{
			name: "admin update - missing ServicePrincipalProfile - logs and skips",
			doc: &api.OpenShiftClusterDocument{
				OpenShiftCluster: &api.OpenShiftCluster{
					Properties: api.OpenShiftClusterProperties{
						ProvisioningState: api.ProvisioningStateAdminUpdating,
						ClusterProfile: api.ClusterProfile{
							ResourceGroupID: fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
						},
					},
				},
			},
			mocks: func(client *mock_features.MockDeploymentsClient) {},
		},
		{
			name: "admin update - missing SPObjectID - logs and skips",
			doc: &api.OpenShiftClusterDocument{
				OpenShiftCluster: &api.OpenShiftCluster{
					Properties: api.OpenShiftClusterProperties{
						ProvisioningState: api.ProvisioningStateAdminUpdating,
						ClusterProfile: api.ClusterProfile{
							ResourceGroupID: fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
						},
						ServicePrincipalProfile: &api.ServicePrincipalProfile{},
					},
				},
			},
			mocks: func(client *mock_features.MockDeploymentsClient) {},
		},
		{
			name: "admin update - PlatformWorkloadIdentityProfile missing ObjectID - logs and skips",
			doc: &api.OpenShiftClusterDocument{
				OpenShiftCluster: &api.OpenShiftCluster{
					Properties: api.OpenShiftClusterProperties{
						ProvisioningState: api.ProvisioningStateAdminUpdating,
						ClusterProfile: api.ClusterProfile{
							ResourceGroupID: fmt.Sprintf("/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/%s", clusterRGName),
						},
						PlatformWorkloadIdentityProfile: &api.PlatformWorkloadIdentityProfile{
							PlatformWorkloadIdentities: map[string]api.PlatformWorkloadIdentity{
								"anything": {
									ClientID:   "11111111-1111-1111-1111-111111111111",
									ResourceID: "/subscriptions/22222222-2222-2222-2222-222222222222/resourceGroups/something/providers/Microsoft.ManagedIdentity/userAssignedIdentities/identity-name",
								},
							},
						},
					},
				},
			},
			mocks: func(client *mock_features.MockDeploymentsClient) {},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			controller := gomock.NewController(t)

			_env := mock_env.NewMockInterface(controller)
			deployments := mock_features.NewMockDeploymentsClient(controller)

			_env.EXPECT().FeatureIsSet(env.FeatureDisableDenyAssignments).AnyTimes().Return(false)

			m.doc = tt.doc

			if tt.mocks != nil {
				tt.mocks(deployments)
			}

			m.env = _env
			m.deployments = deployments

			err := m.createOrUpdateDenyAssignment(ctx)
			if len(tt.wantOneOfErrs) > 0 {
				utilerror.AssertOneOfErrorMessages(t, err, tt.wantOneOfErrs)
			} else {
				utilerror.AssertErrorMessage(t, err, tt.wantErr)
			}
		})
	}
}
