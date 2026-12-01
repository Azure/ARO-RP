package cluster

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"encoding/json"

	"github.com/sirupsen/logrus"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/go-autorest/autorest"

	"github.com/Azure/ARO-RP/pkg/api"
	v20250725 "github.com/Azure/ARO-RP/pkg/api/v20250725"
	"github.com/Azure/ARO-RP/pkg/client/sdk/resourcemanager/redhatopenshift/armredhatopenshift"
	"github.com/Azure/ARO-RP/pkg/env"
	utilarmredhatopenshift "github.com/Azure/ARO-RP/pkg/util/azureclient/azuresdk/armredhatopenshift"
)

type InternalVersionsClient interface {
	List(ctx context.Context, location string) ([]*api.OpenShiftVersion, error)
}

type clientVersion interface {
	armredhatopenshift.OpenShiftVersion
}

type apiVersion interface {
	v20250725.OpenShiftVersion
}

type externalVersionsClient[ClientVersion clientVersion] interface {
	List(ctx context.Context, location string, options *armredhatopenshift.OpenShiftVersionsClientListOptions) ([]*armredhatopenshift.OpenShiftVersion, error)
}

type internalVersionsClient[ClientVersion clientVersion, ApiVersion apiVersion] struct {
	externalVersionsClient externalVersionsClient[ClientVersion]
	converter              api.OpenShiftVersionConverter
}

func NewInternalVersionsClient(log *logrus.Entry, environment env.Core, authorizer autorest.Authorizer) (InternalVersionsClient, error) {
	log.Infof("Using ARO API version [%s]", v20250725.APIVersion)
	options := environment.Environment().EnvironmentCredentialOptions()
	spTokenCredential, err := azidentity.NewEnvironmentCredential(options)
	if err != nil {
		return nil, err
	}

	externalVersionsClient, err := utilarmredhatopenshift.NewOpenShiftVersionsClient(environment.SubscriptionID(), spTokenCredential, environment.ArmClientOptions())
	if err != nil {
		return nil, err
	}

	return &internalVersionsClient[armredhatopenshift.OpenShiftVersion, v20250725.OpenShiftVersion]{
		externalVersionsClient: externalVersionsClient,
		converter:              api.APIs[v20250725.APIVersion].OpenShiftVersionConverter,
	}, nil
}

func (c *internalVersionsClient[ClientVersion, ApiVersion]) List(ctx context.Context, location string) ([]*api.OpenShiftVersion, error) {
	verExt, err := c.externalVersionsClient.List(ctx, location, nil)
	if err != nil {
		return nil, err
	}

	r := []*api.OpenShiftVersion{}

	for _, v := range verExt {
		x := *v
		inVal, err := c.toInternal(ClientVersion(x))
		if err != nil {
			return nil, err
		}
		r = append(r, inVal)
	}

	return r, nil
}

// We use JSON marshaling/unmarshaling to convert between our "external/versioned" Version struct in pkg/api,
// and the struct in the generated clients
func (c *internalVersionsClient[ClientVersion, ApiVersion]) toExternal(oc *api.OpenShiftVersion) (*ClientVersion, error) {
	apiExt := c.converter.ToExternal(oc)
	ocExt := new(ClientVersion)

	data, err := json.Marshal(apiExt)
	if err != nil {
		return ocExt, err
	}

	err = json.Unmarshal(data, &ocExt)
	return ocExt, err
}

func (c *internalVersionsClient[ClientVersion, ApiVersion]) toInternal(ocExt ClientVersion) (*api.OpenShiftVersion, error) {
	oc := &api.OpenShiftVersion{}
	apiExt := new(ApiVersion)

	data, err := json.Marshal(ocExt)
	if err != nil {
		return oc, err
	}

	err = json.Unmarshal(data, apiExt)
	if err != nil {
		return oc, err
	}
	c.converter.ToInternal(apiExt, oc)
	return oc, nil
}
