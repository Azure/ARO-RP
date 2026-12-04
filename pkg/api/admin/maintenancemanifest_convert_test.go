package admin

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"encoding/json"
	"testing"

	"github.com/Azure/ARO-RP/pkg/api"
)

func TestToExternalOmitsZeroEpochTimeFields(t *testing.T) {
	conv := maintenanceManifestConverter{}

	doc := &api.MaintenanceManifestDocument{
		ID:                "test-id",
		ClusterResourceID: "/subscriptions/00000000-0000-0000-0000-000000000000/resourcegroups/rg/providers/microsoft.redhatopenshift/openshiftclusters/cluster",
		MaintenanceManifest: api.MaintenanceManifest{
			State:             api.MaintenanceManifestStatePending,
			MaintenanceTaskID: "b41749fc-af26-4ab7-b5a1-e03f3ee4cba6",
			RunAfter:          1730419200,
			RunBefore:         0,
		},
	}

	ext := conv.ToExternal(doc, false).(*MaintenanceManifest)

	if ext.RunAfterTime != "2024-11-01T00:00:00Z" {
		t.Errorf("RunAfterTime: expected %q, got %q", "2024-11-01T00:00:00Z", ext.RunAfterTime)
	}
	if ext.RunBeforeTime != "" {
		t.Errorf("RunBeforeTime: expected empty string for zero epoch, got %q", ext.RunBeforeTime)
	}

	b, err := json.Marshal(ext)
	if err != nil {
		t.Fatal(err)
	}

	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}

	if _, ok := raw["runBefore"]; ok {
		t.Error("runBefore should be omitted from JSON when zero")
	}
	if _, ok := raw["runBeforeTime"]; ok {
		t.Error("runBeforeTime should be omitted from JSON when zero epoch")
	}
	if _, ok := raw["runAfterTime"]; !ok {
		t.Error("runAfterTime should be present in JSON when non-zero")
	}
}
