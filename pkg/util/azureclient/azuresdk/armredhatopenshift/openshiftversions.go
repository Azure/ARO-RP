package armredhatopenshift

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"

	armredhatopenshift "github.com/Azure/ARO-RP/pkg/client/sdk/resourcemanager/redhatopenshift/armredhatopenshift"
)

type OpenShiftVersionsClient interface {
	OpenShiftVersionsAddons
}

type openShiftVersionsClient struct {
	*armredhatopenshift.OpenShiftVersionsClient
}

var _ OpenShiftVersionsClient = &openShiftVersionsClient{}

func NewOpenShiftVersionsClient(subscriptionID string, credential azcore.TokenCredential, options *arm.ClientOptions) (OpenShiftVersionsClient, error) {
	options = configureDevMode(options)

	client, err := armredhatopenshift.NewOpenShiftVersionsClient(subscriptionID, credential, options)
	if err != nil {
		return nil, err
	}

	return &openShiftVersionsClient{
		OpenShiftVersionsClient: client,
	}, nil
}
