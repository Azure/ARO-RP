package cluster

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"fmt"

	"github.com/Azure/ARO-RP/pkg/api"
	"github.com/Azure/ARO-RP/pkg/env"
	"github.com/Azure/ARO-RP/pkg/util/arm"
	"github.com/Azure/ARO-RP/pkg/util/stringutils"
)

func (m *manager) createOrUpdateDenyAssignment(ctx context.Context) error {
	if m.env.FeatureIsSet(env.FeatureDisableDenyAssignments) {
		return nil
	}

	var validationErrs []error
	if m.doc.OpenShiftCluster.UsesWorkloadIdentity() {
		for operatorName, identity := range m.doc.OpenShiftCluster.Properties.PlatformWorkloadIdentityProfile.PlatformWorkloadIdentities {
			if identity.ObjectID == "" {
				validationErrs = append(validationErrs, fmt.Errorf("ObjectID for identity %s is empty", operatorName))
			}
		}
	} else {
		if m.doc.OpenShiftCluster.Properties.ServicePrincipalProfile == nil {
			validationErrs = append(validationErrs, fmt.Errorf("ServicePrincipalProfile is empty"))
		} else if m.doc.OpenShiftCluster.Properties.ServicePrincipalProfile.SPObjectID == "" {
			validationErrs = append(validationErrs, fmt.Errorf("SPObjectID is empty"))
		}
	}

	if validationErr := errors.Join(validationErrs...); validationErr != nil {
		if m.doc.OpenShiftCluster.Properties.ProvisioningState == api.ProvisioningStateAdminUpdating {
			m.log.Printf("skipping createOrUpdateDenyAssignment: %v", validationErr)
			return nil
		}
		return fmt.Errorf("createOrUpdateDenyAssignment failed: %w", validationErr)
	}

	resourceGroup := stringutils.LastTokenByte(m.doc.OpenShiftCluster.Properties.ClusterProfile.ResourceGroupID, '/')

	resources := []*arm.Resource{
		m.denyAssignment(),
	}

	if m.doc.OpenShiftCluster.UsesWorkloadIdentity() {
		resources = append(resources, m.platformWorkloadIdentityDenyAssignments()...)
	}

	t := &arm.Template{
		Schema:         "https://schema.management.azure.com/schemas/2015-01-01/deploymentTemplate.json#",
		ContentVersion: "1.0.0.0",
		Resources:      resources,
	}

	return arm.Retryable(ctx, func() error {
		return arm.DeployTemplate(ctx, m.log, m.deployments, resourceGroup, "storage", t, nil)
	}, m.log, "deploying deny assignment")
}
