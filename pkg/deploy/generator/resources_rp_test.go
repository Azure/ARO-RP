package generator

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Azure/ARO-RP/pkg/util/version"
)

func TestRPVMSSOTelImage(t *testing.T) {
	resource := (&generator{production: true}).rpVMSS()
	data, err := json.Marshal(resource)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "'OTELIMAGE=''"+version.OTelImage("")+"''") {
		t.Fatal("generated VMSS does not contain the configured MISE OTEL image reference")
	}
}

func TestCosmosDBMIMOThroughputIndependence(t *testing.T) {
	// Guard against https://redhat.atlassian.net/browse/ARO-28856: the MIMO
	// containers must not silently re-inherit the Gateway container's throughput.
	g := &generator{production: true}
	tmpl := g.rpTemplate()
	data, err := g.templateFixup(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)

	checks := []struct {
		container string
		want      string
	}{
		{"MaintenanceManifests", "[parameters('cosmosDB').mimoManifestsProvisionedThroughput]"},
		{"MaintenanceSchedules", "[parameters('cosmosDB').mimoSchedulesProvisionedThroughput]"},
	}
	for _, tt := range checks {
		marker := `"` + tt.container + `"`
		idx := strings.Index(s, marker)
		if idx == -1 {
			t.Fatalf("container %s not found in generated template", tt.container)
		}
		// Throughput is in properties.options which appears *before* the resource id,
		// so look on both sides of the marker.
		start := idx - 2000
		if start < 0 {
			start = 0
		}
		end := idx + 2000
		if end > len(s) {
			end = len(s)
		}
		window := s[start:end]
		if !strings.Contains(window, tt.want) {
			t.Fatalf("container %s does not use %s, window: %s", tt.container, tt.want, window[:500])
		}
		if strings.Contains(window, "[parameters('cosmosDB').gatewayProvisionedThroughput]") {
			t.Fatalf("container %s incorrectly uses gateway throughput", tt.container)
		}
	}

	// Gateway and Portal must retain their own expressions.
	if !strings.Contains(s, "[parameters('cosmosDB').gatewayProvisionedThroughput]") {
		t.Fatal("gateway throughput expression missing")
	}
	if !strings.Contains(s, "[parameters('cosmosDB').portalProvisionedThroughput]") {
		t.Fatal("portal throughput expression missing")
	}
}
