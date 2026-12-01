package armredhatopenshift

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"

	armredhatopenshift "github.com/Azure/ARO-RP/pkg/client/sdk/resourcemanager/redhatopenshift/armredhatopenshift"
)

type OpenShiftVersionsAddons interface {
	List(ctx context.Context, location string, options *armredhatopenshift.OpenShiftVersionsClientListOptions) ([]*armredhatopenshift.OpenShiftVersion, error)
}

func (c *openShiftVersionsClient) List(ctx context.Context, location string, options *armredhatopenshift.OpenShiftVersionsClientListOptions) (result []*armredhatopenshift.OpenShiftVersion, err error) {
	pager := c.NewListPager(location, options)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		result = append(result, page.Value...)
	}
	return result, nil
}
