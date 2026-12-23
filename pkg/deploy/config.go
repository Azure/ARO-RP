package deploy

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"os"
	"reflect"
	"strings"

	"golang.org/x/crypto/ssh"

	"sigs.k8s.io/yaml"
)

// NOTICE: when modifying the config definition here, don't forget to update
// DevConfig().

// Config represents configuration object for deployer tooling
type Config struct {
	RPs           []RPConfig     `json:"rps,omitempty"`
	Configuration *Configuration `json:"configuration,omitempty"`
}

// RPConfig represents individual RP configuration
type RPConfig struct {
	Location                 string         `json:"location,omitempty"`
	SubscriptionID           string         `json:"subscriptionId,omitempty"`
	GatewayResourceGroupName string         `json:"gatewayResourceGroupName,omitempty"`
	RPResourceGroupName      string         `json:"rpResourceGroupName,omitempty"`
	Configuration            *Configuration `json:"configuration,omitempty"`
}

// Configuration represents configuration structure
type Configuration struct {
	ACRLocationOverride               *string                `json:"acrLocationOverride,omitempty"`
	ACRResourceID                     *string                `json:"acrResourceId,omitempty" value:"required"`
	AzureCloudName                    *string                `json:"azureCloudName,omitempty" value:"required"`
	AzureSecPackQualysUrl             *string                `json:"azureSecPackQualysUrl,omitempty"`
	AzureSecPackVSATenantId           *string                `json:"azureSecPackVSATenantId,omitempty"`
	RPVersionStorageAccountName       *string                `json:"rpVersionStorageAccountName,omitempty" value:"required"`
	ACRReplicaDisabled                *bool                  `json:"acrReplicaDisabled,omitempty"`
	AdminAPICABundle                  *string                `json:"adminApiCaBundle,omitempty"`
	AdminAPIClientCertCommonName      *string                `json:"adminApiClientCertCommonName,omitempty" value:"required"`
	ARMAPICABundle                    *string                `json:"armApiCaBundle,omitempty"`
	ARMAPIClientCertCommonName        *string                `json:"armApiClientCertCommonName,omitempty"`
	ARMClientID                       *string                `json:"armClientId,omitempty"`
	ClusterMDMAccount                 *string                `json:"clusterMdmAccount,omitempty" value:"required"`
	ClusterMDSDAccount                *string                `json:"clusterMdsdAccount,omitempty" value:"required"`
	ClusterMDSDConfigVersion          *string                `json:"clusterMdsdConfigVersion,omitempty" value:"required"`
	ClusterMDSDNamespace              *string                `json:"clusterMdsdNamespace,omitempty" value:"required"`
	ClusterParentDomainName           *string                `json:"clusterParentDomainName,omitempty" value:"required"`
	OtelClusterMDSDConfigVersion      *string                `json:"otelClusterMdsdConfigVersion,omitempty" value:"required"`
	DatabaseAccountName               *string                `json:"databaseAccountName,omitempty" value:"required"`
	CosmosDB                          *CosmosDBConfiguration `json:"cosmosDB,omitempty"`
	DisableCosmosDBFirewall           *bool                  `json:"disableCosmosDBFirewall,omitempty"`
	ExtraCosmosDBIPs                  []string               `json:"extraCosmosDBIPs,omitempty"`
	FluentbitImage                    *string                `json:"fluentbitImage,omitempty" value:"required"`
	GatewayOtelCollectorImage         *string                `json:"gatewayOtelCollectorImage,omitempty" value:"required"`
	GatewayOtelKustoIngestionEndpoint *string                `json:"gatewayOtelKustoIngestionEndpoint,omitempty"`
	FPClientID                        *string                `json:"fpClientId,omitempty" value:"required"`
	FPTenantID                        *string                `json:"fpTenantId,omitempty" value:"required"`
	FPServerCertCommonName            *string                `json:"fpServerCertCommonName,omitempty"`
	FPServicePrincipalID              *string                `json:"fpServicePrincipalId,omitempty" value:"required"`
	GatewayDomains                    []string               `json:"gatewayDomains,omitempty"`
	GatewayFeatures                   []string               `json:"gatewayFeatures,omitempty"`
	GatewayMDSDConfigVersion          *string                `json:"gatewayMdsdConfigVersion,omitempty" value:"required"`
	GatewayVMSize                     *string                `json:"gatewayVmSize,omitempty"`
	GatewayVMSSCapacity               *int                   `json:"gatewayVmssCapacity,omitempty"`
	GlobalResourceGroupName           *string                `json:"globalResourceGroupName,omitempty" value:"required"`
	GlobalResourceGroupLocation       *string                `json:"globalResourceGroupLocation,omitempty" value:"required"`
	GlobalSubscriptionID              *string                `json:"globalSubscriptionId,omitempty" value:"required"`
	GlobalDevopsManagedIdentity       *string                `json:"globalDevopsManagedIdentity,omitempty"`
	KeyvaultDNSSuffix                 *string                `json:"keyvaultDNSSuffix,omitempty" value:"required"`
	KeyvaultPrefix                    *string                `json:"keyvaultPrefix,omitempty" value:"required"`
	MDMFrontendURL                    *string                `json:"mdmFrontendUrl,omitempty" value:"required"`
	MDSDEnvironment                   *string                `json:"mdsdEnvironment,omitempty" value:"required"`
	MiseValidAudiences                []string               `json:"miseValidAudiences,omitempty"`
	MiseValidAppIDs                   []string               `json:"miseValidAppIDs,omitempty"`
	NonZonalRegions                   []string               `json:"nonZonalRegions,omitempty"`
	PortalAccessGroupIDs              []string               `json:"portalAccessGroupIds,omitempty" value:"required"`
	PortalClientID                    *string                `json:"portalClientId,omitempty" value:"required"`
	PortalElevatedGroupIDs            []string               `json:"portalElevatedGroupIds,omitempty" value:"required"`
	RPFeatures                        []string               `json:"rpFeatures,omitempty"`
	RPImagePrefix                     *string                `json:"rpImagePrefix,omitempty" value:"required"`
	RPMDMAccount                      *string                `json:"rpMdmAccount,omitempty" value:"required"`
	RPMDSDAccount                     *string                `json:"rpMdsdAccount,omitempty" value:"required"`
	RPMDSDConfigVersion               *string                `json:"rpMdsdConfigVersion,omitempty" value:"required"`
	RPMDSDNamespace                   *string                `json:"rpMdsdNamespace,omitempty" value:"required"`
	RPNSGPortalSourceAddressPrefixes  []string               `json:"rpNsgPortalSourceAddressPrefixes,omitempty"`
	RPParentDomainName                *string                `json:"rpParentDomainName,omitempty" value:"required"`
	RPVMSSCapacity                    *int                   `json:"rpVmssCapacity,omitempty"`
	SSHPublicKey                      *string                `json:"sshPublicKey,omitempty"`
	SubscriptionResourceGroupName     *string                `json:"subscriptionResourceGroupName,omitempty" value:"required"`
	SubscriptionResourceGroupLocation *string                `json:"subscriptionResourceGroupLocation,omitempty" value:"required"`
	VMSize                            *string                `json:"vmSize,omitempty" value:"required"`
	VMSSCleanupEnabled                *bool                  `json:"vmssCleanupEnabled,omitempty"`
	OIDCStorageAccountName            *string                `json:"oidcStorageAccountName,omitempty" value:"required"`
	OtelAuditQueueSize                *string                `json:"otelAuditQueueSize,omitempty" value:"required"`
	MsiRpEndpoint                     *string                `json:"msiRpEndpoint,omitempty" value:"required"`
	TokenContributorRoleID            *string                `json:"tokenContributorRoleID,omitempty" value:"required"`
	TokenContributorRoleName          *string                `json:"tokenContributorRoleName,omitempty" value:"required"`
	Environment                       *string                `json:"environment,omitempty" value:"required"`

	// Log levels for ARO services running on the VMSSes
	RPLogLevel            *string `json:"rpLogLevel,omitempty"`
	GatewayLogLevel       *string `json:"gatewayLogLevel,omitempty"`
	PortalLogLevel        *string `json:"portalLogLevel,omitempty"`
	MonitorLogLevel       *string `json:"monitorLogLevel,omitempty"`
	MimoActuatorLogLevel  *string `json:"mimoActuatorLogLevel,omitempty"`
	MimoSchedulerLogLevel *string `json:"mimoSchedulerLogLevel,omitempty"`

	// TODO: Replace with Live Service Configuration in KeyVault
	InstallViaHive           *string `json:"clustersInstallViaHive,omitempty"`
	DefaultInstallerPullspec *string `json:"clusterDefaultInstallerPullspec,omitempty"`
	AdoptByHive              *string `json:"clustersAdoptByHive,omitempty"`
}

// minimumCosmosDBThroughput is the minimum provisioned RU/s Cosmos DB accepts.
// Validated in (*RPConfig).validate() when Configuration.CosmosDB is non-nil.
const minimumCosmosDBThroughput = 400

// CosmosDBConfiguration holds dedicated provisioned throughput values for Cosmos DB.
// If provided, all fields must be >= minimumCosmosDBThroughput; see (*RPConfig).validate().
type CosmosDBConfiguration struct {
	StandardProvisionedThroughput      int `json:"standardProvisionedThroughput,omitempty"`
	PortalProvisionedThroughput        int `json:"portalProvisionedThroughput,omitempty"`
	GatewayProvisionedThroughput       int `json:"gatewayProvisionedThroughput,omitempty"`
	MimoManifestsProvisionedThroughput int `json:"mimoManifestsProvisionedThroughput,omitempty"`
	MimoSchedulesProvisionedThroughput int `json:"mimoSchedulesProvisionedThroughput,omitempty"`
}

// GetConfig return RP configuration from the file
func GetConfig(path, location string) (*RPConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var config *Config
	err = yaml.Unmarshal(data, &config)
	if err != nil {
		return nil, err
	}

	return ResolveConfig(config, location)
}

// ResolveConfig return RP configuration from the env config
func ResolveConfig(config *Config, location string) (*RPConfig, error) {
	for _, c := range config.RPs {
		if c.Location == location {
			configuration, err := mergeConfig(c.Configuration, config.Configuration)
			if err != nil {
				return nil, err
			}

			c.Configuration = configuration
			return &c, nil
		}
	}

	return nil, fmt.Errorf("location %s not found in config", location)
}

// mergeConfig merges two Configuration structs, replacing each zero field in
// primary with the contents of the corresponding field in secondary
func mergeConfig(primary, secondary *Configuration) (*Configuration, error) {
	sValues := reflect.ValueOf(secondary).Elem()
	pValues := reflect.ValueOf(primary).Elem()

	for i := 0; i < pValues.NumField(); i++ {
		if pValues.Field(i).IsZero() {
			pValues.Field(i).Set(sValues.Field(i))
		}
	}

	return primary, nil
}

// CheckRequiredFields validates configuration whether it provides required fields.
// Config is invalid if required fields are not provided.
func (conf *RPConfig) validate() error {
	configuration := conf.Configuration
	v := reflect.ValueOf(*configuration)
	missingFields := []string{}

	if conf.Configuration.SSHPublicKey == nil {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return err
		}
		publicRsaKey, err := ssh.NewPublicKey(&key.PublicKey)
		if err != nil {
			return err
		}
		publicKeyBytes := ssh.MarshalAuthorizedKey(publicRsaKey)
		conf.Configuration.SSHPublicKey = new(string(publicKeyBytes))
	}

	for i := 0; i < v.NumField(); i++ {
		required := v.Type().Field(i).Tag.Get("value") == "required"

		if required && v.Field(i).IsZero() {
			missingFields = append(missingFields, v.Type().Field(i).Name)
		}
	}

	cosmosErrors := []string{}
	if conf.Configuration.CosmosDB != nil {
		cv := reflect.ValueOf(*conf.Configuration.CosmosDB)
		ct := reflect.TypeOf(*conf.Configuration.CosmosDB)
		for i := 0; i < cv.NumField(); i++ {
			val := int(cv.Field(i).Int())
			if val < minimumCosmosDBThroughput {
				jsonName := ct.Field(i).Tag.Get("json")
				if idx := strings.Index(jsonName, ","); idx != -1 {
					jsonName = jsonName[:idx]
				}
				fieldName := ct.Field(i).Name
				cosmosErrors = append(cosmosErrors, fmt.Sprintf("%s (%s) must be at least %d, got %d", fieldName, jsonName, minimumCosmosDBThroughput, val))
			}
		}
	}

	if len(missingFields) > 0 && len(cosmosErrors) > 0 {
		return fmt.Errorf("configuration has missing fields: %s; cosmosDB configuration has invalid throughput fields: %s", strings.Join(missingFields, ","), strings.Join(cosmosErrors, "; "))
	}
	if len(missingFields) > 0 {
		return fmt.Errorf("configuration has missing fields: %s", strings.Join(missingFields, ","))
	}
	if len(cosmosErrors) > 0 {
		return fmt.Errorf("cosmosDB configuration has invalid throughput fields: %s", strings.Join(cosmosErrors, "; "))
	}

	return nil
}
