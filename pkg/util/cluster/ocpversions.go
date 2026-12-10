package cluster

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"fmt"

	pkgmirror "github.com/Azure/ARO-RP/pkg/mirror"
	"github.com/Azure/ARO-RP/pkg/util/version"
)

// Search for a specific version in the install graph.
func WantSpecificVersion(ver version.Version) func(inp version.Version) (bool, bool) {
	return func(inp version.Version) (bool, bool) {
		if inp.String() == ver.String() {
			// If we have the singular version, we can ignore everything else
			return true, false
		}
		return false, true
	}
}

// Get the OpenShift stream data for a given version string using the same
// source that pkg/mirror does (the OpenShift releases graph).
func getStreamFromOpenShiftReleases(ctx context.Context, versionString string) (version.Stream, error) {
	thisVersion, err := version.ParseVersion(versionString)
	if err != nil {
		return version.Stream{}, fmt.Errorf("while parsing target version: %w", err)
	}

	allVersions, err := pkgmirror.AddFromGraph(ctx, WantSpecificVersion(thisVersion))
	if err != nil {
		return version.Stream{}, fmt.Errorf("while fetching release graph: %w", err)
	}

	for _, node := range allVersions {
		if node.Version == versionString {
			p, err := version.ParseVersion(node.Version)
			if err != nil {
				return version.Stream{}, fmt.Errorf("while parsing version from release graph: %w", err)
			}

			return version.Stream{
				Version:  p,
				PullSpec: node.Payload,
			}, nil
		}
	}

	return version.Stream{}, errors.New("version not found in version graph")
}
