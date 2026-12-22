package cluster

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/sirupsen/logrus"

	armnetwork_sdk "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v6"

	"github.com/Azure/ARO-RP/pkg/api"
	"github.com/Azure/ARO-RP/pkg/database"
	"github.com/Azure/ARO-RP/pkg/env"
	"github.com/Azure/ARO-RP/pkg/util/arm"
	"github.com/Azure/ARO-RP/pkg/util/azureclient/azuresdk/armcompute"
	"github.com/Azure/ARO-RP/pkg/util/azureclient/azuresdk/armnetwork"
	"github.com/Azure/ARO-RP/pkg/util/azurezones"
	"github.com/Azure/ARO-RP/pkg/util/computeskus"
	"github.com/Azure/ARO-RP/pkg/util/stringutils"
)

const internalLBFrontendIPName = "internal-lb-ip-v4"

// temporaryFIPToken is a fixed random token in the migration's temporary
// frontend IP name, so that the name is unlikely to match one that anyone
// else created.
const temporaryFIPToken = "7kvhr"

// temporaryFIPNameRegexp matches the migration's temporary frontend IP names,
// including the "<unix time>-ip" form used by earlier versions.
var temporaryFIPNameRegexp = regexp.MustCompile(`^[0-9]+-(temp-aro-` + temporaryFIPToken + `-)?ip$`)

var (
	errFetchInternalLBs = errors.New("error fetching internal load balancer")
	errVMAvailability   = errors.New("error determining the VM SKU availability")
)

func (m *manager) migrateInternalLoadBalancerZones(ctx context.Context) error {
	updateFunc := func(ctx context.Context, f database.OpenShiftClusterDocumentMutator) (*api.OpenShiftClusterDocument, error) {
		return m.db.PatchWithLease(ctx, m.doc.Key, f)
	}

	doc, err := MigrateInternalLoadBalancerZones(ctx, m.env, m.log, updateFunc, m.armLoadBalancers, m.armClusterPrivateLinkServices, m.armResourceSKUs, m.doc)
	if err != nil {
		return err
	}
	m.doc = doc
	return nil
}

func MigrateInternalLoadBalancerZones(
	ctx context.Context,
	_env env.Interface, log *logrus.Entry, updateOc database.OpenShiftClusterDocumentMutatorRunner, armLoadBalancersClient armnetwork.LoadBalancersClient, armClusterPrivateLinkServices armnetwork.PrivateLinkServicesClient, resourceSkusClient armcompute.ResourceSKUsClient, doc *api.OpenShiftClusterDocument,
) (*api.OpenShiftClusterDocument, error) {
	location := doc.OpenShiftCluster.Location
	resourceGroupName := stringutils.LastTokenByte(doc.OpenShiftCluster.Properties.ClusterProfile.ResourceGroupID, '/')
	infraID := doc.OpenShiftCluster.Properties.InfraID

	lb, err := GetInternalLoadBalancer(ctx, armLoadBalancersClient, doc.OpenShiftCluster.Properties)
	if err != nil {
		return doc, err
	}

	lbName := *lb.Name
	for _, config := range lb.Properties.FrontendIPConfigurations {
		if *config.Name == internalLBFrontendIPName && len(config.Zones) > 0 {
			log.Info("internal load balancer frontend IP already zone-redundant, no need to continue")
			return doc, nil
		}
	}

	filteredSkus, err := computeskus.SelectVMSkusInCurrentRegion(ctx, log, resourceSkusClient, location, []string{string(doc.OpenShiftCluster.Properties.MasterProfile.VMSize)})
	if err != nil {
		return doc, err
	}

	controlPlaneSKU, err := checkSKUAvailability(filteredSkus, location, "properties.masterProfile.VMSize", string(doc.OpenShiftCluster.Properties.MasterProfile.VMSize))
	if err != nil {
		return doc, errors.Join(errVMAvailability, err)
	}

	// Set RP-level options for expanded AZs
	zoneChecker := azurezones.NewManager(
		_env.FeatureIsSet(env.FeatureEnableClusterExpandedAvailabilityZones))

	controlPlaneZones := zoneChecker.FilterZones(computeskus.Zones(controlPlaneSKU))

	if len(controlPlaneZones) == 0 {
		log.Info("non-zonal control plane SKU, not adding zone-redundant frontend IP")
		return doc, nil
	}

	lbZones := []*string{}
	for _, z := range controlPlaneZones {
		lbZones = append(lbZones, new(z))
	}

	ilbBackendPoolID := fmt.Sprintf("%s/backendAddressPools/%s", *lb.ID, infraID)
	if doc.OpenShiftCluster.Properties.ArchitectureVersion == api.ArchitectureVersionV1 {
		ilbBackendPoolID = ilbBackendPoolID + "-internal-controlplane-v4"
	}

	pls, err := armClusterPrivateLinkServices.Get(ctx, resourceGroupName, infraID+"-pls", nil)
	if err != nil {
		return doc, fmt.Errorf("failure fetching PLS: %w", err)
	}

	log.Info("load balancer zonal migration: starting critical section")

	// STEP ONE: disassociate the PLS from the existing frontend IP configuration
	temporaryFIPName := fmt.Sprintf("%d-temp-aro-%s-ip", _env.Now().Unix(), temporaryFIPToken)
	temporaryFIPConfig := &armnetwork_sdk.FrontendIPConfiguration{
		Properties: &armnetwork_sdk.FrontendIPConfigurationPropertiesFormat{
			PrivateIPAllocationMethod: new(armnetwork_sdk.IPAllocationMethodDynamic),
			Subnet: &armnetwork_sdk.Subnet{
				ID: new(doc.OpenShiftCluster.Properties.MasterProfile.SubnetID),
			},
		},
		Zones: lbZones,
		Name:  new(temporaryFIPName),
	}
	// firstly, create a temporary frontend IP configuration
	lb.Properties.FrontendIPConfigurations = append(lb.Properties.FrontendIPConfigurations, temporaryFIPConfig)
	err = arm.Retryable(ctx, func() error {
		return armLoadBalancersClient.CreateOrUpdateAndWait(ctx, resourceGroupName, lbName, *lb, nil)
	}, log, "adding temporary frontend IP to load balancer "+lbName)
	if err != nil {
		log.Errorf("FAILURE IN CRITICAL SECTION: '%v'", err)
		return doc, fmt.Errorf("failure updating internal load balancer: %w", err)
	}

	// associate the temporary frontend IP with the PLS (since it always needs one)
	pls.Properties.LoadBalancerFrontendIPConfigurations = []*armnetwork_sdk.FrontendIPConfiguration{
		{
			ID: new(fmt.Sprintf("%s/frontendIPConfigurations/%s", *lb.ID, temporaryFIPName)),
		},
	}
	log.Infof("associating temporary frontend IP (%s) to PLS", temporaryFIPName)
	err = arm.Retryable(ctx, func() error {
		return armClusterPrivateLinkServices.CreateOrUpdateAndWait(ctx, resourceGroupName, infraID+"-pls", pls.PrivateLinkService, nil)
	}, log, "associating temporary frontend IP to PLS")
	if err != nil {
		log.Errorf("FAILURE IN CRITICAL SECTION - PLS MAY NOW BE DISCONNECTED FROM LB: '%v'", err)
		return doc, fmt.Errorf("failure disassociating LB frontend IP from PLS: %w", err)
	}

	// STEP TWO: delete the existing frontend IP configuration and the LB rules
	// that reference it. Keep the bogus config since it's in use by the PLS,
	// and keep any other frontend IP configurations and rules (for example
	// those created by the cloud provider for internal LoadBalancer Services).
	lb.Properties.FrontendIPConfigurations = withoutFrontendIPConfiguration(lb.Properties.FrontendIPConfigurations, internalLBFrontendIPName)
	lb.Properties.LoadBalancingRules = withoutRulesForFrontendIPConfiguration(lb.Properties.LoadBalancingRules, internalLBFrontendIPName)
	log.Info("removing old frontend IP")
	err = arm.Retryable(ctx, func() error {
		return armLoadBalancersClient.CreateOrUpdateAndWait(ctx, resourceGroupName, lbName, *lb, nil)
	}, log, "removing old frontend IP from load balancer "+lbName)
	if err != nil {
		log.Errorf("FAILURE IN CRITICAL SECTION - API-INT RULES MAY NOW BE MISSING: '%v'", err)
		return doc, fmt.Errorf("failure updating internal load balancer: %w", err)
	}

	// STEP THREE: add a new zonal LB frontend IP with the same IP address as the old one
	frontendConfigID := fmt.Sprintf("%s/frontendIPConfigurations/%s", *lb.ID, internalLBFrontendIPName)
	newFrontendIP := &armnetwork_sdk.FrontendIPConfiguration{
		Properties: &armnetwork_sdk.FrontendIPConfigurationPropertiesFormat{
			PrivateIPAllocationMethod: new(armnetwork_sdk.IPAllocationMethodStatic),
			PrivateIPAddress:          new(doc.OpenShiftCluster.Properties.APIServerProfile.IntIP),
			Subnet: &armnetwork_sdk.Subnet{
				ID: new(doc.OpenShiftCluster.Properties.MasterProfile.SubnetID),
			},
		},
		Zones: lbZones,
		Name:  new(internalLBFrontendIPName),
	}

	lb.Properties.FrontendIPConfigurations = append(lb.Properties.FrontendIPConfigurations, newFrontendIP)

	// Add new load balancing rules referencing the new zonal frontend IP
	apiProbeID := fmt.Sprintf("%s/probes/%s", *lb.ID, "api-internal-probe")
	sintProbeID := fmt.Sprintf("%s/probes/%s", *lb.ID, "sint-probe")

	lb.Properties.LoadBalancingRules = append(lb.Properties.LoadBalancingRules,
		&armnetwork_sdk.LoadBalancingRule{
			Name: new("api-internal-v4"),
			Properties: &armnetwork_sdk.LoadBalancingRulePropertiesFormat{
				FrontendIPConfiguration: &armnetwork_sdk.SubResource{
					ID: new(frontendConfigID),
				},
				BackendAddressPool: &armnetwork_sdk.SubResource{
					ID: new(ilbBackendPoolID),
				},
				Probe: &armnetwork_sdk.SubResource{
					ID: new(apiProbeID),
				},
				Protocol:             new(armnetwork_sdk.TransportProtocolTCP),
				LoadDistribution:     new(armnetwork_sdk.LoadDistributionDefault),
				FrontendPort:         new(int32(6443)),
				BackendPort:          new(int32(6443)),
				IdleTimeoutInMinutes: new(int32(30)),
				DisableOutboundSnat:  new(true),
			},
		},
		&armnetwork_sdk.LoadBalancingRule{
			Name: new("sint-v4"),
			Properties: &armnetwork_sdk.LoadBalancingRulePropertiesFormat{
				FrontendIPConfiguration: &armnetwork_sdk.SubResource{
					ID: new(frontendConfigID),
				},
				BackendAddressPool: &armnetwork_sdk.SubResource{
					ID: new(ilbBackendPoolID),
				},
				Probe: &armnetwork_sdk.SubResource{
					ID: new(sintProbeID),
				},
				Protocol:             new(armnetwork_sdk.TransportProtocolTCP),
				LoadDistribution:     new(armnetwork_sdk.LoadDistributionDefault),
				FrontendPort:         new(int32(22623)),
				BackendPort:          new(int32(22623)),
				IdleTimeoutInMinutes: new(int32(30)),
			},
		},
	)

	log.Info("updating internal load balancer with zone-redundant frontend IP")
	err = arm.Retryable(ctx, func() error {
		return armLoadBalancersClient.CreateOrUpdateAndWait(ctx, resourceGroupName, lbName, *lb, nil)
	}, log, "updating load balancer "+lbName+" with zone-redundant frontend IP")
	if err != nil {
		log.Errorf("FAILURE IN CRITICAL SECTION - API-INT RULES MAY NOW BE MISSING: '%v'", err)
		return doc, fmt.Errorf("failure updating internal load balancer: %w", err)
	}

	// STEP FOUR: reassociate the frontend IP to the PLS
	log.Info("reassociating frontend IP with PLS")
	pls.Properties.LoadBalancerFrontendIPConfigurations = []*armnetwork_sdk.FrontendIPConfiguration{
		{
			ID: new(frontendConfigID),
		},
	}
	err = arm.Retryable(ctx, func() error {
		return armClusterPrivateLinkServices.CreateOrUpdateAndWait(ctx, resourceGroupName, infraID+"-pls", pls.PrivateLinkService, nil)
	}, log, "reassociating frontend IP with PLS")
	if err != nil {
		log.Errorf("FAILURE IN CRITICAL SECTION - PLS MAY NOW BE DISCONNECTED FROM LB: '%v'", err)
		return doc, fmt.Errorf("failure disassociating LB frontend IP from PLS: %w", err)
	}

	// STEP FIVE: remove bogus frontend IP to clean up, along with any left
	// behind by an earlier attempt
	log.Info("cleaning up temporary frontend IP")
	// keep the API frontend IP first to preserve the established frontend ordering
	lb.Properties.FrontendIPConfigurations = append(
		[]*armnetwork_sdk.FrontendIPConfiguration{newFrontendIP},
		withoutTemporaryFrontendIPConfigurations(lb.Properties, withoutFrontendIPConfiguration(lb.Properties.FrontendIPConfigurations, internalLBFrontendIPName))...,
	)
	err = arm.Retryable(ctx, func() error {
		return armLoadBalancersClient.CreateOrUpdateAndWait(ctx, resourceGroupName, lbName, *lb, nil)
	}, log, "cleaning up temporary frontend IP from load balancer "+lbName)
	if err != nil {
		log.Errorf("FAILURE IN CRITICAL SECTION - API-INT RULES MAY NOW BE MISSING: '%v'", err)
		return doc, fmt.Errorf("failure updating internal load balancer: %w", err)
	}

	log.Info("critical section complete, api-int migrated")

	// Update the document with the internal LB zones
	doc, err = updateOc(ctx, func(oscd *api.OpenShiftClusterDocument) error {
		oscd.OpenShiftCluster.Properties.Zones = controlPlaneZones
		return nil
	})
	if err != nil {
		return doc, fmt.Errorf("failure updating cluster doc with load balancer zones: %w", err)
	}
	return doc, nil
}

// withoutFrontendIPConfiguration returns the frontend IP configurations other
// than the one with the given name.
func withoutFrontendIPConfiguration(configs []*armnetwork_sdk.FrontendIPConfiguration, name string) []*armnetwork_sdk.FrontendIPConfiguration {
	result := []*armnetwork_sdk.FrontendIPConfiguration{}
	for _, c := range configs {
		if c.Name != nil && strings.EqualFold(*c.Name, name) {
			continue
		}
		result = append(result, c)
	}
	return result
}

// withoutTemporaryFrontendIPConfigurations returns the frontend IP
// configurations other than the migration's temporary ones. The migration
// never adds rules to its temporary frontend IPs, so a frontend IP with a
// matching name that a rule in props still references is kept.
func withoutTemporaryFrontendIPConfigurations(props *armnetwork_sdk.LoadBalancerPropertiesFormat, configs []*armnetwork_sdk.FrontendIPConfiguration) []*armnetwork_sdk.FrontendIPConfiguration {
	referenced := referencedFrontendIPConfigurationNames(props)
	result := []*armnetwork_sdk.FrontendIPConfiguration{}
	for _, c := range configs {
		if c.Name != nil && temporaryFIPNameRegexp.MatchString(*c.Name) && !referenced[strings.ToLower(*c.Name)] {
			continue
		}
		result = append(result, c)
	}
	return result
}

// referencedFrontendIPConfigurationNames returns the lower-cased names of the
// frontend IP configurations referenced by the load balancer's rules.
func referencedFrontendIPConfigurationNames(props *armnetwork_sdk.LoadBalancerPropertiesFormat) map[string]bool {
	ids := []*armnetwork_sdk.SubResource{}
	for _, r := range props.LoadBalancingRules {
		if r != nil && r.Properties != nil {
			ids = append(ids, r.Properties.FrontendIPConfiguration)
		}
	}
	for _, r := range props.InboundNatRules {
		if r != nil && r.Properties != nil {
			ids = append(ids, r.Properties.FrontendIPConfiguration)
		}
	}
	for _, p := range props.InboundNatPools {
		if p != nil && p.Properties != nil {
			ids = append(ids, p.Properties.FrontendIPConfiguration)
		}
	}
	for _, r := range props.OutboundRules {
		if r != nil && r.Properties != nil {
			ids = append(ids, r.Properties.FrontendIPConfigurations...)
		}
	}

	names := map[string]bool{}
	for _, id := range ids {
		if id != nil && id.ID != nil {
			parts := strings.Split(*id.ID, "/")
			names[strings.ToLower(parts[len(parts)-1])] = true
		}
	}
	return names
}

// withoutRulesForFrontendIPConfiguration returns the load balancing rules
// other than those that reference the frontend IP configuration with the given
// name.
func withoutRulesForFrontendIPConfiguration(rules []*armnetwork_sdk.LoadBalancingRule, name string) []*armnetwork_sdk.LoadBalancingRule {
	suffix := strings.ToLower("/frontendIPConfigurations/" + name)
	result := []*armnetwork_sdk.LoadBalancingRule{}
	for _, r := range rules {
		if r.Properties != nil && r.Properties.FrontendIPConfiguration != nil && r.Properties.FrontendIPConfiguration.ID != nil &&
			strings.HasSuffix(strings.ToLower(*r.Properties.FrontendIPConfiguration.ID), suffix) {
			continue
		}
		result = append(result, r)
	}
	return result
}

func GetInternalLoadBalancer(ctx context.Context, armLoadBalancersClient armnetwork.LoadBalancersClient, ocProps api.OpenShiftClusterProperties) (*armnetwork_sdk.LoadBalancer, error) {
	infraID := ocProps.InfraID
	if infraID == "" {
		infraID = "aro"
	}

	resourceGroup := stringutils.LastTokenByte(ocProps.ClusterProfile.ResourceGroupID, '/')

	var lbName string
	switch ocProps.ArchitectureVersion {
	case api.ArchitectureVersionV1:
		lbName = infraID + "-internal-lb"
	case api.ArchitectureVersionV2:
		lbName = infraID + "-internal"
	default:
		return nil, fmt.Errorf("unknown architecture version %d", ocProps.ArchitectureVersion)
	}

	lb, err := armLoadBalancersClient.Get(ctx, resourceGroup, lbName, nil)
	if err != nil {
		return nil, errors.Join(errFetchInternalLBs, err)
	}
	return &lb.LoadBalancer, nil
}
