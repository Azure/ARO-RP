package frontend

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	chiMiddlewares "github.com/go-chi/chi/v5/middleware"
	"github.com/sirupsen/logrus"
	"github.com/ugorji/go/codec"
	cryptossh "golang.org/x/crypto/ssh"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/Azure/go-autorest/autorest/azure"

	"github.com/Azure/ARO-RP/pkg/api"
	"github.com/Azure/ARO-RP/pkg/database"
	"github.com/Azure/ARO-RP/pkg/env"
	"github.com/Azure/ARO-RP/pkg/frontend/adminactions"
	"github.com/Azure/ARO-RP/pkg/frontend/middleware"
	"github.com/Azure/ARO-RP/pkg/hive"
	"github.com/Azure/ARO-RP/pkg/metrics"
	"github.com/Azure/ARO-RP/pkg/util/azureclient/azuresdk/azsecrets"
	"github.com/Azure/ARO-RP/pkg/util/bucket"
	"github.com/Azure/ARO-RP/pkg/util/clusterdata"
	"github.com/Azure/ARO-RP/pkg/util/elevatedgroups"
	"github.com/Azure/ARO-RP/pkg/util/encryption"
	"github.com/Azure/ARO-RP/pkg/util/heartbeat"
	"github.com/Azure/ARO-RP/pkg/util/holmes"
	utillog "github.com/Azure/ARO-RP/pkg/util/log"
	"github.com/Azure/ARO-RP/pkg/util/log/audit"
	"github.com/Azure/ARO-RP/pkg/util/recover"
)

type statusCodeError int

func (err statusCodeError) Error() string {
	return fmt.Sprintf("%d", err)
}

type frontendDBs interface {
	database.DatabaseGroupWithAsyncOperations
	database.DatabaseGroupWithOpenShiftVersions
	database.DatabaseGroupWithOpenShiftClusters
	database.DatabaseGroupWithAsyncOperations
	database.DatabaseGroupWithSubscriptions
	database.DatabaseGroupWithPlatformWorkloadIdentityRoleSets
	database.DatabaseGroupWithMaintenanceManifests
	database.DatabaseGroupWithMaintenanceSchedules
	database.DatabaseGroupWithBilling
	database.DatabaseGroupWithPortal
}

type kubeActionsFactory func(*logrus.Entry, env.Interface, *api.OpenShiftCluster) (adminactions.KubeActions, error)

type (
	azureActionsFactory   func(*logrus.Entry, env.Interface, *api.OpenShiftCluster, *api.SubscriptionDocument) (adminactions.AzureActions, error)
	appLensActionsFactory func(*logrus.Entry, env.Interface, *api.OpenShiftCluster, *api.SubscriptionDocument) (adminactions.AppLensActions, error)
)

type frontend struct {
	auditLog *logrus.Entry
	baseLog  *logrus.Entry
	env      env.Interface

	indentingJsonHandle *codec.JsonHandle

	logMiddleware         middleware.LogMiddleware
	validateMiddleware    middleware.ValidateMiddleware
	m                     middleware.MetricsMiddleware
	authMiddleware        middleware.AuthMiddleware
	apiVersionMiddleware  middleware.ApiVersionValidator
	maintenanceMiddleware middleware.MaintenanceMiddleware

	dbGroup frontendDBs

	defaultOcpVersion                         string // always enabled
	enabledOcpVersions                        map[string]*api.OpenShiftVersion
	availablePlatformWorkloadIdentityRoleSets map[string]*api.PlatformWorkloadIdentityRoleSet
	apis                                      map[string]*api.Version

	lastOcpVersionsChangefeed                      atomic.Value // time.Time
	lastPlatformWorkloadIdentityRoleSetsChangefeed atomic.Value
	ocpVersionsMu                                  sync.RWMutex
	platformWorkloadIdentityRoleSetsMu             sync.RWMutex

	aead encryption.AEAD

	hiveClusterManager    hive.ClusterManager
	hiveSyncSetManager    hive.SyncSetManager
	holmesConfig          *holmes.HolmesConfig
	activeInvestigations  int64
	kubeActionsFactory    kubeActionsFactory
	azureActionsFactory   azureActionsFactory
	appLensActionsFactory appLensActionsFactory

	skuValidator       SkuValidator
	quotaValidator     QuotaValidator
	providersValidator ProvidersValidator
	featuresValidator  FeaturesValidator

	clusterEnricher clusterdata.BestEffortEnricher

	// portalServingCert pins the portal binary's serving cert as the CA
	// bundle in admin-issued kubeconfigs. nil => kubeconfig endpoints 503.
	portalServingCert *x509.Certificate

	// portalSSHHostPubKey pins the portal binary's SSH host key in the
	// KnownHosts line returned by the admin SSH endpoint. nil => 503.
	portalSSHHostPubKey cryptossh.PublicKey

	l net.Listener
	s *http.Server

	bucketAllocator bucket.Allocator

	// elevatedGroupIDs are the elevated (JIT) AAD group object IDs enforced
	// by the admin "newelevated" endpoints. Empty (e.g. local development)
	// disables the in-process check; upstream ACIS gating still applies.
	// elevatedGroups resolves membership for those groups via Graph.
	elevatedGroupIDs []string
	elevatedGroups   elevatedgroups.Checker

	startTime time.Time
	ready     atomic.Value

	// these helps us to test and mock easier
	now                          func() time.Time
	systemDataClusterDocEnricher func(*api.OpenShiftClusterDocument, *api.SystemData)

	streamResponder StreamResponder
}

// Runnable represents a runnable object
type Runnable interface {
	Run(context.Context, <-chan struct{}, chan<- struct{})
}

// FrontendOption customises the frontend at construction time.
type FrontendOption func(*frontend)

// WithElevatedGroupCheck enables the in-process elevated (JIT) group
// membership check for the admin "newelevated" endpoints (SSH and kubeconfig).
// groupIDs are the elevated AAD group object IDs (e.g. AME-ARO-Portal-Elevated)
// as configured through AZURE_PORTAL_ELEVATED_GROUP_IDS; membership is
// resolved per request via Microsoft Graph with the RP's own service
// principal, and requests fail closed when the caller is not a member.
func WithElevatedGroupCheck(groupIDs []string) FrontendOption {
	return func(f *frontend) {
		f.elevatedGroupIDs = groupIDs
	}
}

// TODO: Get the number of function parameters under control :D
// NewFrontend returns a new runnable frontend
func NewFrontend(ctx context.Context,
	auditLog *logrus.Entry,
	baseLog *logrus.Entry,
	outelAuditClient audit.Client,
	_env env.Interface,
	dbGroup frontendDBs,
	apis map[string]*api.Version,
	m metrics.Emitter,
	clusterm metrics.Emitter,
	aead encryption.AEAD,
	hiveClusterManager hive.ClusterManager,
	hiveSyncSetManager hive.SyncSetManager,
	kubeActionsFactory kubeActionsFactory,
	azureActionsFactory azureActionsFactory,
	appLensActionsFactory appLensActionsFactory,
	enricher clusterdata.BestEffortEnricher,
	opts ...FrontendOption,
) (*frontend, error) {
	f := &frontend{
		logMiddleware: middleware.LogMiddleware{
			EnvironmentName:  _env.Environment().Name,
			Location:         _env.Location(),
			Hostname:         _env.Hostname(),
			BaseLog:          baseLog.WithField("component", "access"),
			AuditLog:         auditLog,
			OutelAuditClient: outelAuditClient,
		},
		baseLog:  baseLog,
		auditLog: auditLog,
		env:      _env,
		apiVersionMiddleware: middleware.ApiVersionValidator{
			APIs: api.APIs,
		},
		validateMiddleware: middleware.ValidateMiddleware{
			Location: _env.Location(),
			Apis:     api.APIs,
		},
		authMiddleware: middleware.AuthMiddleware{
			Log:         baseLog,
			EnableMISE:  _env.FeatureIsSet(env.FeatureEnableMISE),
			EnforceMISE: _env.FeatureIsSet(env.FeatureEnforceMISE),
			AdminAuth:   _env.AdminClientAuthorizer(),
			ArmAuth:     _env.ArmClientAuthorizer(),
			MiseAuth:    _env.MISEAuthorizer(),
		},
		dbGroup:               dbGroup,
		apis:                  apis,
		m:                     middleware.MetricsMiddleware{Emitter: m},
		maintenanceMiddleware: middleware.MaintenanceMiddleware{Emitter: clusterm},
		aead:                  aead,
		hiveClusterManager:    hiveClusterManager,
		hiveSyncSetManager:    hiveSyncSetManager,
		kubeActionsFactory:    kubeActionsFactory,
		azureActionsFactory:   azureActionsFactory,
		appLensActionsFactory: appLensActionsFactory,

		quotaValidator:     quotaValidator{},
		skuValidator:       skuValidator{},
		providersValidator: providersValidator{},
		featuresValidator:  featuresValidator{},

		clusterEnricher: enricher,

		enabledOcpVersions:                        map[string]*api.OpenShiftVersion{},
		availablePlatformWorkloadIdentityRoleSets: map[string]*api.PlatformWorkloadIdentityRoleSet{},

		bucketAllocator: &bucket.Random{},

		startTime: time.Now(),

		now:                          time.Now,
		systemDataClusterDocEnricher: enrichClusterSystemData,

		streamResponder: defaultResponder{},

		indentingJsonHandle: &codec.JsonHandle{Indent: 4},
	}

	// Load Holmes config: API base from Key Vault in prod, env vars in dev.
	// Investigation pods acquire their own Entra ID tokens via workload identity.
	var holmesErr error
	if _env.IsLocalDevelopmentMode() {
		f.holmesConfig, holmesErr = holmes.NewHolmesConfigFromEnv(_env.ACRDomain())
	} else {
		f.holmesConfig, holmesErr = holmes.NewHolmesConfig(ctx, _env.ACRDomain(), _env.ServiceKeyvault())
	}
	if holmesErr != nil {
		baseLog.WithError(holmesErr).Warning("Holmes config not available; investigations will be disabled")
		f.holmesConfig = nil
	}

	l, err := f.env.Listen()
	if err != nil {
		return nil, err
	}

	certificate, err := f.env.ServiceKeyvault().GetSecret(ctx, env.RPServerSecretName, "", nil)
	if err != nil {
		return nil, err
	}

	key, certs, err := azsecrets.ParseSecretAsCertificate(certificate)
	if err != nil {
		return nil, err
	}

	config := &tls.Config{
		Certificates: []tls.Certificate{
			{
				PrivateKey: key,
			},
		},
		NextProtos:             []string{"h2", "http/1.1"},
		ClientAuth:             tls.RequestClientCert,
		SessionTicketsDisabled: true,
		MinVersion:             tls.VersionTLS12,
		CurvePreferences: []tls.CurveID{
			tls.CurveP256,
			tls.X25519,
		},
	}

	for _, cert := range certs {
		config.Certificates[0].Certificate = append(config.Certificates[0].Certificate, cert.Raw)
	}

	f.l = tls.NewListener(l, config)

	// Admin kubeconfig endpoints need the portal cert as the CA bundle.
	// On failure those endpoints return 503; RP still starts. Timeout so a
	// stalled KV call (net/DNS/IMDS) can't block startup.
	certCtx, certCancel := context.WithTimeout(ctx, 30*time.Second)
	cert, certErr := loadPortalServingCert(certCtx, _env)
	certCancel()
	if certErr != nil {
		baseLog.WithError(certErr).Warning("portal serving cert not available; admin kubeconfig endpoints will return 503")
	} else {
		f.portalServingCert = cert
	}

	// Admin SSH endpoint pins the portal binary's SSH host key. Same 503
	// fallback pattern as the kubeconfig cert above.
	sshCtx, sshCancel := context.WithTimeout(ctx, 30*time.Second)
	sshPub, sshErr := loadPortalSSHHostPubKey(sshCtx, _env)
	sshCancel()
	if sshErr != nil {
		baseLog.WithError(sshErr).Warning("portal ssh host key not available; admin ssh endpoint will return 503")
	} else {
		f.portalSSHHostPubKey = sshPub
	}

	for _, opt := range opts {
		opt(f)
	}

	// Admin "newelevated" endpoints (SSH, kubeconfig) enforce elevated
	// (JIT) group membership in-process when elevated group IDs are
	// configured (AZURE_PORTAL_ELEVATED_GROUP_IDS). Membership is resolved
	// via Microsoft Graph with the RP's first-party service principal,
	// which must hold the GroupMember.Read.All application permission. A
	// construction failure is fatal: an RP that cannot verify membership
	// must not mint elevated credentials.
	if len(f.elevatedGroupIDs) > 0 {
		fpTokenCredential, err := _env.FPNewClientCertificateCredential(_env.TenantID(), nil)
		if err != nil {
			return nil, err
		}

		f.elevatedGroups, err = elevatedgroups.NewGraphChecker(
			fpTokenCredential,
			_env.Environment().MicrosoftGraphEndpoint,
			_env.Environment().MicrosoftGraphScope,
			f.elevatedGroupIDs,
		)
		if err != nil {
			return nil, err
		}
	}

	f.ready.Store(true)
	return f, nil
}

func loadPortalServingCert(ctx context.Context, _env env.Interface) (*x509.Certificate, error) {
	msiCredential, err := _env.NewMSITokenCredential()
	if err != nil {
		return nil, err
	}

	keyVaultPrefix := os.Getenv(encryption.KeyVaultPrefix)
	if keyVaultPrefix == "" {
		return nil, fmt.Errorf("%s env var not set", encryption.KeyVaultPrefix)
	}

	portalKeyvaultURI := azsecrets.URI(_env, env.PortalKeyvaultSuffix, keyVaultPrefix)
	secretsClient, err := azsecrets.NewClient(portalKeyvaultURI, msiCredential, _env.Environment().AzureClientOptions())
	if err != nil {
		return nil, fmt.Errorf("cannot create portal keyvault secrets client: %w", err)
	}

	portalCert, err := secretsClient.GetSecret(ctx, env.PortalServerSecretName, "", nil)
	if err != nil {
		return nil, fmt.Errorf("cannot get portal server certificate secret: %w", err)
	}

	_, portalCerts, err := azsecrets.ParseSecretAsCertificate(portalCert)
	if err != nil {
		return nil, err
	}

	if len(portalCerts) == 0 {
		return nil, fmt.Errorf("portal server certificate secret contained no certificates")
	}

	return portalCerts[0], nil
}

func (f *frontend) chiUnauthenticatedRoutes(router chi.Router) {
	router.Get("/healthz/ready", f.getReady)
}

func (f *frontend) chiAuthenticatedRoutes(router chi.Router) {
	r := router.With(f.authMiddleware.Authenticate)

	r.Route("/subscriptions/{subscriptionId}", func(r chi.Router) {
		r.Route("/resourcegroups/{resourceGroupName}/providers/{resourceProviderNamespace}/{resourceType}", func(r chi.Router) {
			r.With(f.apiVersionMiddleware.ValidateAPIVersion).Get("/", f.getOpenShiftClusters)

			r.Route("/{resourceName}", func(r chi.Router) {
				r.With(f.apiVersionMiddleware.ValidateAPIVersion).Route("/", func(r chi.Router) {
					r.Delete("/", f.deleteOpenShiftCluster)
					r.Get("/", f.getOpenShiftCluster)

					if f.env.IsLocalDevelopmentMode() {
						r.With(middleware.MockMSIMiddleware).Patch("/", f.putOrPatchOpenShiftCluster)
						r.With(middleware.MockMSIMiddleware).Put("/", f.putOrPatchOpenShiftCluster)
					} else {
						r.Patch("/", f.putOrPatchOpenShiftCluster)
						r.Put("/", f.putOrPatchOpenShiftCluster)
					}

					r.Post("/listcredentials", f.postOpenShiftClusterCredentials)

					r.Post("/listadmincredentials", f.postOpenShiftClusterKubeConfigCredentials)
				})

				r.Get("/detectors", f.listAppLensDetectors)

				r.Get("/detectors/{detectorId}", f.getAppLensDetector)
			})
		})

		r.Route("/resourcegroups/{resourceGroupName}/providers/{resourceProviderNamespace}/deployments/{deploymentName}/preflight", func(r chi.Router) {
			r.Use(f.apiVersionMiddleware.ValidatePreflightAPIVersion)
			r.Post("/", f.preflightValidation)
		})

		r.Route("/providers/{resourceProviderNamespace}", func(r chi.Router) {
			r.Use(f.apiVersionMiddleware.ValidateAPIVersion)

			r.Get("/{resourceType}", f.getOpenShiftClusters)

			r.Route("/locations/{location}", func(r chi.Router) {
				r.Get("/operationsstatus/{operationId}", f.getAsyncOperationsStatus)

				r.Get("/operationresults/{operationId}", f.getAsyncOperationResult)

				r.Get("/openshiftversions", f.listInstallVersions)
				r.Get("/openshiftversions/{openshiftVersion}", f.getInstallVersion)

				r.Get("/platformworkloadidentityrolesets", f.listPlatformWorkloadIdentityRoleSets)
				r.Get("/platformworkloadidentityrolesets/{openShiftMinorVersion}", f.getPlatformWorkloadIdentityRoleSet)
			})
		})
	})

	// Admin Actions

	r.Route("/admin", func(r chi.Router) {
		r.Route("/versions", func(r chi.Router) {
			r.Get("/", f.getAdminOpenShiftVersions)
			r.Put("/", f.putAdminOpenShiftVersion)
		})
		r.Route("/platformworkloadidentityrolesets", func(r chi.Router) {
			r.Get("/", f.getAdminPlatformWorkloadIdentityRoleSets)
			r.Put("/", f.putAdminPlatformWorkloadIdentityRoleSet)
		})
		r.Get("/supportedvmsizes", f.supportedvmsizes)

		r.Route("/maintenancemanifests", func(r chi.Router) {
			r.Get("/queued", f.getAdminQueuedMaintManifests)
			r.Post("/cancel", f.postAdminMaintManifestCancelBatch)
		})

		r.Route("/maintenanceschedules", func(r chi.Router) {
			r.Put("/", f.putAdminMaintScheduleCreate)
			r.Get("/", f.getAdminMaintSchedules)
			r.Route("/{scheduleId}", func(r chi.Router) {
				r.Get("/", f.getAdminMaintSchedule)
			})
		})

		r.Route("/hivesyncset", func(r chi.Router) {
			r.Get("/", f.listAdminHiveSyncSet)
			r.Get("/syncsetname/{syncsetname}", f.getAdminHiveSyncSet)
		})

		r.Route("/billingdocuments", func(r chi.Router) {
			r.Get("/", f.getAdminBillingDocuments)
			r.Get("/{billingDocId}", f.getAdminBillingDocument)
		})

		r.Route("/subscriptions/{subscriptionId}", func(r chi.Router) {
			r.Get("/", f.getAdminSubscription)
			r.Put("/", f.putAdminSubscription)
			r.Route("/resourcegroups/{resourceGroupName}/providers/{resourceProviderNamespace}/{resourceType}/{resourceName}", func(r chi.Router) {
				// Top pods metrics endpoint
				r.Get("/top/pods", f.getAdminTopPods)
				// Top nodes metrics endpoint
				r.Get("/top/nodes", f.getAdminTopNodes)

				r.Get("/effectiveroutetable", f.getAdminOpenshiftClusterEffectiveRouteTable)

				// Etcd recovery
				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/etcdrecovery", f.postAdminOpenShiftClusterEtcdRecovery)

				// Kubernetes objects
				r.Get("/kubernetesobjects", f.getAdminKubernetesObjects)
				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/kubernetesobjects", f.postAdminKubernetesObjects)
				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Delete("/kubernetesobjects", f.deleteAdminKubernetesObjects)

				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/approvecsr", f.postAdminOpenShiftClusterApproveCSR)

				// Pod logs
				r.Get("/kubernetespodlogs", f.getAdminKubernetesPodLogs)

				r.Get("/resources", f.listAdminOpenShiftClusterResources)

				r.Get("/serialconsole", f.getAdminOpenShiftClusterSerialConsole)

				r.Get("/clusterdeployment", f.getAdminHiveClusterDeployment)

				r.Get("/clustersync", f.getAdminHiveClusterSync)

				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/redeployvm", f.postAdminOpenShiftClusterRedeployVM)

				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/stopvm", f.postAdminOpenShiftClusterStopVM)

				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/startvm", f.postAdminOpenShiftClusterStartVM)

				r.Get("/skus", f.getAdminOpenShiftClusterVMResizeOptions)

				// We don't emit unplanned maintenance signal for resize since it is only used for planned maintenance
				r.Post("/resize", f.postAdminOpenShiftClusterVMResize)

				r.Get("/preresizevalidation", f.getPreResizeControlPlaneVMsValidation)

				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/resizecontrolplane", f.postAdminResizeControlPlane)

				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/reconcilefailednic", f.postAdminReconcileFailedNIC)

				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/cordonnode", f.postAdminOpenShiftClusterCordonNode)

				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/drainnode", f.postAdminOpenShiftClusterDrainNode)

				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/etcdcertificaterenew", f.postAdminOpenShiftClusterEtcdCertificateRenew)
				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/deletemanagedresource", f.postAdminOpenShiftDeleteManagedResource)
				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/exec", f.postAdminOpenShiftClusterExec)
				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/runjob", f.postAdminOpenShiftClusterRunJob)
				r.With(f.maintenanceMiddleware.UnplannedMaintenanceSignal).Post("/etcdkeycount", f.postAdminOpenShiftClusterEtcdKeyCount)

				r.Get("/controlplanestatuscheckafterresize", f.getControlPlaneStatusCheckAfterResize)
				// MIMO
				r.Route("/maintenancemanifests", func(r chi.Router) {
					r.Get("/", f.getAdminMaintManifests)
					r.Put("/", f.putAdminMaintManifestCreate)
					r.Route("/{manifestId}", func(r chi.Router) {
						r.Get("/", f.getSingleAdminMaintManifest)
						r.Delete("/", f.deleteAdminMaintManifest)
						r.Post("/cancel", f.postAdminMaintManifestCancel)
					})
				})
				r.Get("/selectors", f.getAdminOpenShiftClusterSelectors)

				r.Post("/investigate", f.postAdminOpenShiftClusterInvestigate)

				// Kubeconfig tokens consumed by the portal binary's
				// /kubeconfig/proxy/* subtree. /newelevated is JIT-gated
				// in its ACIS manifest.
				r.Post("/kubeconfig/new", f.postAdminOpenShiftClusterKubeconfigNew)
				r.Post("/kubeconfig/newelevated", f.postAdminOpenShiftClusterKubeconfigNewElevated)

				// SSH token consumed by the portal binary's SSH reverse
				// proxy. JIT-gated in its ACIS manifest.
				r.Post("/ssh/newelevated", f.postAdminOpenShiftClusterSSHNewElevated)
			})
		})

		// Operations
		r.Route("/providers/{resourceProviderNamespace}", func(r chi.Router) {
			r.Get("/{resourceType}", f.getAdminOpenShiftClusters)
		})

		r.Get("/clusters", f.getAdminOpenShiftClusterList)
	})

	r.Put("/subscriptions/{subscriptionId}", f.putSubscription)

	// Do not validate the API version on the operations endpoint. ARM will only route
	// registered API versions to this service, but that may be an ARO-HCP version that
	// this service does not recognize.
	//
	// The operations endpoint response must be identical across all API versions within
	// this provider namespace regardless of which service the API version is meant for.
	// To accomplish this, ARM uses a FanOut routing type for this endpoint. The request
	// is "fanned out" to an ARO Classic and an ARO-HCP endpoint. Each service responds
	// with its own set of operations, and ARM aggregates them for us.
	r.Get("/providers/{resourceProviderNamespace}/operations", f.getOperations)
}

func notFound(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	api.WriteError(w, http.StatusNotFound, api.CloudErrorCodeNotFound, "", "The requested path could not be found.")
}

func (f *frontend) setupRouter() chi.Router {
	chiRouter := chi.NewMux()

	chiRouter.Use(chiMiddlewares.CleanPath)

	chiRouter.NotFound(f.authMiddleware.Authenticate(http.HandlerFunc(notFound)).ServeHTTP)
	registered := chiRouter.With(
		chiMiddlewares.CleanPath,
		f.logMiddleware.Log,
		f.m.Metrics,
		middleware.Panic,
		middleware.Headers,
		f.validateMiddleware.Validate,
		middleware.Body,
		middleware.SystemData)
	f.chiAuthenticatedRoutes(registered)
	f.chiUnauthenticatedRoutes(registered)

	return chiRouter
}

func (f *frontend) Run(ctx context.Context, stop <-chan struct{}, done chan<- struct{}) {
	defer recover.Panic(f.baseLog)
	go f.changefeedOcpVersions(ctx)
	go f.changefeedRoleSets(ctx)

	if stop != nil {
		go func() {
			defer recover.Panic(f.baseLog)

			<-stop

			if !f.env.FeatureIsSet(env.FeatureDisableReadinessDelay) {
				// mark not ready and wait for ((#probes + 1) * interval + longest
				// connection timeout + margin) to stop receiving new connections
				f.baseLog.Print("marking not ready and waiting 80 seconds")
				f.ready.Store(false)
				time.Sleep(80 * time.Second)
			}

			f.baseLog.Print("exiting")
			close(done)
		}()
	}

	f.s = &http.Server{
		Handler:     middleware.Lowercase(f.setupRouter()),
		ReadTimeout: 10 * time.Second,
		IdleTimeout: 2 * time.Minute,
		ErrorLog:    log.New(f.baseLog.Writer(), "", 0),
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	go heartbeat.EmitHeartbeat(f.baseLog, f.m, "frontend.heartbeat", stop, f.checkReady)

	err := f.s.Serve(f.l)
	if err != http.ErrServerClosed {
		f.baseLog.Error(err)
	}
}

func adminReply(log *logrus.Entry, w http.ResponseWriter, header http.Header, b []byte, err error) {
	if err != nil {
		switch typedError := err.(type) {
		case kerrors.APIStatus:
			// convert kerrors.APIStatus errors to api.CloudError
			status := typedError.Status()

			var target string
			if status.Details != nil {
				groupKind := schema.GroupKind{
					Group: status.Details.Group,
					Kind:  status.Details.Kind,
				}

				target = fmt.Sprintf("%s/%s", groupKind, status.Details.Name)
			}

			err = &api.CloudError{
				StatusCode: int(status.Code),
				CloudErrorBody: &api.CloudErrorBody{
					Code:    string(status.Reason),
					Message: status.Message,
					Target:  target,
				},
			}
		case *api.CloudError:
		case statusCodeError:
		default:
			// convert all other errors to CloudError so the actual error msg gets forwarded to the caller
			err = &api.CloudError{
				StatusCode: http.StatusInternalServerError,
				CloudErrorBody: &api.CloudErrorBody{
					Code:    api.CloudErrorCodeInternalServerError,
					Message: err.Error(),
					Target:  "",
				},
			}
		}
	}
	reply(log, w, header, b, err)
}

func reply(log *logrus.Entry, w http.ResponseWriter, header http.Header, b []byte, err error) {
	maps.Copy(w.Header(), header)

	if err != nil {
		switch err := err.(type) {
		case *api.CloudError:
			log.Info(utillog.Sanitize(err.Error()))
			api.WriteCloudError(w, err)
			return
		case statusCodeError:
			w.WriteHeader(int(err))
		default:
			log.Error(utillog.Sanitize(err.Error()))
			api.WriteError(w, http.StatusInternalServerError, api.CloudErrorCodeInternalServerError, "", "Internal server error.")
			return
		}
	}

	if b != nil {
		_, _ = w.Write(b)
		_, _ = w.Write([]byte{'\n'})
	}
}

func frontendOperationResultLog(log *logrus.Entry, method string, err error) {
	log = log.WithFields(logrus.Fields{
		"LOGKIND":       "frontendqos",
		"resultType":    utillog.SuccessResultType,
		"operationType": method,
	})

	if err == nil {
		log.Info("front end operation succeeded")
		return
	}

	var statusCode int

	switch err := err.(type) {
	case *api.CloudError:
		statusCode = err.StatusCode
	case statusCodeError:
		statusCode = int(err)
	default:
		statusCode = 500
	}

	resultType := utillog.MapStatusCodeToResultType(statusCode)
	log = log.WithField("resultType", resultType)

	if resultType == utillog.SuccessResultType {
		log.Info("front end operation succeeded")
		return
	}

	log = log.WithField("errorDetails", err.Error())
	log.Info("front end operation failed")
}

// resourceIdFromURLParams returns an Azure Resource ID built out of the
// individual parameters of the URL.
func resourceIdFromURLParams(r *http.Request) string {
	subID, resType, resProvider, resName, resGroupName := chi.URLParam(r, "subscriptionId"),
		chi.URLParam(r, "resourceType"),
		chi.URLParam(r, "resourceProviderNamespace"),
		chi.URLParam(r, "resourceName"),
		chi.URLParam(r, "resourceGroupName")

	return strings.ToLower(azure.Resource{
		SubscriptionID: subID,
		ResourceGroup:  resGroupName,
		ResourceType:   resType,
		ResourceName:   resName,
		Provider:       resProvider,
	}.String())
}
