package main

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/sirupsen/logrus"

	kmetrics "k8s.io/client-go/tools/metrics"

	"github.com/Azure/go-autorest/tracing"

	"github.com/Azure/ARO-RP/pkg/api"
	_ "github.com/Azure/ARO-RP/pkg/api/admin"
	_ "github.com/Azure/ARO-RP/pkg/api/v20191231preview"
	_ "github.com/Azure/ARO-RP/pkg/api/v20200430"
	_ "github.com/Azure/ARO-RP/pkg/api/v20210901preview"
	_ "github.com/Azure/ARO-RP/pkg/api/v20220401"
	_ "github.com/Azure/ARO-RP/pkg/api/v20220904"
	_ "github.com/Azure/ARO-RP/pkg/api/v20230401"
	_ "github.com/Azure/ARO-RP/pkg/api/v20230701preview"
	_ "github.com/Azure/ARO-RP/pkg/api/v20230904"
	_ "github.com/Azure/ARO-RP/pkg/api/v20231122"
	_ "github.com/Azure/ARO-RP/pkg/api/v20240812preview"
	_ "github.com/Azure/ARO-RP/pkg/api/v20250725"
	"github.com/Azure/ARO-RP/pkg/backend"
	"github.com/Azure/ARO-RP/pkg/database"
	"github.com/Azure/ARO-RP/pkg/env"
	"github.com/Azure/ARO-RP/pkg/frontend"
	"github.com/Azure/ARO-RP/pkg/frontend/adminactions"
	"github.com/Azure/ARO-RP/pkg/hive"
	"github.com/Azure/ARO-RP/pkg/metrics/statsd"
	"github.com/Azure/ARO-RP/pkg/metrics/statsd/azure"
	"github.com/Azure/ARO-RP/pkg/metrics/statsd/golang"
	"github.com/Azure/ARO-RP/pkg/metrics/statsd/k8s"
	"github.com/Azure/ARO-RP/pkg/util/clusterdata"
	"github.com/Azure/ARO-RP/pkg/util/elevatedgroups"
	"github.com/Azure/ARO-RP/pkg/util/encryption"
	"github.com/Azure/ARO-RP/pkg/util/log/audit"
)

func rp(ctx context.Context, _log, auditLog *logrus.Entry) error {
	stop := make(chan struct{})

	_env, err := env.NewEnv(ctx, _log, env.SERVICE_RP)
	if err != nil {
		return err
	}

	var keys []string
	if _env.IsLocalDevelopmentMode() {
		keys = []string{
			"PULL_SECRET",
			env.OIDCStorageAccountName,
		}
	} else {
		keys = []string{
			"ACR_RESOURCE_ID",
			"ADMIN_API_CLIENT_CERT_COMMON_NAME",
			"AZURE_PORTAL_ELEVATED_GROUP_IDS",
			"CLUSTER_MDM_ACCOUNT",
			"CLUSTER_MDM_NAMESPACE",
			"MDM_ACCOUNT",
			"MDM_NAMESPACE",
			"MSI_RP_ENDPOINT",
			env.OIDCStorageAccountName,
		}

		if _, found := os.LookupEnv("PULL_SECRET"); found {
			return fmt.Errorf(`environment variable "PULL_SECRET" set`)
		}
	}

	if !_env.FeatureIsSet(env.FeatureRequireOIDCStorageWebEndpoint) {
		if err := env.ValidateVars(env.OIDCAFDEndpoint); err != nil {
			return err
		}
	}

	if err = env.ValidateVars(keys...); err != nil {
		return err
	}

	// Elevated (JIT) AAD group IDs enforced in-process by the admin
	// "newelevated" endpoints (ARO-30923). Same variable the portal binary
	// consumes; unset (local development) leaves those endpoints gated only
	// upstream by the ACIS manifest.
	elevatedGroupIDs, err := elevatedgroups.ParseGroupIDs(os.Getenv("AZURE_PORTAL_ELEVATED_GROUP_IDS"))
	if err != nil {
		return err
	}
	var frontendOpts []frontend.FrontendOption
	if len(elevatedGroupIDs) > 0 {
		frontendOpts = append(frontendOpts, frontend.WithElevatedGroupCheck(elevatedGroupIDs))
	}

	err = _env.InitializeAuthorizers()
	if err != nil {
		return err
	}

	metrics := statsd.New(ctx, _env, os.Getenv("MDM_ACCOUNT"), os.Getenv("MDM_NAMESPACE"), os.Getenv("MDM_STATSD_SOCKET"))
	go metrics.Run(stop)

	g, err := golang.NewMetrics(_env.LoggerForComponent("metrics"), metrics)
	if err != nil {
		return err
	}

	go g.Run()

	tracing.Register(azure.New(metrics))
	kmetrics.Register(kmetrics.RegisterOpts{
		RequestResult:  k8s.NewResult(metrics),
		RequestLatency: k8s.NewLatency(metrics),
	})

	clusterm := statsd.NewMetricsForCluster(ctx, _env, os.Getenv("CLUSTER_MDM_ACCOUNT"), os.Getenv("CLUSTER_MDM_NAMESPACE"), os.Getenv("MDM_STATSD_SOCKET"))
	go clusterm.Run(stop)

	aead, err := encryption.NewAEADWithCore(ctx, _env, env.EncryptionSecretV2Name, env.EncryptionSecretName)
	if err != nil {
		return err
	}

	dbc, err := database.NewDatabaseClientFromEnv(ctx, _env, metrics, aead)
	if err != nil {
		return err
	}

	dbName, err := env.DBName(_env)
	if err != nil {
		return err
	}

	dbAsyncOperations, err := database.NewAsyncOperations(ctx, _env.IsLocalDevelopmentMode(), dbc, dbName)
	if err != nil {
		return err
	}

	dbBilling, err := database.NewBilling(ctx, dbc, dbName)
	if err != nil {
		return err
	}

	dbGateway, err := database.NewGateway(ctx, dbc, dbName)
	if err != nil {
		return err
	}

	dbOpenShiftClusters, err := database.NewOpenShiftClusters(ctx, dbc, dbName)
	if err != nil {
		return err
	}

	// Shared with the portal binary: admin kubeconfig endpoints write here,
	// portal's /kubeconfig/proxy/* reads.
	dbPortal, err := database.NewPortal(ctx, dbc, dbName)
	if err != nil {
		return err
	}

	dbSubscriptions, err := database.NewSubscriptions(ctx, dbc, dbName)
	if err != nil {
		return err
	}

	dbOpenShiftVersions, err := database.NewOpenShiftVersions(ctx, dbc, dbName)
	if err != nil {
		return err
	}

	dbMaintenanceManifests, err := database.NewMaintenanceManifests(ctx, dbc, dbName)
	if err != nil {
		return err
	}

	dbMaintenanceSchedules, err := database.NewMaintenanceSchedules(ctx, dbc, dbName)
	if err != nil {
		return err
	}

	// Note: When handling DB operations don't delete records but set TTL on them otherwise if we're leveraging change feeds, it will break.
	dbPlatformWorkloadIdentityRoleSets, err := database.NewPlatformWorkloadIdentityRoleSets(ctx, dbc, dbName)
	if err != nil {
		return err
	}

	go database.EmitOpenShiftClustersMetrics(ctx, _env.LoggerForComponent("metrics"), dbOpenShiftClusters, metrics)

	feAead, err := encryption.NewMulti(ctx, _env.ServiceKeyvault(), env.FrontendEncryptionSecretV2Name, env.FrontendEncryptionSecretName)
	if err != nil {
		return err
	}
	hiveClusterManager, err := hive.NewFromEnvCLusterManager(ctx, _env.LoggerForComponent("hiveclustermanager"), _env)
	if err != nil {
		return err
	}

	hiveSyncSetManager, err := hive.NewFromEnvSyncSetManager(ctx, _env.LoggerForComponent("hivesyncsetmanager"), _env)
	if err != nil {
		return err
	}

	dbg := database.NewDBGroup().WithAsyncOperations(dbAsyncOperations).
		WithBilling(dbBilling).
		WithOpenShiftClusters(dbOpenShiftClusters).
		WithOpenShiftVersions(dbOpenShiftVersions).
		WithPlatformWorkloadIdentityRoleSets(dbPlatformWorkloadIdentityRoleSets).
		WithSubscriptions(dbSubscriptions).
		WithMaintenanceManifests(dbMaintenanceManifests).
		WithMaintenanceSchedules(dbMaintenanceSchedules).
		WithPortal(dbPortal)

	size, err := _env.OtelAuditQueueSize()
	if err != nil {
		return err
	}

	outelAuditClient, err := audit.NewOtelAuditClient(size, _env.IsLocalDevelopmentMode())
	if err != nil {
		return err
	}

	f, err := frontend.NewFrontend(ctx, auditLog, _env.LoggerForComponent("frontend"), outelAuditClient, _env, dbg, api.APIs, metrics, clusterm, feAead, hiveClusterManager, hiveSyncSetManager, adminactions.NewKubeActions, adminactions.NewAzureActions, adminactions.NewAppLensActions, clusterdata.NewParallelEnricher(metrics, _env), frontendOpts...)
	if err != nil {
		return err
	}

	b, err := backend.NewBackend(_env.LoggerForComponent("backend"), _env, dbAsyncOperations, dbBilling, dbGateway, dbOpenShiftClusters, dbSubscriptions, dbOpenShiftVersions, dbPlatformWorkloadIdentityRoleSets, aead, metrics)
	if err != nil {
		return err
	}

	// This part of the code orchestrates shutdown sequence. When sigterm is
	// received, it will trigger backend to stop accepting new documents and
	// finish old ones. Frontend will stop advertising itself to the loadbalancer.
	// When shutdown completes for frontend and backend "/healthz" endpoint
	// will go dark and external observer will know that shutdown sequence is finished
	sigterm := make(chan os.Signal, 1)
	doneF := make(chan struct{})
	doneB := make(chan struct{})
	signal.Notify(sigterm, syscall.SIGTERM)

	log.Print("listening")
	go b.Run(ctx, stop, doneB)
	go f.Run(ctx, stop, doneF)

	<-sigterm
	log.Print("received SIGTERM")
	close(stop)
	<-doneB
	<-doneF

	return nil
}
