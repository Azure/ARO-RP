package operator

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

const (
	AlertWebhookEnabled                 = "aro.alertwebhook.enabled"
	AzureSubnetsEnabled                 = "aro.azuresubnets.enabled"
	AzureSubnetsNsgManaged              = "aro.azuresubnets.nsg.managed"
	AzureSubnetsServiceEndpointManaged  = "aro.azuresubnets.serviceendpoint.managed"
	BannerEnabled                       = "aro.banner.enabled"
	CCOPprofNetworkPolicyEnabled        = "aro.ccopprof.enabled"
	CheckerEnabled                      = "aro.checker.enabled"
	CPMSEnabled                         = "aro.cpms.enabled"
	DnsmasqEnabled                      = "aro.dnsmasq.enabled"
	RestartDnsmasqEnabled               = "aro.restartdnsmasq.enabled"
	GenevaLoggingEnabled                = "aro.genevalogging.enabled"
	GenevaLoggingOTelProfile            = "aro.genevalogging.otel.profile"
	GenevaLoggingOTelMasterProfile      = "aro.genevalogging.otel.master.profile"
	GenevaLoggingOTelWorkerProfile      = "aro.genevalogging.otel.worker.profile"
	GenevaLoggingOTelEmitSourceFields   = "aro.genevalogging.otel.emitsourcefields"
	GenevaLoggingOTelComponentHealth    = "aro.genevalogging.otel.componenthealth"
	GenevaLoggingOTelProfileMaxLogs     = "max-logs"
	GenevaLoggingOTelProfileReducedLogs = "reduced-logs"
	GenevaLoggingOTelProfileMinimalLogs = "minimal-logs"
	ImageConfigEnabled                  = "aro.imageconfig.enabled"
	IngressEnabled                      = "aro.ingress.enabled"
	MachineEnabled                      = "aro.machine.enabled"
	MachineSetEnabled                   = "aro.machineset.enabled"
	MachineHealthCheckEnabled           = "aro.machinehealthcheck.enabled"
	MachineHealthCheckManaged           = "aro.machinehealthcheck.managed"
	MonitoringEnabled                   = "aro.monitoring.enabled"
	NodeDrainerEnabled                  = "aro.nodedrainer.enabled"
	PullSecretEnabled                   = "aro.pullsecret.enabled"
	PullSecretManaged                   = "aro.pullsecret.managed"
	RbacEnabled                         = "aro.rbac.enabled"
	RouteFixEnabled                     = "aro.routefix.enabled"
	StorageAccountsEnabled              = "aro.storageaccounts.enabled"
	WorkaroundEnabled                   = "aro.workaround.enabled"
	CopyFailWorkaroundEnabled           = "aro.workaround.copyfail.enabled"
	DirtyfragWorkaroundEnabled          = "aro.workaround.dirtyfrag.enabled"
	CVE202698432WorkaroundEnabled       = "aro.workaround.cve-2026-98432.enabled"
	ManagedBootImagesWorkaroundEnabled  = "aro.workaround.managedbootimages.enabled"
	IDMSWorkaroundEnabled               = "aro.workaround.idms.enabled"
	AutosizedNodesEnabled               = "aro.autosizednodes.enabled"
	MuoEnabled                          = "rh.srep.muo.enabled"
	MuoManaged                          = "rh.srep.muo.managed"
	GuardrailsEnabled                   = "aro.guardrails.enabled"
	GuardrailsDeployManaged             = "aro.guardrails.deploy.managed"
	CloudProviderConfigEnabled          = "aro.cloudproviderconfig.enabled"
	ForceReconciliation                 = "aro.forcereconciliation"
	EtcHostsEnabled                     = "aro.etchosts.enabled" // true = enable etchosts controller
	EtcHostsManaged                     = "aro.etchosts.managed" // true = apply etchosts mc | false = remove etchosts mc
	FlagTrue                            = "true"
	FlagFalse                           = "false"

	// Guardrails policies switches
	GuardrailsPolicyMachineDenyManaged           = "aro.guardrails.policies.aro-machines-deny.managed"
	GuardrailsPolicyMachineDenyEnforcement       = "aro.guardrails.policies.aro-machines-deny.enforcement"
	GuardrailsPolicyMachineConfigDenyManaged     = "aro.guardrails.policies.aro-machine-config-deny.managed"
	GuardrailsPolicyMachineConfigDenyEnforcement = "aro.guardrails.policies.aro-machine-config-deny.enforcement"
	GuardrailsPolicyNodesDenyManaged             = "aro.guardrails.policies.aro-nodes-deny.managed"
	GuardrailsPolicyNodesDenyEnforcement         = "aro.guardrails.policies.aro-nodes-deny.enforcement"
	GuardrailsPolicyPrivNamespaceDenyManaged     = "aro.guardrails.policies.aro-privileged-namespace-deny.managed"
	GuardrailsPolicyPrivNamespaceDenyEnforcement = "aro.guardrails.policies.aro-privileged-namespace-deny.enforcement"
	GuardrailsPolicyDryrun                       = "dryrun"
	GuardrailsPolicyWarn                         = "warn"
	GuardrailsPolicyDeny                         = "deny"

	// GuardrailsMethod selects how the Guardrails controller enforces
	// policies on a cluster. Allowed values:
	//   * "gatekeeper" - always deploy the OPA/Gatekeeper stack
	//   * "vap"        - always deploy ValidatingAdmissionPolicy resources
	//                    (ignored on clusters < 4.17 since VAP is unavailable;
	//                    Gatekeeper is used on those clusters instead)
	//   * "auto"       - Gatekeeper on clusters < 4.17, VAP on clusters >= 4.17
	GuardrailsMethod           = "aro.guardrails.method"
	GuardrailsMethodGatekeeper = "gatekeeper"
	GuardrailsMethodVAP        = "vap"
	GuardrailsMethodAuto       = "auto"
)

// DefaultOperatorFlags returns flags for new clusters
// and ones that have not been AdminUpdated.
func DefaultOperatorFlags() map[string]string {
	return map[string]string{
		AlertWebhookEnabled:                FlagTrue,
		AzureSubnetsEnabled:                FlagTrue,
		AzureSubnetsNsgManaged:             FlagTrue,
		AzureSubnetsServiceEndpointManaged: FlagTrue,
		BannerEnabled:                      FlagFalse,
		CCOPprofNetworkPolicyEnabled:       FlagTrue,
		CheckerEnabled:                     FlagTrue,
		CPMSEnabled:                        FlagFalse,
		DnsmasqEnabled:                     FlagTrue,
		RestartDnsmasqEnabled:              FlagFalse,
		GenevaLoggingEnabled:               FlagTrue,
		GenevaLoggingOTelProfile:           GenevaLoggingOTelProfileMinimalLogs,
		GenevaLoggingOTelComponentHealth:   FlagFalse,
		ImageConfigEnabled:                 FlagTrue,
		IngressEnabled:                     FlagTrue,
		MachineEnabled:                     FlagTrue,
		MachineSetEnabled:                  FlagTrue,
		MachineHealthCheckEnabled:          FlagTrue,
		MachineHealthCheckManaged:          FlagTrue,
		MonitoringEnabled:                  FlagFalse,
		NodeDrainerEnabled:                 FlagTrue,
		PullSecretEnabled:                  FlagTrue,
		PullSecretManaged:                  FlagTrue,
		RbacEnabled:                        FlagTrue,
		RouteFixEnabled:                    FlagTrue,
		StorageAccountsEnabled:             FlagTrue,
		WorkaroundEnabled:                  FlagTrue,
		CopyFailWorkaroundEnabled:          FlagTrue,
		DirtyfragWorkaroundEnabled:         FlagTrue,
		CVE202698432WorkaroundEnabled:      FlagTrue,
		ManagedBootImagesWorkaroundEnabled: FlagTrue,
		IDMSWorkaroundEnabled:              FlagTrue,
		AutosizedNodesEnabled:              FlagTrue,
		MuoEnabled:                         FlagTrue,
		MuoManaged:                         FlagTrue,
		GuardrailsEnabled:                  FlagTrue,
		GuardrailsDeployManaged:            FlagTrue,
		CloudProviderConfigEnabled:         FlagTrue,
		ForceReconciliation:                FlagFalse,
		EtcHostsEnabled:                    FlagTrue,
		EtcHostsManaged:                    FlagTrue,

		// Guardrails policies switches
		GuardrailsPolicyMachineDenyManaged:           FlagTrue,
		GuardrailsPolicyMachineDenyEnforcement:       GuardrailsPolicyDeny,
		GuardrailsPolicyMachineConfigDenyManaged:     FlagTrue,
		GuardrailsPolicyMachineConfigDenyEnforcement: GuardrailsPolicyDryrun,
		GuardrailsPolicyNodesDenyManaged:             FlagTrue,
		GuardrailsPolicyNodesDenyEnforcement:         GuardrailsPolicyDeny,
		GuardrailsPolicyPrivNamespaceDenyManaged:     FlagTrue,
		GuardrailsPolicyPrivNamespaceDenyEnforcement: GuardrailsPolicyDryrun,

		// New clusters opt-in to automatic VAP-on-4.17+ selection. Existing
		// clusters that do not yet have this flag fall back to Gatekeeper via
		// the GetWithDefault call in the Guardrails controller.
		GuardrailsMethod: GuardrailsMethodAuto,
	}
}
