package cluster

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"fmt"
	"strings"

	sdknetwork "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v6"
	mgmtauthorization "github.com/Azure/azure-sdk-for-go/services/preview/authorization/mgmt/2018-09-01-preview/authorization"
	mgmtstorage "github.com/Azure/azure-sdk-for-go/services/storage/mgmt/2021-09-01/storage"

	"github.com/Azure/ARO-RP/pkg/api"
	"github.com/Azure/ARO-RP/pkg/util/arm"
	"github.com/Azure/ARO-RP/pkg/util/azureclient"
	"github.com/Azure/ARO-RP/pkg/util/platformworkloadidentity"
	"github.com/Azure/ARO-RP/pkg/util/pointerutils"
	"github.com/Azure/ARO-RP/pkg/util/rbac"
	"github.com/Azure/ARO-RP/pkg/util/stringutils"
)

func (m *manager) denyAssignment() *arm.Resource {
	excludePrincipals := []mgmtauthorization.Principal{}
	if m.doc.OpenShiftCluster.UsesWorkloadIdentity() {
		for _, identity := range m.doc.OpenShiftCluster.Properties.PlatformWorkloadIdentityProfile.PlatformWorkloadIdentities {
			excludePrincipals = append(excludePrincipals, mgmtauthorization.Principal{
				ID:   new(identity.ObjectID),
				Type: new(string(mgmtauthorization.ServicePrincipal)),
			})
		}
		excludePrincipals = append(excludePrincipals, mgmtauthorization.Principal{
			ID:   new(m.fpServicePrincipalID),
			Type: new(string(mgmtauthorization.ServicePrincipal)),
		})
	} else {
		excludePrincipals = append(excludePrincipals, mgmtauthorization.Principal{
			ID:   &m.doc.OpenShiftCluster.Properties.ServicePrincipalProfile.SPObjectID,
			Type: new(string(mgmtauthorization.ServicePrincipal)),
		})
	}

	resource := &arm.Resource{
		Resource: &mgmtauthorization.DenyAssignment{
			Name: new("[guid(resourceGroup().id, 'ARO cluster resource group deny assignment')]"),
			Type: new("Microsoft.Authorization/denyAssignments"),
			DenyAssignmentProperties: &mgmtauthorization.DenyAssignmentProperties{
				DenyAssignmentName: new("[guid(resourceGroup().id, 'ARO cluster resource group deny assignment')]"),
				Permissions: &[]mgmtauthorization.DenyAssignmentPermission{
					{
						Actions: &[]string{
							"*/action",
							"*/delete",
							"*/write",
						},
						NotActions: &[]string{
							"Microsoft.Compute/disks/beginGetAccess/action",
							"Microsoft.Compute/disks/endGetAccess/action",
							"Microsoft.Compute/disks/write",
							"Microsoft.Insights/ActionGroups/write",
							"Microsoft.Insights/ActionGroups/delete",
							"Microsoft.Insights/MetricAlerts/write",
							"Microsoft.Insights/MetricAlerts/delete",
							"Microsoft.Insights/ActivityLogAlerts/write",
							"Microsoft.Insights/ActivityLogAlerts/delete",
							"Microsoft.Compute/snapshots/beginGetAccess/action",
							"Microsoft.Compute/snapshots/delete",
							"Microsoft.Compute/snapshots/endGetAccess/action",
							"Microsoft.Compute/snapshots/write",
							"Microsoft.Network/networkInterfaces/effectiveRouteTable/action",
							"Microsoft.Network/networkSecurityGroups/join/action",
							"Microsoft.Resources/tags/*", // Enable tagging for Resources RP only
							"Microsoft.PolicyInsights/remediations/write",
							"Microsoft.PolicyInsights/remediations/delete",
						},
					},
				},
				Scope: &m.doc.OpenShiftCluster.Properties.ClusterProfile.ResourceGroupID,
				Principals: &[]mgmtauthorization.Principal{
					{
						ID:   new("00000000-0000-0000-0000-000000000000"),
						Type: new("SystemDefined"),
					},
				},
				ExcludePrincipals: &excludePrincipals,
				IsSystemProtected: new(true),
			},
		},
		APIVersion: azureclient.APIVersion("Microsoft.Authorization/denyAssignments"),
	}
	return resource
}

func (m *manager) clusterServicePrincipalRBAC() *arm.Resource {
	return rbac.ResourceGroupRoleAssignmentWithName(
		rbac.RoleContributor,
		"'"+m.doc.OpenShiftCluster.Properties.ServicePrincipalProfile.SPObjectID+"'",
		"guid(resourceGroup().id, 'SP / Contributor')",
	)
}

const operatorImageRegistry = "image-registry"

func (m *manager) platformWorkloadIdentityRBAC(imageRegistryStorageAccountName string) ([]*arm.Resource, error) {
	if !m.doc.OpenShiftCluster.UsesWorkloadIdentity() {
		return nil, nil
	}

	resources := []*arm.Resource{}
	platformWIRolesByRoleName := m.platformWorkloadIdentityRolesByVersion.GetPlatformWorkloadIdentityRolesByRoleName()
	platformWorkloadIdentities := m.doc.OpenShiftCluster.Properties.PlatformWorkloadIdentityProfile.PlatformWorkloadIdentities

	for name, identity := range platformWorkloadIdentities {
		roles, exists := platformWIRolesByRoleName[name]
		if !exists {
			return nil, platformworkloadidentity.GetPlatformWorkloadIdentityMismatchError(m.doc.OpenShiftCluster, platformWIRolesByRoleName)
		}

		if strings.TrimSpace(identity.ObjectID) == "" {
			return nil, fmt.Errorf("WI object ID '%s' is invalid for WI with resource ID %s", identity.ObjectID, identity.ResourceID)
		}

		for _, role := range roles {
			roleID := stringutils.LastTokenByte(role.RoleDefinitionID, '/')

			if name == operatorImageRegistry {
				resources = append(resources,
					m.platformWorkloadIdentityStorageRBAC(roleID, identity.ObjectID, imageRegistryStorageAccountName),
				)
			} else {
				resources = append(resources, m.workloadIdentityResourceGroupRBAC(roleID, identity.ObjectID))
			}
		}
	}
	return resources, nil
}

func (m *manager) platformWorkloadIdentityStorageRBAC(roleID, objID, storageAccountName string) *arm.Resource {
	resourceTypeStorageAccount := "Microsoft.Storage/storageAccounts"
	return rbac.ResourceRoleAssignmentWithName(
		roleID,
		fmt.Sprintf("'%s'", objID),
		resourceTypeStorageAccount,
		fmt.Sprintf("'%s'", storageAccountName),
		fmt.Sprintf("concat('%s', '/Microsoft.Authorization/', guid(resourceId('%s', '%s'), '%s', '%s'))", storageAccountName, resourceTypeStorageAccount, storageAccountName, objID, roleID),
	)
}

func (m *manager) workloadIdentityResourceGroupRBAC(roleID, objID string) *arm.Resource {
	if !m.doc.OpenShiftCluster.UsesWorkloadIdentity() {
		return nil
	}

	r := rbac.ResourceGroupRoleAssignmentWithName(
		roleID,
		"'"+objID+"'",
		"guid(resourceGroup().id, '"+roleID+"', '"+objID+"')",
	)
	return r
}

const (
	operatorServiceOperator = "aro-operator"
	operatorFileCsiDriver   = "file-csi-driver"
)

func (m *manager) platformWorkloadIdentityDenyAssignments() []*arm.Resource {
	if !m.doc.OpenShiftCluster.UsesWorkloadIdentity() {
		return nil
	}

	platformWorkloadIdentities := m.doc.OpenShiftCluster.Properties.PlatformWorkloadIdentityProfile.PlatformWorkloadIdentities

	var resources []*arm.Resource
	for name, identity := range platformWorkloadIdentities {
		switch name {
		case operatorServiceOperator:
			resources = append(resources, m.operatorStorageDenyAssignment(
				identity.ObjectID,
				"ARO Service Operator storage deny",
				[]string{
					"Microsoft.Storage/storageAccounts/listKeys/action",
					"Microsoft.Storage/storageAccounts/delete",
				},
			))
		case operatorImageRegistry:
			resources = append(resources, m.operatorStorageDenyAssignment(
				identity.ObjectID,
				"ARO Image Registry Operator listKeys deny",
				[]string{
					"Microsoft.Storage/storageAccounts/listKeys/action",
				},
			))
		case operatorFileCsiDriver:
			resources = append(resources, m.operatorStorageDenyAssignment(
				identity.ObjectID,
				"ARO File Storage Operator delete deny",
				[]string{
					"Microsoft.Storage/storageAccounts/delete",
				},
			))
		}
	}
	return resources
}

func (m *manager) operatorStorageDenyAssignment(principalObjectID, description string, denyActions []string) *arm.Resource {
	return &arm.Resource{
		Resource: &mgmtauthorization.DenyAssignment{
			Name: new(fmt.Sprintf("[guid(resourceGroup().id, '%s')]", description)),
			Type: new("Microsoft.Authorization/denyAssignments"),
			DenyAssignmentProperties: &mgmtauthorization.DenyAssignmentProperties{
				DenyAssignmentName: new(fmt.Sprintf("[guid(resourceGroup().id, '%s')]", description)),
				Description:        new(description),
				Permissions: &[]mgmtauthorization.DenyAssignmentPermission{
					{
						Actions: &denyActions,
					},
				},
				Scope: &m.doc.OpenShiftCluster.Properties.ClusterProfile.ResourceGroupID,
				Principals: &[]mgmtauthorization.Principal{
					{
						ID:   new(principalObjectID),
						Type: new(string(mgmtauthorization.ServicePrincipal)),
					},
				},
				IsSystemProtected: new(true),
			},
		},
		APIVersion: azureclient.APIVersion("Microsoft.Authorization/denyAssignments"),
	}
}

func (m *manager) fpspStorageBlobContributorRBAC(storageAccountName, principalID string) (*arm.Resource, error) {
	if !m.doc.OpenShiftCluster.UsesWorkloadIdentity() {
		return nil, fmt.Errorf("fpspStorageBlobContributorRBAC called for a Cluster Service Principal cluster")
	}
	resourceTypeStorageAccount := "Microsoft.Storage/storageAccounts"
	return rbac.ResourceRoleAssignmentWithName(
		rbac.RoleStorageBlobDataContributor,
		fmt.Sprintf("'%s'", principalID),
		resourceTypeStorageAccount,
		fmt.Sprintf("'%s'", storageAccountName),
		fmt.Sprintf("concat('%s', '/Microsoft.Authorization/', guid(resourceId('%s', '%s')))", storageAccountName, resourceTypeStorageAccount, storageAccountName),
	), nil
}

// storageAccount will return storage account resource.
// Legacy storage accounts (public) are not encrypted and cannot be retrofitted.
// The flag controls this behavior in update/create.
func (m *manager) storageAccount(name, region string, ocpSubnets []string, encrypted bool, setSasPolicy bool) *arm.Resource {
	virtualNetworkRules := []mgmtstorage.VirtualNetworkRule{
		{
			VirtualNetworkResourceID: new("/subscriptions/" + m.env.SubscriptionID() + "/resourceGroups/" + m.env.ResourceGroup() + "/providers/Microsoft.Network/virtualNetworks/rp-pe-vnet-001/subnets/rp-pe-subnet"),
			Action:                   mgmtstorage.ActionAllow,
		},
		{
			VirtualNetworkResourceID: new("/subscriptions/" + m.env.SubscriptionID() + "/resourceGroups/" + m.env.ResourceGroup() + "/providers/Microsoft.Network/virtualNetworks/rp-vnet/subnets/rp-subnet"),
			Action:                   mgmtstorage.ActionAllow,
		},
	}

	// add OCP subnets which have Microsoft.Storage service endpoint enabled
	for _, subnet := range ocpSubnets {
		virtualNetworkRules = append(virtualNetworkRules, mgmtstorage.VirtualNetworkRule{
			VirtualNetworkResourceID: new(subnet),
			Action:                   mgmtstorage.ActionAllow,
		})
	}

	// when installing via Hive we need to allow Hive to persist the installConfig graph in the cluster's storage account
	// TODO: add AKS shard support
	hiveShard := 1
	if m.installViaHive && strings.Index(name, "cluster") == 0 {
		virtualNetworkRules = append(virtualNetworkRules, mgmtstorage.VirtualNetworkRule{
			VirtualNetworkResourceID: new(fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/virtualNetworks/aks-net/subnets/PodSubnet-%03d", m.env.SubscriptionID(), m.env.ResourceGroup(), hiveShard)),
			Action:                   mgmtstorage.ActionAllow,
		})
	}

	// Prod includes a gateway rule as well
	// Once we reach a PLS limit (1000) within a vnet , we may need some refactoring here
	// https://docs.microsoft.com/en-us/azure/azure-resource-manager/management/azure-subscription-service-limits#private-link-limits
	if !m.env.IsLocalDevelopmentMode() {
		virtualNetworkRules = append(virtualNetworkRules, mgmtstorage.VirtualNetworkRule{
			VirtualNetworkResourceID: new("/subscriptions/" + m.env.SubscriptionID() + "/resourceGroups/" + m.env.GatewayResourceGroup() + "/providers/Microsoft.Network/virtualNetworks/gateway-vnet/subnets/gateway-subnet"),
			Action:                   mgmtstorage.ActionAllow,
		})
	}

	sa := &mgmtstorage.Account{
		Kind: mgmtstorage.KindStorageV2,
		Sku: &mgmtstorage.Sku{
			Name: "Standard_LRS",
		},
		AccountProperties: &mgmtstorage.AccountProperties{
			AllowBlobPublicAccess:       new(false),
			AllowCrossTenantReplication: new(false),
			EnableHTTPSTrafficOnly:      new(true),
			MinimumTLSVersion:           mgmtstorage.MinimumTLSVersionTLS12,
			PublicNetworkAccess:         mgmtstorage.PublicNetworkAccessEnabled,
			NetworkRuleSet: &mgmtstorage.NetworkRuleSet{
				Bypass:              mgmtstorage.BypassAzureServices,
				VirtualNetworkRules: &virtualNetworkRules,
				DefaultAction:       "Deny",
			},
		},
		Name:     &name,
		Location: &region,
		Type:     new("Microsoft.Storage/storageAccounts"),
	}

	// For Workload Identity Cluster disable shared access keys, only User Delegated SAS are allowed
	if m.doc.OpenShiftCluster.UsesWorkloadIdentity() {
		sa.AllowSharedKeyAccess = new(false)
		if setSasPolicy {
			sa.SasPolicy = &mgmtstorage.SasPolicy{
				SasExpirationPeriod: new("0.01:00:00"),
				ExpirationAction:    new("Log"),
			}
		}
	}

	// In development API calls originates from user laptop so we allow all.
	// TODO: Move to development on VPN so we can make this IPRule.  Will be done as part of Simply secure v2 work
	if m.env.IsLocalDevelopmentMode() {
		sa.NetworkRuleSet.DefaultAction = mgmtstorage.DefaultActionAllow
	}
	// When migrating storage accounts for old clusters we are not able to change
	// encryption which is why we have this encryption flag. We will not add this
	// retrospectively to old clusters
	// If a storage account already has encryption enabled and the encrypted
	// bool is set to false, it will still maintain the encryption on the storage account.
	if encrypted {
		sa.Encryption = &mgmtstorage.Encryption{
			RequireInfrastructureEncryption: new(true),
			Services: &mgmtstorage.EncryptionServices{
				Blob: &mgmtstorage.EncryptionService{
					KeyType: mgmtstorage.KeyTypeAccount,
					Enabled: new(true),
				},
				File: &mgmtstorage.EncryptionService{
					KeyType: mgmtstorage.KeyTypeAccount,
					Enabled: new(true),
				},
				Table: &mgmtstorage.EncryptionService{
					KeyType: mgmtstorage.KeyTypeAccount,
					Enabled: new(true),
				},
				Queue: &mgmtstorage.EncryptionService{
					KeyType: mgmtstorage.KeyTypeAccount,
					Enabled: new(true),
				},
			},
			KeySource: mgmtstorage.KeySourceMicrosoftStorage,
		}
	}

	return &arm.Resource{
		Resource:   sa,
		APIVersion: azureclient.APIVersion("Microsoft.Storage"),
	}
}

func (m *manager) storageAccountBlobContainer(storageAccountName, name string) *arm.Resource {
	return &arm.Resource{
		Resource: &mgmtstorage.BlobContainer{
			Name: new(storageAccountName + "/default/" + name),
			Type: new("Microsoft.Storage/storageAccounts/blobServices/containers"),
		},
		APIVersion: azureclient.APIVersion("Microsoft.Storage"),
		DependsOn: []string{
			"Microsoft.Storage/storageAccounts/" + storageAccountName,
		},
	}
}

func (m *manager) networkPrivateLinkService(azureRegion string) *arm.Resource {
	return &arm.Resource{
		Resource: &sdknetwork.PrivateLinkService{
			Properties: &sdknetwork.PrivateLinkServiceProperties{
				LoadBalancerFrontendIPConfigurations: []*sdknetwork.FrontendIPConfiguration{
					{
						ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/frontendIPConfigurations', '%s-internal', 'internal-lb-ip-v4')]", m.doc.OpenShiftCluster.Properties.InfraID)),
					},
				},
				IPConfigurations: []*sdknetwork.PrivateLinkServiceIPConfiguration{
					{
						Properties: &sdknetwork.PrivateLinkServiceIPConfigurationProperties{
							Subnet: &sdknetwork.Subnet{
								ID: &m.doc.OpenShiftCluster.Properties.MasterProfile.SubnetID,
							},
						},
						Name: new(m.doc.OpenShiftCluster.Properties.InfraID + "-pls-nic"),
					},
				},
				Visibility: &sdknetwork.PrivateLinkServicePropertiesVisibility{
					Subscriptions: []*string{
						new(m.env.SubscriptionID()),
					},
				},
				AutoApproval: &sdknetwork.PrivateLinkServicePropertiesAutoApproval{
					Subscriptions: []*string{
						new(m.env.SubscriptionID()),
					},
				},
			},
			Name:     new(m.doc.OpenShiftCluster.Properties.InfraID + "-pls"),
			Type:     new("Microsoft.Network/privateLinkServices"),
			Location: &azureRegion,
		},
		APIVersion: azureclient.APIVersion("Microsoft.Network"),
		DependsOn: []string{
			"Microsoft.Network/loadBalancers/" + m.doc.OpenShiftCluster.Properties.InfraID + "-internal",
		},
	}
}

func (m *manager) networkPrivateEndpoint() *arm.Resource {
	npe := &arm.Resource{
		Resource: &sdknetwork.PrivateEndpoint{
			Properties: &sdknetwork.PrivateEndpointProperties{
				Subnet: &sdknetwork.Subnet{
					ID: new(m.doc.OpenShiftCluster.Properties.MasterProfile.SubnetID),
				},
			},
			Name:     new(m.doc.OpenShiftCluster.Properties.InfraID + "-pe"),
			Type:     new("Microsoft.Network/privateEndpoints"),
			Location: &m.doc.OpenShiftCluster.Location,
		},
		APIVersion: azureclient.APIVersion("Microsoft.Network"),
	}

	if m.env.IsLocalDevelopmentMode() {
		// Hack: The private endpoint doesn't really need to be connected to anything in
		// local development, but we have to connect it to something to make the ARM deployment work.
		// So we connect it to the API server PLS. The OTEL exporter will attempt to connect to the
		// cluster API server thinking it's the gateway's OTEL collector, and it will fail. But at least
		// we can check the OTEL exporter logs to observe that the private endpoint got wired in correctly.
		apiServerPls := m.doc.OpenShiftCluster.Properties.ClusterProfile.ResourceGroupID + "/providers/Microsoft.Network/privateLinkServices/" + m.doc.OpenShiftCluster.Properties.InfraID + "-pls"
		npe.Resource.(*sdknetwork.PrivateEndpoint).Properties.ManualPrivateLinkServiceConnections = []*sdknetwork.PrivateLinkServiceConnection{
			{
				Name: new("hack-apiserver-plsconnection"),
				Properties: &sdknetwork.PrivateLinkServiceConnectionProperties{
					PrivateLinkServiceID: new(apiServerPls),
				},
			},
		}
		npe.DependsOn = []string{
			apiServerPls,
		}
	} else {
		npe.Resource.(*sdknetwork.PrivateEndpoint).Properties.ManualPrivateLinkServiceConnections = []*sdknetwork.PrivateLinkServiceConnection{
			{
				Name: new("gateway-plsconnection"),
				Properties: &sdknetwork.PrivateLinkServiceConnectionProperties{
					// TODO: in the future we will need multiple PLSes.
					// It will be necessary to decide which the PLS for
					// a cluster somewhere around here.
					PrivateLinkServiceID: new("/subscriptions/" + m.env.SubscriptionID() + "/resourceGroups/" + m.env.GatewayResourceGroup() + "/providers/Microsoft.Network/privateLinkServices/gateway-pls-001"),
				},
			},
		}
	}

	return npe
}

func (m *manager) networkPublicIPAddress(azureRegion string, name string) *arm.Resource {
	return &arm.Resource{
		Resource: &sdknetwork.PublicIPAddress{
			SKU: &sdknetwork.PublicIPAddressSKU{
				Name: (*sdknetwork.PublicIPAddressSKUName)(new(string(sdknetwork.PublicIPAddressSKUNameStandard))),
			},
			Properties: &sdknetwork.PublicIPAddressPropertiesFormat{
				PublicIPAllocationMethod: (*sdknetwork.IPAllocationMethod)(new(string(sdknetwork.IPAllocationMethodStatic))),
			},
			Zones:    pointerutils.ToSlicePtr(m.doc.OpenShiftCluster.Properties.Zones),
			Name:     &name,
			Type:     new("Microsoft.Network/publicIPAddresses"),
			Location: &azureRegion,
		},
		APIVersion: azureclient.APIVersion("Microsoft.Network"),
	}
}

// networkInternalLoadBalancer creates a new internal LB (not to be used for updates)
func (m *manager) networkInternalLoadBalancer(azureRegion string) *arm.Resource {
	return &arm.Resource{
		Resource: &sdknetwork.LoadBalancer{
			SKU: &sdknetwork.LoadBalancerSKU{
				Name: new(sdknetwork.LoadBalancerSKUNameStandard),
			},
			Properties: &sdknetwork.LoadBalancerPropertiesFormat{
				FrontendIPConfigurations: []*sdknetwork.FrontendIPConfiguration{
					{
						Properties: &sdknetwork.FrontendIPConfigurationPropertiesFormat{
							PrivateIPAllocationMethod: new(sdknetwork.IPAllocationMethodDynamic),
							Subnet: &sdknetwork.Subnet{
								ID: new(m.doc.OpenShiftCluster.Properties.MasterProfile.SubnetID),
							},
						},
						Zones: pointerutils.ToSlicePtr(m.doc.OpenShiftCluster.Properties.Zones),
						Name:  new("internal-lb-ip-v4"),
					},
				},
				BackendAddressPools: []*sdknetwork.BackendAddressPool{
					{
						Name: &m.doc.OpenShiftCluster.Properties.InfraID,
					},
					{
						Name: new("ssh-0"),
					},
					{
						Name: new("ssh-1"),
					},
					{
						Name: new("ssh-2"),
					},
				},
				LoadBalancingRules: []*sdknetwork.LoadBalancingRule{
					{
						Properties: &sdknetwork.LoadBalancingRulePropertiesFormat{
							FrontendIPConfiguration: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/frontendIPConfigurations', '%s-internal', 'internal-lb-ip-v4')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							BackendAddressPool: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/backendAddressPools', '%s-internal', '%[1]s')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							Probe: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/probes', '%s-internal', 'api-internal-probe')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							Protocol:             new(sdknetwork.TransportProtocolTCP),
							LoadDistribution:     new(sdknetwork.LoadDistributionDefault),
							FrontendPort:         new(int32(6443)),
							BackendPort:          new(int32(6443)),
							IdleTimeoutInMinutes: new(int32(30)),
							DisableOutboundSnat:  new(true),
						},
						Name: new("api-internal-v4"),
					},
					{
						Properties: &sdknetwork.LoadBalancingRulePropertiesFormat{
							FrontendIPConfiguration: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/frontendIPConfigurations', '%s-internal', 'internal-lb-ip-v4')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							BackendAddressPool: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/backendAddressPools', '%s-internal', '%[1]s')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							Probe: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/probes', '%s-internal', 'sint-probe')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							Protocol:             new(sdknetwork.TransportProtocolTCP),
							LoadDistribution:     new(sdknetwork.LoadDistributionDefault),
							FrontendPort:         new(int32(22623)),
							BackendPort:          new(int32(22623)),
							IdleTimeoutInMinutes: new(int32(30)),
						},
						Name: new("sint-v4"),
					},
					{
						Properties: &sdknetwork.LoadBalancingRulePropertiesFormat{
							FrontendIPConfiguration: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/frontendIPConfigurations', '%s-internal', 'internal-lb-ip-v4')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							BackendAddressPool: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/backendAddressPools', '%s-internal', 'ssh-0')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							Probe: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/probes', '%s-internal', 'ssh')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							Protocol:             new(sdknetwork.TransportProtocolTCP),
							LoadDistribution:     new(sdknetwork.LoadDistributionDefault),
							FrontendPort:         new(int32(2200)),
							BackendPort:          new(int32(22)),
							IdleTimeoutInMinutes: new(int32(30)),
							DisableOutboundSnat:  new(true),
						},
						Name: new("ssh-0"),
					},
					{
						Properties: &sdknetwork.LoadBalancingRulePropertiesFormat{
							FrontendIPConfiguration: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/frontendIPConfigurations', '%s-internal', 'internal-lb-ip-v4')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							BackendAddressPool: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/backendAddressPools', '%s-internal', 'ssh-1')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							Probe: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/probes', '%s-internal', 'ssh')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							Protocol:             new(sdknetwork.TransportProtocolTCP),
							LoadDistribution:     new(sdknetwork.LoadDistributionDefault),
							FrontendPort:         new(int32(2201)),
							BackendPort:          new(int32(22)),
							IdleTimeoutInMinutes: new(int32(30)),
							DisableOutboundSnat:  new(true),
						},
						Name: new("ssh-1"),
					},
					{
						Properties: &sdknetwork.LoadBalancingRulePropertiesFormat{
							FrontendIPConfiguration: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/frontendIPConfigurations', '%s-internal', 'internal-lb-ip-v4')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							BackendAddressPool: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/backendAddressPools', '%s-internal', 'ssh-2')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							Probe: &sdknetwork.SubResource{
								ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/probes', '%s-internal', 'ssh')]", m.doc.OpenShiftCluster.Properties.InfraID)),
							},
							Protocol:             new(sdknetwork.TransportProtocolTCP),
							LoadDistribution:     new(sdknetwork.LoadDistributionDefault),
							FrontendPort:         new(int32(2202)),
							BackendPort:          new(int32(22)),
							IdleTimeoutInMinutes: new(int32(30)),
							DisableOutboundSnat:  new(true),
						},
						Name: new("ssh-2"),
					},
				},
				Probes: []*sdknetwork.Probe{
					{
						Properties: &sdknetwork.ProbePropertiesFormat{
							Protocol:          new(sdknetwork.ProbeProtocolHTTPS),
							Port:              new(int32(6443)),
							IntervalInSeconds: new(int32(5)),
							NumberOfProbes:    new(int32(2)),
							RequestPath:       new("/readyz"),
						},
						Name: new("api-internal-probe"),
					},
					{
						Properties: &sdknetwork.ProbePropertiesFormat{
							Protocol:          new(sdknetwork.ProbeProtocolHTTPS),
							Port:              new(int32(22623)),
							IntervalInSeconds: new(int32(5)),
							NumberOfProbes:    new(int32(2)),
							RequestPath:       new("/healthz"),
						},
						Name: new("sint-probe"),
					},
					{
						Properties: &sdknetwork.ProbePropertiesFormat{
							Protocol:          new(sdknetwork.ProbeProtocolTCP),
							Port:              new(int32(22)),
							IntervalInSeconds: new(int32(5)),
							NumberOfProbes:    new(int32(2)),
						},
						Name: new("ssh"),
					},
				},
			},
			Name:     new(m.doc.OpenShiftCluster.Properties.InfraID + "-internal"),
			Type:     new("Microsoft.Network/loadBalancers"),
			Location: &azureRegion,
		},
		DependsOn:  []string{},
		APIVersion: azureclient.APIVersion("Microsoft.Network"),
	}
}

func (m *manager) networkPublicLoadBalancer(azureRegion string, outboundIPs []api.ResourceReference) *arm.Resource {
	lb := &sdknetwork.LoadBalancer{
		SKU: &sdknetwork.LoadBalancerSKU{
			Name: new(sdknetwork.LoadBalancerSKUNameStandard),
		},
		Properties: &sdknetwork.LoadBalancerPropertiesFormat{
			FrontendIPConfigurations: []*sdknetwork.FrontendIPConfiguration{},
			BackendAddressPools: []*sdknetwork.BackendAddressPool{
				{
					Name: new(m.doc.OpenShiftCluster.Properties.InfraID),
				},
			},
			LoadBalancingRules: []*sdknetwork.LoadBalancingRule{}, // required to override default LB rules for port 80 and 443
			Probes:             []*sdknetwork.Probe{},             // required to override default LB rules for port 80 and 443
			OutboundRules: []*sdknetwork.OutboundRule{
				{
					Properties: &sdknetwork.OutboundRulePropertiesFormat{
						FrontendIPConfigurations: []*sdknetwork.SubResource{},
						BackendAddressPool: &sdknetwork.SubResource{
							ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/backendAddressPools', '%s', '%[1]s')]", m.doc.OpenShiftCluster.Properties.InfraID)),
						},
						Protocol:             new(sdknetwork.LoadBalancerOutboundRuleProtocolAll),
						IdleTimeoutInMinutes: new(int32(30)),
					},
					Name: new("outbound-rule-v4"),
				},
			},
		},
		Name:     &m.doc.OpenShiftCluster.Properties.InfraID,
		Type:     new("Microsoft.Network/loadBalancers"),
		Location: &azureRegion,
	}

	if m.doc.OpenShiftCluster.Properties.APIServerProfile.Visibility == api.VisibilityPublic {
		lb.Properties.FrontendIPConfigurations = append(lb.Properties.FrontendIPConfigurations, &sdknetwork.FrontendIPConfiguration{
			Properties: &sdknetwork.FrontendIPConfigurationPropertiesFormat{
				PublicIPAddress: &sdknetwork.PublicIPAddress{
					ID: new("[resourceId('Microsoft.Network/publicIPAddresses', '" + m.doc.OpenShiftCluster.Properties.InfraID + "-pip-v4')]"),
				},
			},
			Name: new("public-lb-ip-v4"),
		})

		lb.Properties.LoadBalancingRules = append(lb.Properties.LoadBalancingRules, &sdknetwork.LoadBalancingRule{
			Properties: &sdknetwork.LoadBalancingRulePropertiesFormat{
				FrontendIPConfiguration: &sdknetwork.SubResource{
					ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/frontendIPConfigurations', '%s', 'public-lb-ip-v4')]", m.doc.OpenShiftCluster.Properties.InfraID)),
				},
				BackendAddressPool: &sdknetwork.SubResource{
					ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/backendAddressPools', '%s', '%[1]s')]", m.doc.OpenShiftCluster.Properties.InfraID)),
				},
				Probe: &sdknetwork.SubResource{
					ID: new(fmt.Sprintf("[resourceId('Microsoft.Network/loadBalancers/probes', '%s', 'api-internal-probe')]", m.doc.OpenShiftCluster.Properties.InfraID)),
				},
				Protocol:             new(sdknetwork.TransportProtocolTCP),
				LoadDistribution:     new(sdknetwork.LoadDistributionDefault),
				FrontendPort:         new(int32(6443)),
				BackendPort:          new(int32(6443)),
				IdleTimeoutInMinutes: new(int32(30)),
				DisableOutboundSnat:  new(true),
			},
			Name: new("api-internal-v4"),
		})

		lb.Properties.Probes = append(lb.Properties.Probes, &sdknetwork.Probe{
			Properties: &sdknetwork.ProbePropertiesFormat{
				Protocol:          new(sdknetwork.ProbeProtocolHTTPS),
				Port:              new(int32(6443)),
				IntervalInSeconds: new(int32(5)),
				NumberOfProbes:    new(int32(2)),
				RequestPath:       new("/readyz"),
			},
			Name: new("api-internal-probe"),
		})
	}

	if m.doc.OpenShiftCluster.Properties.NetworkProfile.LoadBalancerProfile.ManagedOutboundIPs != nil {
		for i := len(lb.Properties.FrontendIPConfigurations); i < m.doc.OpenShiftCluster.Properties.NetworkProfile.LoadBalancerProfile.ManagedOutboundIPs.Count; i++ {
			resourceGroupID := m.doc.OpenShiftCluster.Properties.ClusterProfile.ResourceGroupID
			frontendIPConfigName := stringutils.LastTokenByte(outboundIPs[i].ID, '/')
			frontendConfigID := fmt.Sprintf("%s/providers/Microsoft.Network/loadBalancers/%s/frontendIPConfigurations/%s", resourceGroupID, *lb.Name, frontendIPConfigName)
			lb.Properties.FrontendIPConfigurations = append(lb.Properties.FrontendIPConfigurations, newFrontendIPConfig(frontendIPConfigName, frontendConfigID, outboundIPs[i].ID))
		}

		for i := 0; i < m.doc.OpenShiftCluster.Properties.NetworkProfile.LoadBalancerProfile.ManagedOutboundIPs.Count; i++ {
			resourceGroupID := m.doc.OpenShiftCluster.Properties.ClusterProfile.ResourceGroupID
			if i == 0 && m.doc.OpenShiftCluster.Properties.APIServerProfile.Visibility == api.VisibilityPublic {
				frontendIPConfigName := "public-lb-ip-v4"
				frontendConfigID := fmt.Sprintf("%s/providers/Microsoft.Network/loadBalancers/%s/frontendIPConfigurations/%s", resourceGroupID, *lb.Name, frontendIPConfigName)
				lb.Properties.OutboundRules[0].Properties.FrontendIPConfigurations = append(lb.Properties.OutboundRules[0].Properties.FrontendIPConfigurations, newOutboundRuleFrontendIPConfig(frontendConfigID))
				continue
			}
			frontendIPConfigName := stringutils.LastTokenByte(outboundIPs[i].ID, '/')
			frontendConfigID := fmt.Sprintf("%s/providers/Microsoft.Network/loadBalancers/%s/frontendIPConfigurations/%s", resourceGroupID, *lb.Name, frontendIPConfigName)
			lb.Properties.OutboundRules[0].Properties.FrontendIPConfigurations = append(lb.Properties.OutboundRules[0].Properties.FrontendIPConfigurations, newOutboundRuleFrontendIPConfig(frontendConfigID))
		}
	}

	armResource := &arm.Resource{
		Resource:   lb,
		APIVersion: azureclient.APIVersion("Microsoft.Network"),
		DependsOn:  []string{},
	}

	if m.doc.OpenShiftCluster.Properties.NetworkProfile.LoadBalancerProfile.ManagedOutboundIPs == nil && m.doc.OpenShiftCluster.Properties.APIServerProfile.Visibility == api.VisibilityPublic {
		armResource.DependsOn = append(armResource.DependsOn, "Microsoft.Network/publicIPAddresses/"+m.doc.OpenShiftCluster.Properties.InfraID+"-pip-v4")
	}

	for _, ip := range outboundIPs {
		ipName := stringutils.LastTokenByte(ip.ID, '/')
		armResource.DependsOn = append(armResource.DependsOn, "Microsoft.Network/publicIPAddresses/"+ipName)
	}

	return armResource
}
