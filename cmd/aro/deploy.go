package main

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/sirupsen/logrus"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	pkgdeploy "github.com/Azure/ARO-RP/pkg/deploy"
	"github.com/Azure/ARO-RP/pkg/env"
	"github.com/Azure/ARO-RP/pkg/util/cmp"
	"github.com/Azure/ARO-RP/pkg/util/version"
)

var deploySteps = []string{"predeploy", "deployrp", "upgraderp", "deploygateway", "upgradegateway", "saveversion"}

func selectDeploySteps(name string) ([]string, error) {
	if name == "" {
		return slices.Clone(deploySteps), nil
	}

	step := strings.ToLower(name)
	if !slices.Contains(deploySteps, step) {
		return nil, fmt.Errorf("invalid deploy step %q, must be one of: %s", name, strings.Join(deploySteps, ", "))
	}
	return []string{step}, nil
}

func deployStep(ctx context.Context, d pkgdeploy.Deployer, step string) error {
	switch step {
	case "predeploy":
		if err := d.PreDeploy(ctx, 30); err != nil {
			return fmt.Errorf("pre-deploy failed: %w", err)
		}
	case "deployrp":
		if err := d.DeployRP(ctx); err != nil {
			return fmt.Errorf("deploy RP failed: %w", err)
		}
	case "upgraderp":
		if err := d.UpgradeRP(ctx); err != nil {
			return fmt.Errorf("upgrade RP failed: %w", err)
		}
	case "deploygateway":
		if err := d.DeployGateway(ctx); err != nil {
			return fmt.Errorf("deploy gateway failed: %w", err)
		}
	case "upgradegateway":
		if err := d.UpgradeGateway(ctx); err != nil {
			return fmt.Errorf("upgrade gateway failed: %w", err)
		}
	case "saveversion":
		if err := d.SaveVersion(ctx); err != nil {
			return fmt.Errorf("save version failed: %w", err)
		}
	default:
		return fmt.Errorf("unknown deploy step %q", step)
	}
	return nil
}

// runDeploySteps runs steps in order and stops at the first error.
func runDeploySteps(ctx context.Context, d pkgdeploy.Deployer, steps []string) error {
	for _, step := range steps {
		if err := deployStep(ctx, d, step); err != nil {
			return err
		}
	}
	return nil
}

func deploy(ctx context.Context, _log *logrus.Entry) error {
	steps, err := selectDeploySteps(flag.Arg(3))
	if err != nil {
		usage()
		return err
	}

	// TODO(mjudeikis): Remove this hack in public once we moved to EV2
	// We are not able to use MSI in public cloud CI as we would need
	// to have dedicated node pool with MSI where we can controll which jobs are running
	// on them. Deploy code needs to have privileged access into production, and those should
	// not be exposed to arbitrary CI nodes.
	// This should go away once we move to EV2 in public cloud,
	// env.NewCoreForCI is used in CI context to mock MSI, where env.NewCore uses
	// MSI in production to populate env.Environment, Subscription, Location, etc
	var _env env.Core
	var tokenCredential azcore.TokenCredential
	if os.Getenv("AZURE_EV2") != "" { // running in EV2 - use MSI
		var err error
		_env, err = env.NewCore(ctx, _log, env.SERVICE_DEPLOY)
		if err != nil {
			return err
		}
		options := _env.Environment().ManagedIdentityCredentialOptions()
		tokenCredential, err = azidentity.NewManagedIdentityCredential(options)
		if err != nil {
			return err
		}
	} else { // running in CI node/Public - Use SP from Env
		err := env.ValidateVars(
			"AZURE_CLIENT_ID",
			"AZURE_CLIENT_SECRET",
			"AZURE_SUBSCRIPTION_ID",
			"AZURE_TENANT_ID")
		if err != nil {
			return err
		}

		_env, err = env.NewCoreForCI(ctx, _log, env.SERVICE_DEPLOY)
		if err != nil {
			return err
		}
		options := _env.Environment().EnvironmentCredentialOptions()
		tokenCredential, err = azidentity.NewEnvironmentCredential(options)
		if err != nil {
			return err
		}
	}
	env := _env

	deployVersion, location := version.GitCommit, flag.Arg(2)

	log := _env.Logger()

	log.Printf("deploying version %s to location %s", deployVersion, location)

	if deployVersion == "unknown" ||
		(!env.IsLocalDevelopmentMode() && strings.Contains(deployVersion, "dirty")) {
		return fmt.Errorf("invalid deploy version %q", deployVersion)
	}

	if strings.ToLower(location) != location {
		return fmt.Errorf("location %s must be lower case", location)
	}

	var config *pkgdeploy.RPConfig
	classicConfig, err := pkgdeploy.GetConfig(flag.Arg(1), location)
	if err != nil {
		return err
	}
	config = classicConfig

	if raConfigFile := os.Getenv("RA_CONFIG_FILE"); raConfigFile != "" {
		raConfig, err := pkgdeploy.GetConfig(raConfigFile, location)
		if err != nil {
			if os.Getenv("RA_CONFIG_STRICT") == "true" {
				return fmt.Errorf("error reading RA config file %s: %w", raConfigFile, err)
			}
		} else {
			if diff := cmp.Diff(classicConfig, raConfig); diff != "" {
				if os.Getenv("RA_CONFIG_STRICT") == "true" {
					return fmt.Errorf("RA config file %s differs from deploy config: %s", raConfigFile, diff)
				} else {
					log.Printf("RA config file %s differs from deploy config: %s", raConfigFile, diff)
				}
			} else {
				if os.Getenv("PREFER_RA_CONFIG") == "true" {
					config = raConfig
				}
			}
		}
	}

	deployer, err := pkgdeploy.New(ctx, env, config, deployVersion, tokenCredential)
	if err != nil {
		return fmt.Errorf("failed to create deployer: %w", err)
	}

	return runDeploySteps(ctx, deployer, steps)
}
