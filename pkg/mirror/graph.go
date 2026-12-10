package mirror

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"strings"

	"github.com/Azure/ARO-RP/pkg/util/version"
)

type Node struct {
	Version  string         `json:"version,omitempty"`
	Payload  string         `json:"payload,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

var SupportedOpenShiftVersionLimit = version.NewVersion(5, 0, 0)

// ValidateReleaseVersion prevents unsupported OpenShift release payloads from
// entering ARO registries.
func ValidateReleaseVersion(releaseVersion string) error {
	parsedVersion, err := version.ParseVersion(releaseVersion)
	if err != nil {
		return err
	}

	// Above max version
	if !parsedVersion.Lt(SupportedOpenShiftVersionLimit) {
		return fmt.Errorf("refusing to mirror unsupported OpenShift major version %s", releaseVersion)
	}

	return nil
}

// Filter non-suffixed versions from a minimum.
func VersionFilter(minVersion version.Version, maxVersion version.Version) func(version.Version) (bool, bool) {
	return func(vsn version.Version) (bool, bool) {
		_, suffix := vsn.Components()
		// suffixes are for nightlies/rcs/etc which we don't want to mirror
		if suffix != "" {
			return false, true
		}

		// if incoming version < min - skip
		if vsn.Lt(minVersion) {
			return false, true
		}

		// Ensure below the max version
		if !vsn.Lt(maxVersion) {
			return false, true
		}

		return true, true
	}
}

// AddFromGraph adds versions from the OpenShift release graph, where
// filter(version) returns true
func AddFromGraph(ctx context.Context, filter func(ver version.Version) (bool, bool)) ([]Node, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://amd64.ocp.releases.ci.openshift.org/graph", nil)
	if err != nil {
		return nil, err
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code %d", resp.StatusCode)
	}

	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		return nil, err
	}

	if mediaType != "application/vnd.redhat.cincinnati.graph+json" {
		return nil, fmt.Errorf("unexpected content type %q", resp.Header.Get("Content-Type"))
	}

	var g *struct {
		Nodes []Node   `json:"nodes,omitempty"`
		Edges [][2]int `json:"edges,omitempty"`
	}

	err = json.NewDecoder(resp.Body).Decode(&g)
	if err != nil {
		return nil, err
	}

	releases := make([]Node, 0, len(g.Nodes))
	for _, node := range g.Nodes {
		vsn, err := version.ParseVersion(node.Version)
		if err != nil {
			return nil, err
		}

		include, keepProcessing := filter(vsn)

		if !include && !keepProcessing {
			break
		} else if !include {
			continue
		}

		node.Payload = strings.Replace(node.Payload, "registry.ci.openshift.org/ocp/release", "quay.io/openshift-release-dev/ocp-release", 1)

		releases = append(releases, node)

		if !keepProcessing {
			break
		}
	}

	return releases, nil
}

// VersionInfo fetches the Node containing the version payload
func VersionInfo(ctx context.Context, ver version.Version) (Node, error) {
	nodes, err := AddFromGraph(ctx, VersionFilter(ver, SupportedOpenShiftVersionLimit))
	if err != nil {
		return Node{}, err
	}

	for _, node := range nodes {
		if strings.EqualFold(node.Version, ver.String()) {
			return node, nil
		}
	}

	return Node{}, fmt.Errorf("version '%s' not found", ver.String())
}
