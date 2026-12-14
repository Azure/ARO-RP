package version

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"github.com/Azure/ARO-RP/pkg/api"
)

const InstallArchitectureVersion = api.ArchitectureVersionV2

const (
	DevClusterGenevaLoggingAccount       = "AROClusterLogs"
	DevClusterGenevaLoggingConfigVersion = "2.4"
	DevClusterGenevaLoggingNamespace     = "AROClusterLogs"
	DevClusterGenevaMetricsAccount       = "AzureRedHatOpenShiftCluster"
	DevGenevaLoggingEnvironment          = "Test"
	DevRPGenevaLoggingAccount            = "ARORPLogs"
	DevRPGenevaLoggingConfigVersion      = "4.3"
	DevRPGenevaLoggingNamespace          = "ARORPLogs"
	DevRPGenevaMetricsAccount            = "AzureRedHatOpenShiftRP"

	DevGatewayGenevaLoggingConfigVersion = "4.3"

	MUOImageTag = "v0.1.1445-g512fbce"
)

// OCP versions - declared as major, minor, z
var (
	OCPv4190 = NewVersion(4, 19, 0)
	OCPv440  = NewVersion(4, 4, 0)
)

var GitCommit = "unknown"

type Stream struct {
	Version  Version `json:"version"`
	PullSpec string  `json:"-"`
}

// Install stream data for production and INT has moved to RP-Config.
// This default is left here ONLY for use by local development mode,
// until we can come up with a better solution.
var DefaultInstallStream = Stream{
	Version:  NewVersion(4, 21, 45),
	PullSpec: "quay.io/openshift-release-dev/ocp-release@sha256:b22ce11f13d440f5fa9784ab20ee56e3122c9f1f7cf01e6b2281523543c25302",
}

// DefaultInstallerPullSpec contains the location of the installer image for local dev
var DefaultInstallerPullSpec = "arointsvc.azurecr.io/aro-installer:release-4.21@sha256:c35eedecdd94c89cb7a2058867fec7b7c17921402f6eaf3fccd0d8e11dd37af5"

// FluentbitImage contains the location of the Fluentbit container image
func FluentbitImage(acrDomain string) string {
	// https://github.com/microsoft/azurelinux/releases
	return acrDomain + "/fluentbit:5.0.0-cm3.0.20260519@sha256:70f23886afaedfef5fd9b3488fd82ef43b6cb7534d19d544cb6f0eecfd25659a"
}

// MdmImage contains the location of the MDM container image
// https://eng.ms/docs/products/geneva/collect/references/linuxcontainers
func MdmImage(acrDomain string) string {
	return acrDomain + "/geneva/distroless/mdm:2.202610022014.0-20261005-1@sha256:cad8c6b5faf6c11f7b2c3096e1bc229e28cb6b1b0b2dbc5945302f806b1ce3f9"
}

// MdsdImage contains the location of the MDSD container image
// https://eng.ms/docs/products/geneva/collect/references/linuxcontainers
func MdsdImage(acrDomain string) string {
	return acrDomain + "/geneva/distroless/mdsd:1.40.3-20260409-1@sha256:1fb51857a0a34e7e7445a91c0a1082d97df235349a66a166a58c86029c80ea89"
}

// MUOImage contains the location of the Managed Upgrade Operator container image
func MUOImage(acrDomain string) string {
	return acrDomain + "/app-sre/managed-upgrade-operator:" + MUOImageTag
}

// GateKeeperImage contains the location of the GateKeeper container image
func GateKeeperImage(acrDomain string) string {
	return acrDomain + "/gatekeeper:v3.19.2"
}

// MiseImage contains the location of the Mise container image
func MiseImage(acrDomain string) string {
	return acrDomain + "/msftonly/mise:1.46.1-azurelinux3.0-distroless"
}

// OTelImage contains the location of the OpenTelemetry container image for MISE.
func OTelImage(acrDomain string) string {
	return acrDomain + "/oss/otel/opentelemetry-collector-contrib@sha256:2597e3942ecda57062eed0171d2faf125ef6373772660cab5a175e185b10ba92"
}

// TelemetryExporterImage contains the location of the telemetry exporter container image
func TelemetryExporterImage(acrDomain string) string {
	return acrDomain + "/telemetryexporter:v20261001.00@sha256:2e05e7c9481e8bb8988887ed9f4a9c6793fd9fbaac6016240b23fcef72dc50e4"
}

// HolmesImage contains the location of the HolmesGPT investigation container image
func HolmesImage(acrDomain string) string {
	return acrDomain + "/holmesgpt:latest"
}
