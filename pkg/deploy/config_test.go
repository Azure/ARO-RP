package deploy

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Azure/ARO-RP/pkg/deploy/assets"
	"github.com/Azure/ARO-RP/pkg/deploy/generator"
	"github.com/Azure/ARO-RP/pkg/util/arm"
)

func TestConfigurationFieldParity(t *testing.T) {
	// create a map whose keys are all the fields of Configuration
	m := map[string]struct{}{}

	typ := reflect.TypeFor[Configuration]()
	for field := range typ.Fields() {
		m[strings.SplitN(field.Tag.Get("json"), ",", 2)[0]] = struct{}{}
	}

	for _, paramsFile := range []string{
		generator.FileRPProductionParameters,
		generator.FileRPProductionPredeployParameters,
	} {
		asset, err := assets.EmbeddedFiles.ReadFile(paramsFile)
		if err != nil {
			t.Fatal(err)
		}

		var params *arm.Parameters
		err = json.Unmarshal(asset, &params)
		if err != nil {
			t.Fatal(err)
		}

		// check each parameter exists as a field in Configuration
		for name := range params.Parameters {
			switch name {
			case "deployNSGs", "gatewayResourceGroupName", "gatewayServicePrincipalId",
				"rpImage", "rpServicePrincipalId", "vmssCleanupEnabled", "vmssName", "ipRules", "globalDevopsServicePrincipalId":
			default:
				if _, found := m[name]; !found {
					t.Errorf("field %s not found in config.Configuration but exists in templates", name)
				}
			}
		}
	}
}

func TestMergeConfig(t *testing.T) {
	databaseAccountName := new("databaseAccountName")
	fpServerCertCommonName := new("fpServerCertCommonName")
	fpServerSecondaryCommonName := new("fpServerSecondaryCommonName")
	kvPrefix := new("keyvaultPrefix")

	for _, tt := range []struct {
		name      string
		primary   Configuration
		secondary Configuration
		want      Configuration
	}{
		{
			name: "noop",
		},
		{
			name: "overrides",
			primary: Configuration{
				DatabaseAccountName:    databaseAccountName,
				FPServerCertCommonName: fpServerCertCommonName,
			},
			secondary: Configuration{
				FPServerCertCommonName: fpServerSecondaryCommonName,
				KeyvaultPrefix:         kvPrefix,
			},
			want: Configuration{
				DatabaseAccountName:    databaseAccountName,
				FPServerCertCommonName: fpServerCertCommonName,
				KeyvaultPrefix:         kvPrefix,
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := mergeConfig(&tt.primary, &tt.secondary)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(&tt.want, got) {
				t.Fatalf("%#v", got)
			}
		})
	}
}

func validTestConfiguration() *Configuration {
	// Fill every required field with a dummy value so validate() passes.
	cfg := &Configuration{}
	v := reflect.ValueOf(cfg).Elem()
	typ := v.Type()
	for i := 0; i < v.NumField(); i++ {
		field := typ.Field(i)
		if field.Tag.Get("value") != "required" {
			continue
		}
		fv := v.Field(i)
		switch fv.Kind() {
		case reflect.Pointer:
			if fv.Type().Elem().Kind() == reflect.String {
				s := "test-" + field.Name
				fv.Set(reflect.ValueOf(&s))
			} else if fv.Type().Elem().Kind() == reflect.Int {
				n := 1
				fv.Set(reflect.ValueOf(&n))
			}
		case reflect.Slice:
			if fv.Type().Elem().Kind() == reflect.String {
				fv.Set(reflect.ValueOf([]string{"test"}))
			}
		}
	}
	return cfg
}

func TestCosmosDBThroughputValidation(t *testing.T) {
	for _, tt := range []struct {
		name    string
		cosmos  *CosmosDBConfiguration
		wantErr bool
		wantSub string
	}{
		{
			name:    "nil cosmosDB is valid - uses ARM defaults",
			cosmos:  nil,
			wantErr: false,
		},
		{
			name: "all five valid",
			cosmos: &CosmosDBConfiguration{
				StandardProvisionedThroughput:      1000,
				PortalProvisionedThroughput:        400,
				GatewayProvisionedThroughput:       400,
				MimoManifestsProvisionedThroughput: 1000,
				MimoSchedulesProvisionedThroughput: 1000,
			},
			wantErr: false,
		},
		{
			name: "all five at minimum",
			cosmos: &CosmosDBConfiguration{
				StandardProvisionedThroughput:      400,
				PortalProvisionedThroughput:        400,
				GatewayProvisionedThroughput:       400,
				MimoManifestsProvisionedThroughput: 400,
				MimoSchedulesProvisionedThroughput: 400,
			},
			wantErr: false,
		},
		{
			name: "zero value fails",
			cosmos: &CosmosDBConfiguration{
				StandardProvisionedThroughput:      1000,
				PortalProvisionedThroughput:        400,
				GatewayProvisionedThroughput:       400,
				MimoManifestsProvisionedThroughput: 0,
				MimoSchedulesProvisionedThroughput: 1000,
			},
			wantErr: true,
			wantSub: "MimoManifestsProvisionedThroughput",
		},
		{
			name: "below minimum fails",
			cosmos: &CosmosDBConfiguration{
				StandardProvisionedThroughput:      1000,
				PortalProvisionedThroughput:        400,
				GatewayProvisionedThroughput:       400,
				MimoManifestsProvisionedThroughput: 1000,
				MimoSchedulesProvisionedThroughput: 399,
			},
			wantErr: true,
			wantSub: "MimoSchedulesProvisionedThroughput",
		},
		{
			name: "all zero fails with multiple errors",
			cosmos: &CosmosDBConfiguration{
				StandardProvisionedThroughput:      0,
				PortalProvisionedThroughput:        0,
				GatewayProvisionedThroughput:       0,
				MimoManifestsProvisionedThroughput: 0,
				MimoSchedulesProvisionedThroughput: 0,
			},
			wantErr: true,
			wantSub: "StandardProvisionedThroughput",
		},
		{
			name: "single missing gateway field fails",
			cosmos: &CosmosDBConfiguration{
				StandardProvisionedThroughput:      1000,
				PortalProvisionedThroughput:        400,
				GatewayProvisionedThroughput:       0,
				MimoManifestsProvisionedThroughput: 1000,
				MimoSchedulesProvisionedThroughput: 1000,
			},
			wantErr: true,
			wantSub: "GatewayProvisionedThroughput",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validTestConfiguration()
			cfg.CosmosDB = tt.cosmos
			rpCfg := &RPConfig{Configuration: cfg}
			err := rpCfg.validate()
			if tt.wantErr && err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantSub)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
			if tt.wantErr && !strings.Contains(err.Error(), tt.wantSub) {
				t.Fatalf("expected error to contain %q, got %v", tt.wantSub, err)
			}
		})
	}
}

func TestConfigNilable(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("Configuration can contain only nilable types. %v", r)
		}
	}()

	cfg := Configuration{}
	val := reflect.ValueOf(cfg)

	for _, field := range val.Fields() {
		field.IsNil()
	}
}
