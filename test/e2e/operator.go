package e2e

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/ugorji/go/codec"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/util/retry"

	"sigs.k8s.io/yaml"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v6"
	mgmtstorage "github.com/Azure/azure-sdk-for-go/services/storage/mgmt/2021-09-01/storage"
	"github.com/Azure/go-autorest/autorest/azure"

	configv1 "github.com/openshift/api/config/v1"
	machinev1 "github.com/openshift/api/machine/v1"
	machinev1beta1 "github.com/openshift/api/machine/v1beta1"
	mcv1 "github.com/openshift/api/machineconfiguration/v1"
	cov1Helpers "github.com/openshift/library-go/pkg/config/clusteroperator/v1helpers"

	apisubnet "github.com/Azure/ARO-RP/pkg/api/util/subnet"
	"github.com/Azure/ARO-RP/pkg/operator"
	arov1alpha1 "github.com/Azure/ARO-RP/pkg/operator/apis/aro.openshift.io/v1alpha1"
	cpcController "github.com/Azure/ARO-RP/pkg/operator/controllers/cloudproviderconfig"
	"github.com/Azure/ARO-RP/pkg/operator/controllers/genevalogging"
	imageController "github.com/Azure/ARO-RP/pkg/operator/controllers/imageconfig"
	"github.com/Azure/ARO-RP/pkg/operator/controllers/monitoring"
	subnetController "github.com/Azure/ARO-RP/pkg/operator/controllers/subnets"
	"github.com/Azure/ARO-RP/pkg/util/conditions"
	"github.com/Azure/ARO-RP/pkg/util/stringutils"
	utilversion "github.com/Azure/ARO-RP/pkg/util/version"
)

const (
	aroOperatorNamespace = "openshift-azure-operator"
)

var _ = Describe("ARO Operator", Label(smoke, install), func() {
	It("should have no errors in the operator logs", Serial, func(ctx context.Context) {
		pods := ListK8sObjectWithRetry(ctx, clients.Kubernetes.CoreV1().Pods(aroOperatorNamespace).List, metav1.ListOptions{})
		Eventually(func(g Gomega, ctx context.Context) {
			for _, pod := range pods.Items {
				// Check the latest 10 minutes of logs.
				body, err := clients.Kubernetes.CoreV1().Pods(aroOperatorNamespace).GetLogs(pod.Name, &corev1.PodLogOptions{SinceSeconds: new(int64(600))}).DoRaw(ctx)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(string(body)).NotTo(ContainSubstring("level=error"))
			}
		}, ctx, 10*time.Minute, 30*time.Second).Should(Succeed())
	})
})

var _ = Describe("ARO Operator - Internet checking", func() {
	var originalURLs []string
	BeforeEach(func(ctx context.Context) {
		By("saving the original URLs")
		co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
		if kerrors.IsNotFound(err) {
			Skip("skipping tests as aro-operator is not deployed")
		}

		Expect(err).NotTo(HaveOccurred())
		originalURLs = co.Spec.InternetChecker.URLs
	})
	AfterEach(func(ctx context.Context) {
		By("restoring the original URLs")
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
			if err != nil {
				return err
			}
			co.Spec.InternetChecker.URLs = originalURLs
			_, err = clients.AROClusters.AroV1alpha1().Clusters().Update(ctx, co, metav1.UpdateOptions{})
			return err
		})
		Expect(err).NotTo(HaveOccurred())

		By("waiting for the original conditions")
		Eventually(func(g Gomega, ctx context.Context) {
			co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred())

			g.Expect(conditions.IsTrue(co.Status.Conditions, arov1alpha1.InternetReachableFromMaster)).To(BeTrue())
			g.Expect(conditions.IsTrue(co.Status.Conditions, arov1alpha1.InternetReachableFromWorker)).To(BeTrue())
		}).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())
	})

	It("sets InternetReachableFromMaster and InternetReachableFromWorker to false when URL is not reachable", func(ctx context.Context) {
		By("setting a deliberately unreachable URL")
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
			if err != nil {
				return err
			}
			co.Spec.InternetChecker.URLs = []string{"https://localhost:1234/shouldnotexist"}
			_, err = clients.AROClusters.AroV1alpha1().Clusters().Update(ctx, co, metav1.UpdateOptions{})
			return err
		})
		Expect(err).NotTo(HaveOccurred())

		By("waiting for the expected conditions to be set")
		Eventually(func(g Gomega, ctx context.Context) {
			co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred())

			g.Expect(conditions.IsFalse(co.Status.Conditions, arov1alpha1.InternetReachableFromMaster)).To(BeTrue())
			g.Expect(conditions.IsFalse(co.Status.Conditions, arov1alpha1.InternetReachableFromWorker)).To(BeTrue())
		}).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())
	})
})

var _ = Describe("ARO Operator - Geneva Logging", func() {
	It("must repair OTel exporter DaemonSets if deleted", func(ctx context.Context) {
		if _env.IsLocalDevelopmentMode() {
			Skip("skipping tests in development environment")
		}

		for _, daemonSetName := range []string{genevalogging.MasterDaemonsetName, genevalogging.WorkerDaemonsetName} {
			By(fmt.Sprintf("checking that %s DaemonSet exists before the test", daemonSetName))
			original := GetK8sObjectWithRetry(
				ctx, clients.Kubernetes.AppsV1().DaemonSets("openshift-azure-logging").Get, daemonSetName, metav1.GetOptions{},
			)
			originalUID := original.UID

			By(fmt.Sprintf("deleting %s DaemonSet", daemonSetName))
			DeleteK8sObjectWithRetry(
				ctx, clients.Kubernetes.AppsV1().DaemonSets("openshift-azure-logging").Delete, daemonSetName, metav1.DeleteOptions{},
			)

			By(fmt.Sprintf("waiting for %s DaemonSet to be recreated", daemonSetName))
			Eventually(func(g Gomega, ctx context.Context) {
				ds, err := clients.Kubernetes.AppsV1().DaemonSets("openshift-azure-logging").Get(ctx, daemonSetName, metav1.GetOptions{})
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(ds.UID).NotTo(Equal(originalUID))
			}).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())

			By(fmt.Sprintf("waiting for %s DaemonSet to be repaired and ready", daemonSetName))
			Eventually(func(g Gomega, ctx context.Context) {
				ds, err := clients.Kubernetes.AppsV1().DaemonSets("openshift-azure-logging").Get(ctx, daemonSetName, metav1.GetOptions{})
				g.Expect(err).NotTo(HaveOccurred())

				g.Expect(ds.Status.DesiredNumberScheduled).To(BeNumerically(">", 0))
				g.Expect(ds.Status.DesiredNumberScheduled).To(Equal(ds.Status.NumberAvailable))
				g.Expect(ds.Status.DesiredNumberScheduled).To(Equal(ds.Status.UpdatedNumberScheduled))
				g.Expect(ds.Status.CurrentNumberScheduled).To(Equal(ds.Status.NumberReady))
				g.Expect(ds.Generation).To(Equal(ds.Status.ObservedGeneration))
			}).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())
		}
	})
})

var _ = Describe("ARO Operator - Cluster Monitoring ConfigMap", func() {
	BeforeEach(func(ctx context.Context) {
		By("checking if monitoring ConfigMap controller is enabled")
		co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		if co.Spec.OperatorFlags[operator.MonitoringEnabled] == operator.FlagFalse {
			Skip("monitoring ConfigMap controller is disabled, skipping test")
		}
	})
	It("must not have persistent volume set", func(ctx context.Context) {
		var cm *corev1.ConfigMap
		getFunc := clients.Kubernetes.CoreV1().ConfigMaps("openshift-monitoring").Get

		By("waiting for the ConfigMap to make sure it exists")
		cm = GetK8sObjectWithRetry(ctx, getFunc, "cluster-monitoring-config", metav1.GetOptions{})

		By("unmarshalling the config from the ConfigMap data")
		var configData monitoring.Config
		configDataJSON, err := yaml.YAMLToJSON([]byte(cm.Data["config.yaml"]))
		Expect(err).NotTo(HaveOccurred())

		err = codec.NewDecoderBytes(configDataJSON, &codec.JsonHandle{}).Decode(&configData)
		if err != nil {
			log.Warn(err)
		}

		By("checking config correctness")
		Expect(configData.PrometheusK8s.Retention).To(BeEmpty())
		Expect(configData.PrometheusK8s.VolumeClaimTemplate).To(BeNil())
		Expect(configData.AlertManagerMain.VolumeClaimTemplate).To(BeNil())
	})

	It("must be restored if deleted", func(ctx context.Context) {
		getFunc := clients.Kubernetes.CoreV1().ConfigMaps("openshift-monitoring").Get
		deleteFunc := clients.Kubernetes.CoreV1().ConfigMaps("openshift-monitoring").Delete

		By("waiting for the ConfigMap to make sure it exists")
		GetK8sObjectWithRetry(ctx, getFunc, "cluster-monitoring-config", metav1.GetOptions{})

		By("deleting for the ConfigMap")
		DeleteK8sObjectWithRetry(ctx, deleteFunc, "cluster-monitoring-config", metav1.DeleteOptions{})

		By("waiting for the ConfigMap to make sure it was restored")
		GetK8sObjectWithRetry(ctx, getFunc, "cluster-monitoring-config", metav1.GetOptions{})
	})
})

var _ = Describe("ARO Operator - RBAC", func() {
	It("must restore system:aro-sre ClusterRole if deleted", func(ctx context.Context) {
		getFunc := clients.Kubernetes.RbacV1().ClusterRoles().Get
		deleteFunc := clients.Kubernetes.RbacV1().ClusterRoles().Delete

		By("waiting for the ClusterRole to make sure it exists")
		GetK8sObjectWithRetry(ctx, getFunc, "system:aro-sre", metav1.GetOptions{})

		By("deleting for the ClusterRole")
		DeleteK8sObjectWithRetry(ctx, deleteFunc, "system:aro-sre", metav1.DeleteOptions{})

		By("waiting for the ClusterRole to make sure it was restored")
		GetK8sObjectWithRetry(ctx, getFunc, "system:aro-sre", metav1.GetOptions{})
	})
})

var _ = Describe("ARO Operator - MachineHealthCheck", func() {
	const (
		mhcNamespace = "openshift-machine-api"
		mhcName      = "aro-machinehealthcheck"
	)

	getMachineHealthCheck := func(g Gomega, ctx context.Context) {
		_, err := clients.MachineAPI.MachineV1beta1().MachineHealthChecks(mhcNamespace).Get(ctx, mhcName, metav1.GetOptions{})
		g.Expect(err).ToNot(HaveOccurred())
	}

	It("must be recreated if deleted", func(ctx context.Context) {
		By("deleting the machine health check")
		err := clients.MachineAPI.MachineV1beta1().MachineHealthChecks(mhcNamespace).Delete(ctx, mhcName, metav1.DeleteOptions{})
		Expect(err).NotTo(HaveOccurred())

		By("waiting for the machine health check to be restored")
		Eventually(getMachineHealthCheck).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())
	})
})

var _ = Describe("ARO Operator - Conditions", func() {
	const (
		timeout = 30 * time.Second
	)

	It("must have all the conditions on the cluster resource set to true", func(ctx context.Context) {
		Eventually(func(g Gomega, ctx context.Context) {
			co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred())

			for _, condition := range arov1alpha1.ClusterChecksTypes() {
				g.Expect(conditions.IsTrue(co.Status.Conditions, condition)).To(BeTrue(), "Condition %s", condition)
			}
		}).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())
	})

	It("must have all the conditions on the cluster operator set to the expected values", func(ctx context.Context) {
		Eventually(func(g Gomega, ctx context.Context) {
			co, err := clients.ConfigClient.ConfigV1().ClusterOperators().Get(ctx, "aro", metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred())

			g.Expect(cov1Helpers.IsStatusConditionTrue(co.Status.Conditions, configv1.OperatorAvailable)).To(BeTrue())
			g.Expect(cov1Helpers.IsStatusConditionFalse(co.Status.Conditions, configv1.OperatorProgressing)).To(BeTrue())
			g.Expect(cov1Helpers.IsStatusConditionFalse(co.Status.Conditions, configv1.OperatorDegraded)).To(BeTrue())
		}).WithContext(ctx).WithTimeout(timeout).Should(Succeed())
	})
})

func subnetReconciliationAnnotationExists(annotations map[string]string) bool {
	if annotations == nil {
		return false
	}

	timestamp := annotations[subnetController.AnnotationTimestamp]
	_, err := time.Parse(time.RFC1123, timestamp)
	return err == nil
}

var _ = Describe("ARO Operator - Azure Subnet Reconciler", func() {
	var vnetName, location, resourceGroup string
	var subnetsToReconcile map[string]*string
	var testNSG armnetwork.SecurityGroup

	const nsg = "e2e-nsg"
	const emptyMachineSet = "e2e-test-machineset"

	gatherNetworkInfo := func(ctx context.Context) {
		By("gathering vnet name, resource group, location, and adds master/worker subnets to list to reconcile")
		oc, err := clients.OpenshiftClusters.Get(ctx, vnetResourceGroup, clusterName, nil)
		Expect(err).NotTo(HaveOccurred())
		location = *oc.Location

		vnet, masterSubnet, err := apisubnet.Split((*oc.Properties.MasterProfile.SubnetID))
		Expect(err).NotTo(HaveOccurred())

		_, workerSubnet, err := apisubnet.Split((*oc.Properties.WorkerProfiles[0].SubnetID))
		Expect(err).NotTo(HaveOccurred())

		subnetsToReconcile = map[string]*string{
			masterSubnet: new(""),
			workerSubnet: new(""),
		}

		r, err := azure.ParseResourceID(vnet)
		Expect(err).NotTo(HaveOccurred())
		resourceGroup = r.ResourceGroup
		vnetName = r.ResourceName

		// Store the existing NSGs for the cluster before the test runs, in order to ensure we clean up
		// after the test finishes, success or failure.
		// This is expensive but will prevent flakes.
		By("gathering existing subnet NSGs")
		for subnet := range subnetsToReconcile {
			subnetObject, err := clients.Subnet.Get(ctx, resourceGroup, vnetName, subnet, nil)
			Expect(err).NotTo(HaveOccurred())

			subnetsToReconcile[subnet] = subnetObject.Properties.NetworkSecurityGroup.ID
		}
	}

	cleanUpSubnetNSGs := func(ctx context.Context) {
		By("cleaning up subnet NSGs")
		for subnet := range subnetsToReconcile {
			resp, err := clients.Subnet.Get(ctx, resourceGroup, vnetName, subnet, nil)
			Expect(err).NotTo(HaveOccurred())
			subnetObject := resp.Subnet

			if subnetObject.Properties.NetworkSecurityGroup.ID != subnetsToReconcile[subnet] {
				subnetObject.Properties.NetworkSecurityGroup.ID = subnetsToReconcile[subnet]

				err = clients.Subnet.CreateOrUpdateAndWait(ctx, resourceGroup, vnetName, subnet, subnetObject, nil)
				Expect(err).NotTo(HaveOccurred())
			}
		}
	}

	createE2ENSG := func(ctx context.Context) {
		By("creating an empty test NSG")
		testNSG = armnetwork.SecurityGroup{
			Location:   &location,
			Name:       new(nsg),
			Type:       new("Microsoft.Network/networkSecurityGroups"),
			Properties: &armnetwork.SecurityGroupPropertiesFormat{},
		}
		err := clients.NetworkSecurityGroups.CreateOrUpdateAndWait(ctx, resourceGroup, nsg, testNSG, nil)
		Expect(err).NotTo(HaveOccurred())

		By("getting the freshly created test NSG resource")
		resp, err := clients.NetworkSecurityGroups.Get(ctx, resourceGroup, nsg, nil)
		testNSG = resp.SecurityGroup
		Expect(err).NotTo(HaveOccurred())
	}

	BeforeEach(func(ctx context.Context) {
		// TODO remove this when GA
		By("checking if preconfiguredNSG is enabled")
		co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		if co.Spec.OperatorFlags[operator.AzureSubnetsNsgManaged] == operator.FlagFalse {
			Skip("preconfiguredNSG is enabled, skipping test")
		}
		By("preconfiguredNSG is disabled")

		gatherNetworkInfo(ctx)
		createE2ENSG(ctx)
	})
	AfterEach(func(ctx context.Context) {
		cleanUpSubnetNSGs(ctx)

		By("deleting test NSG")
		err := clients.NetworkSecurityGroups.DeleteAndWait(ctx, resourceGroup, nsg, nil)
		if err != nil {
			log.Warn(err)
		}

		By("deleting test machineset if it still exists")
		err = clients.MachineAPI.MachineV1beta1().MachineSets("openshift-machine-api").Delete(ctx, emptyMachineSet, metav1.DeleteOptions{})
		Expect(err).To(SatisfyAny(
			Not(HaveOccurred()),
			MatchError(kerrors.IsNotFound),
		))
	})

	It("must reconcile list of subnets when NSG is changed", func(ctx context.Context) {
		for subnet := range subnetsToReconcile {
			By(fmt.Sprintf("assigning test NSG to subnet %q", subnet))
			// Gets current subnet NSG and then updates it to testNSG.
			resp, err := clients.Subnet.Get(ctx, resourceGroup, vnetName, subnet, nil)
			Expect(err).NotTo(HaveOccurred())
			subnetObject := resp.Subnet

			subnetObject.Properties.NetworkSecurityGroup = &armnetwork.SecurityGroup{
				ID: testNSG.ID,
			}

			err = clients.Subnet.CreateOrUpdateAndWait(ctx, resourceGroup, vnetName, subnet, subnetObject, nil)
			Expect(err).NotTo(HaveOccurred())
		}

		By("creating an empty MachineSet to force a reconcile")
		Eventually(func(g Gomega, ctx context.Context) {
			machineSets, err := clients.MachineAPI.MachineV1beta1().MachineSets("openshift-machine-api").List(ctx, metav1.ListOptions{})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(machineSets.Items).To(Not(BeEmpty()))

			newMachineSet := machineSets.Items[0].DeepCopy()
			newMachineSet.Status = machinev1beta1.MachineSetStatus{}
			newMachineSet.ObjectMeta = metav1.ObjectMeta{
				Name:        emptyMachineSet,
				Namespace:   "openshift-machine-api",
				Annotations: newMachineSet.ObjectMeta.Annotations,
				Labels:      newMachineSet.ObjectMeta.Labels,
			}
			newMachineSet.Name = emptyMachineSet
			newMachineSet.Spec.Replicas = new(int32(0))

			_, err = clients.MachineAPI.MachineV1beta1().MachineSets("openshift-machine-api").Create(ctx, newMachineSet, metav1.CreateOptions{})
			g.Expect(err).NotTo(HaveOccurred())
		}).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())

		for subnet, correctNSG := range subnetsToReconcile {
			By(fmt.Sprintf("waiting for the subnet %q to be reconciled so it includes the original cluster NSG", subnet))
			Eventually(func(g Gomega, ctx context.Context) {
				s, err := clients.Subnet.Get(ctx, resourceGroup, vnetName, subnet, nil)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(*s.Properties.NetworkSecurityGroup.ID).To(Equal(*correctNSG))
			}).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())

			By("checking that the cluster document annotations have been patched")
			Eventually(func(g Gomega, ctx context.Context) {
				co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(co.Annotations).To(Satisfy(subnetReconciliationAnnotationExists))
				// Using 2 seconds because the cluster doc should be patched very quickly after the subnet itself is patched.
				// The small eventually avoids any unfortunate timing
			}).WithContext(ctx).WithTimeout(time.Second * 2).Should(Succeed())
		}
	})
})

var _ = Describe("ARO Operator - ImageConfig Reconciler", func() {
	const (
		imageConfigFlag  = operator.ImageConfigEnabled
		optionalRegistry = "quay.io"
	)
	var requiredRegistries []string
	var imageConfig *configv1.Image

	sliceEqual := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		sort.Strings(a)
		sort.Strings(b)

		for idx, entry := range b {
			if a[idx] != entry {
				return false
			}
		}
		return true
	}

	// verifyLists generates a closure to be called inside of Eventually.
	// The closure will be called multiple times until it is
	// eventually meets expectations or exceeds timeout.
	verifyLists := func(expectedAllowList, expectedBlockList []string) func(g Gomega, ctx context.Context) {
		return func(g Gomega, ctx context.Context) {
			By("getting the actual Image config state")
			// have to do this because using declaration assignment in following line results in pre-declared imageConfig var not being used
			var err error
			imageConfig, err = clients.ConfigClient.ConfigV1().Images().Get(ctx, "cluster", metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred())

			By("comparing the actual allow and block lists with expected lists")
			g.Expect(sliceEqual(imageConfig.Spec.RegistrySources.AllowedRegistries, expectedAllowList)).To(BeTrue())
			g.Expect(sliceEqual(imageConfig.Spec.RegistrySources.BlockedRegistries, expectedBlockList)).To(BeTrue())
		}
	}

	BeforeEach(func(ctx context.Context) {
		By("checking whether Image config reconciliation is enabled in ARO operator config")
		instance, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())

		if !instance.Spec.OperatorFlags.GetSimpleBoolean(imageConfigFlag) {
			Skip("ImageConfig Controller is not enabled, skipping test")
		}

		By("getting a list of required registries from the ARO operator config")
		requiredRegistries, err = imageController.GetCloudAwareRegistries(instance)
		Expect(err).NotTo(HaveOccurred())

		By("getting the Image config")
		imageConfig, err = clients.ConfigClient.ConfigV1().Images().Get(ctx, "cluster", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
	})

	AfterEach(func(ctx context.Context) {
		By("resetting Image config")
		imageConfig.Spec.RegistrySources.AllowedRegistries = nil
		imageConfig.Spec.RegistrySources.BlockedRegistries = nil

		_, err := clients.ConfigClient.ConfigV1().Images().Update(ctx, imageConfig, metav1.UpdateOptions{})
		Expect(err).NotTo(HaveOccurred())

		By("waiting for the Image config to be reset")
		Eventually(verifyLists(nil, nil)).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())
	})

	It("must set empty allow and block lists in Image config by default", func() {
		allowList := imageConfig.Spec.RegistrySources.AllowedRegistries
		blockList := imageConfig.Spec.RegistrySources.BlockedRegistries

		By("checking that the allow and block lists are empty")
		Expect(allowList).To(BeEmpty())
		Expect(blockList).To(BeEmpty())
	})

	It("must add the ARO service registries to the allow list alongside the customer added registries", func(ctx context.Context) {
		By("adding the test registry to the allow list of the Image config")
		imageConfig.Spec.RegistrySources.AllowedRegistries = append(imageConfig.Spec.RegistrySources.AllowedRegistries, optionalRegistry)
		_, err := clients.ConfigClient.ConfigV1().Images().Update(ctx, imageConfig, metav1.UpdateOptions{})
		Expect(err).NotTo(HaveOccurred())

		By("checking that Image config eventually has ARO service registries and the test registry in the allow list")
		expectedAllowlist := append(requiredRegistries, optionalRegistry)
		Eventually(verifyLists(expectedAllowlist, nil)).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())
	})

	It("must remove ARO service registries from the block lists, but keep customer added registries", func(ctx context.Context) {
		By("adding the test registry and one of the ARO service registry to the block list of the Image config")
		imageConfig.Spec.RegistrySources.BlockedRegistries = append(imageConfig.Spec.RegistrySources.BlockedRegistries, optionalRegistry, requiredRegistries[0])
		_, err := clients.ConfigClient.ConfigV1().Images().Update(ctx, imageConfig, metav1.UpdateOptions{})
		Expect(err).NotTo(HaveOccurred())

		By("checking that Image config eventually doesn't include ARO service registries")
		expectedBlocklist := []string{optionalRegistry}
		Eventually(verifyLists(nil, expectedBlocklist)).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())
	})
})

var _ = Describe("ARO Operator - dnsmasq", func() {
	const (
		timeout = 1 * time.Minute
		polling = 10 * time.Second
	)
	mcpName := "test-aro-custom-mcp"
	mcName := fmt.Sprintf("99-%s-aro-dns", mcpName)

	customMcp := mcv1.MachineConfigPool{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "machineconfiguration.openshift.io/v1",
			Kind:       "MachineConfigPool",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: mcpName,
		},
		Spec: mcv1.MachineConfigPoolSpec{
			// OCP 4.18+ ValidatingAdmissionPolicy requires custom MCPs to inherit from worker pool
			// Using matchExpressions to include both "worker" and custom role
			MachineConfigSelector: &metav1.LabelSelector{
				MatchExpressions: []metav1.LabelSelectorRequirement{
					{
						Key:      "machineconfiguration.openshift.io/role",
						Operator: metav1.LabelSelectorOpIn,
						Values:   []string{"worker", mcpName},
					},
				},
			},
			NodeSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					"node-role.kubernetes.io/" + mcpName: "",
				},
			},
		},
	}

	getMachineConfigNames := func(g Gomega, ctx context.Context) []string {
		machineConfigs, err := clients.MachineConfig.MachineconfigurationV1().MachineConfigs().List(ctx, metav1.ListOptions{})
		g.Expect(err).NotTo(HaveOccurred())
		names := []string{}
		for _, mc := range machineConfigs.Items {
			names = append(names, mc.Name)
		}
		return names
	}

	// cleanupMCPAndWaitForMC deletes the MCP and waits for the associated MachineConfig to be garbage collected
	cleanupMCPAndWaitForMC := func(ctx context.Context) {
		err := clients.MachineConfig.MachineconfigurationV1().MachineConfigPools().Delete(ctx, mcpName, metav1.DeleteOptions{})
		if err != nil && !kerrors.IsNotFound(err) {
			Expect(err).ToNot(HaveOccurred())
		}

		// Wait for the MachineConfig to be fully deleted before proceeding
		Eventually(func(g Gomega, _ctx context.Context) {
			machineConfigs := getMachineConfigNames(g, _ctx)
			g.Expect(machineConfigs).NotTo(ContainElement(mcName))
		}).WithContext(ctx).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
	}

	// resetForceReconciliationFlag ensures the forceReconciliation flag is set to false
	resetForceReconciliationFlag := func(ctx context.Context) {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
			if err != nil {
				return err
			}
			co.Spec.OperatorFlags[operator.ForceReconciliation] = operator.FlagFalse
			_, err = clients.AROClusters.AroV1alpha1().Clusters().Update(ctx, co, metav1.UpdateOptions{})
			return err
		})
		Expect(err).NotTo(HaveOccurred())
	}

	BeforeEach(func(ctx context.Context) {
		cleanupMCPAndWaitForMC(ctx)
	})

	AfterEach(func(ctx context.Context) {
		cleanupMCPAndWaitForMC(ctx)
		resetForceReconciliationFlag(ctx)
	})

	It("must handle the lifetime of the `99-${MCP}-custom-dns MachineConfig for every MachineConfigPool ${MCP}", func(ctx context.Context) {
		By("Create custom MachineConfigPool")
		_, err := clients.MachineConfig.MachineconfigurationV1().MachineConfigPools().Create(ctx, &customMcp, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())

		By("should create an ARO DNS MachineConfig when creating a custom MachineConfigPool")
		Eventually(func(g Gomega, _ctx context.Context) []string {
			return getMachineConfigNames(g, _ctx)
		}).WithContext(ctx).WithTimeout(timeout).WithPolling(polling).
			Should(ContainElement(mcName))

		By("should have the MachineConfig be owned by the Operator")
		customMachineConfig, err := clients.MachineConfig.MachineconfigurationV1().MachineConfigs().Get(ctx, mcName, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(customMachineConfig.ObjectMeta.OwnerReferences[0].Name).To(Equal(mcpName))

		By("should delete the MachineConfig when deleting the custom MachineConfigPool")
		err = clients.MachineConfig.MachineconfigurationV1().MachineConfigPools().Delete(ctx, mcpName, metav1.DeleteOptions{})
		Expect(err).NotTo(HaveOccurred())
		Eventually(func(g Gomega, _ctx context.Context) {
			machineConfigs := getMachineConfigNames(g, _ctx)
			g.Expect(machineConfigs).NotTo(ContainElement(mcName))
		}).WithContext(ctx).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
	})

	It("must respect the forceReconciliation flag and not update MachineConfigs by default", func(ctx context.Context) {
		By("Create custom MachineConfigPool")
		_, err := clients.MachineConfig.MachineconfigurationV1().MachineConfigPools().Create(ctx, &customMcp, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())

		By("should create an ARO DNS MachineConfig when creating a custom MachineConfigPool")
		Eventually(func(g Gomega, _ctx context.Context) []string {
			return getMachineConfigNames(g, _ctx)
		}).WithContext(ctx).WithTimeout(timeout).WithPolling(polling).
			Should(ContainElement(mcName))

		By("updating the MachineConfig, it should not trigger a reconcile")
		err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
			customMachineConfig, err := clients.MachineConfig.MachineconfigurationV1().MachineConfigs().Get(ctx, mcName, metav1.GetOptions{})
			if err != nil {
				return err
			}
			customMachineConfig.Labels["testlabel"] = "testvalue"
			_, err = clients.MachineConfig.MachineconfigurationV1().MachineConfigs().Update(ctx, customMachineConfig, metav1.UpdateOptions{})
			return err
		})
		Expect(err).NotTo(HaveOccurred())

		By("checking the machineconfig labels, we can see if it has reconciled")
		Eventually(func(g Gomega, _ctx context.Context) map[string]string {
			config, err := clients.MachineConfig.MachineconfigurationV1().MachineConfigs().Get(_ctx, mcName, metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred())

			return config.Labels
		}).WithContext(ctx).WithPolling(polling).WithTimeout(timeout).MustPassRepeatedly(3).Should(Equal(map[string]string{
			"machineconfiguration.openshift.io/role": mcpName,
			"testlabel":                              "testvalue",
		}))

		By("updating the forceReconciliation flag, we can force a reconcile")
		err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
			co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
			if err != nil {
				return err
			}
			co.Spec.OperatorFlags[operator.ForceReconciliation] = operator.FlagTrue
			_, err = clients.AROClusters.AroV1alpha1().Clusters().Update(ctx, co, metav1.UpdateOptions{})
			return err
		})
		Expect(err).NotTo(HaveOccurred())

		By("checking the machineconfig labels, we can see if our flag has been removed")
		// Use a longer timeout here - the operator's reconciliation loop may take time to process
		// the forceReconciliation flag change, especially under load
		reconcileTimeout := 3 * time.Minute
		Eventually(func(g Gomega, _ctx context.Context) map[string]string {
			config, err := clients.MachineConfig.MachineconfigurationV1().MachineConfigs().Get(_ctx, mcName, metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred())

			return config.Labels
		}).WithContext(ctx).WithPolling(polling).WithTimeout(reconcileTimeout).Should(Equal(map[string]string{
			"machineconfiguration.openshift.io/role": mcpName,
		}))
	})
})

var _ = Describe("ARO Operator - Guardrails", func() {
	const (
		guardrailsEnabledFlag         = operator.GuardrailsEnabled
		guardrailsDeployManagedFlag   = operator.GuardrailsDeployManaged
		guardrailsNamespace           = "openshift-azure-guardrails"
		gkControllerManagerDeployment = "gatekeeper-controller-manager"
		gkAuditDeployment             = "gatekeeper-audit"
	)

	isGuardrailsEnabled := func(ctx context.Context) bool {
		instance, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		return instance.Spec.OperatorFlags.GetSimpleBoolean(guardrailsEnabledFlag) &&
			instance.Spec.OperatorFlags.GetSimpleBoolean(guardrailsDeployManagedFlag)
	}

	clusterIsAtLeast417 := func(ctx context.Context) bool {
		cv, err := clients.ConfigClient.ConfigV1().ClusterVersions().Get(ctx, "version", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		clusterVer, err := utilversion.GetClusterVersion(cv)
		if err != nil {
			return false
		}
		ver417, _ := utilversion.ParseVersion("4.17.0")
		return !clusterVer.Lt(ver417)
	}

	// --- Pre-4.17 Gatekeeper tests ---

	Context("Gatekeeper (pre-4.17)", func() {
		BeforeEach(func(ctx context.Context) {
			if !isGuardrailsEnabled(ctx) {
				Skip("Guardrails Controller is not enabled")
			}
			if clusterIsAtLeast417(ctx) {
				Skip("Cluster is v4.17+, Gatekeeper is replaced by VAP")
			}
		})

		It("Controller Manager must be restored if deleted", func(ctx context.Context) {
			getFunc := clients.Kubernetes.AppsV1().Deployments(guardrailsNamespace).Get
			deleteFunc := clients.Kubernetes.AppsV1().Deployments(guardrailsNamespace).Delete

			By("waiting for the gatekeeper Controller Manager deployment to be ready")
			GetK8sObjectWithRetry(ctx, getFunc, gkControllerManagerDeployment, metav1.GetOptions{})

			By("deleting the gatekeeper Controller Manager deployment")
			DeleteK8sObjectWithRetry(ctx, deleteFunc, gkControllerManagerDeployment, metav1.DeleteOptions{})

			By("waiting for the gatekeeper Controller Manager deployment to be reconciled")
			GetK8sObjectWithRetry(ctx, getFunc, gkControllerManagerDeployment, metav1.GetOptions{})
		})

		It("Audit must be restored if deleted", func(ctx context.Context) {
			getFunc := clients.Kubernetes.AppsV1().Deployments(guardrailsNamespace).Get
			deleteFunc := clients.Kubernetes.AppsV1().Deployments(guardrailsNamespace).Delete

			By("waiting for the gatekeeper Audit deployment to be ready")
			GetK8sObjectWithRetry(ctx, getFunc, gkAuditDeployment, metav1.GetOptions{})

			By("deleting the gatekeeper Audit deployment")
			DeleteK8sObjectWithRetry(ctx, deleteFunc, gkAuditDeployment, metav1.DeleteOptions{})

			By("waiting for the gatekeeper Audit deployment to be reconciled")
			GetK8sObjectWithRetry(ctx, getFunc, gkAuditDeployment, metav1.GetOptions{})
		})

		It("Gatekeeper constraint must exist when policy is managed", func(ctx context.Context) {
			templateObj := &unstructured.Unstructured{}
			templateObj.SetAPIVersion("constraints.gatekeeper.sh/v1beta1")
			templateObj.SetKind("ARODenyLabels")

			constraintClient, err := clients.Dynamic.GetClient(templateObj)
			Expect(err).NotTo(HaveOccurred())

			By("verifying aro-machines-deny constraint exists")
			Eventually(func(g Gomega, ctx context.Context) {
				obj, err := constraintClient.Get(ctx, "aro-machines-deny", metav1.GetOptions{})
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(obj.GetName()).To(Equal("aro-machines-deny"))
			}).WithContext(ctx).WithTimeout(5 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())
		})
	})

	// --- 4.17+ VAP tests ---

	Context("Mandatory OpenShift major-version VAP (v4.17+)", func() {
		const (
			policyName  = "aro-cluster-version-major-upgrade-deny"
			bindingName = "aro-cluster-version-major-upgrade-deny-binding"
		)

		BeforeEach(func(ctx context.Context) {
			if !clusterIsAtLeast417(ctx) {
				Skip("Cluster is pre-4.17 and does not support VAP")
			}
		})

		It("must deny an OpenShift 4 to OpenShift 5 upgrade", func(ctx context.Context) {
			vapObj := &unstructured.Unstructured{}
			vapObj.SetAPIVersion("admissionregistration.k8s.io/v1")
			vapObj.SetKind("ValidatingAdmissionPolicy")
			vapClient, err := clients.Dynamic.GetClient(vapObj)
			Expect(err).NotTo(HaveOccurred())

			bindingObj := &unstructured.Unstructured{}
			bindingObj.SetAPIVersion("admissionregistration.k8s.io/v1")
			bindingObj.SetKind("ValidatingAdmissionPolicyBinding")
			bindingClient, err := clients.Dynamic.GetClient(bindingObj)
			Expect(err).NotTo(HaveOccurred())

			By("waiting for the mandatory policy and binding")
			Eventually(func(g Gomega, ctx context.Context) {
				_, err := vapClient.Get(ctx, policyName, metav1.GetOptions{})
				g.Expect(err).NotTo(HaveOccurred())

				_, err = bindingClient.Get(ctx, bindingName, metav1.GetOptions{})
				g.Expect(err).NotTo(HaveOccurred())
			}).WithContext(ctx).WithTimeout(5 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())

			By("attempting a dry-run update to OpenShift 5")
			Eventually(func(g Gomega, ctx context.Context) {
				cv, err := clients.ConfigClient.ConfigV1().ClusterVersions().Get(ctx, "version", metav1.GetOptions{})
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(cv.Status.Desired.Version).To(HavePrefix("4."))

				cv.Spec.DesiredUpdate = &configv1.Update{Version: "5.0.0"}
				_, err = clients.ConfigClient.ConfigV1().ClusterVersions().Update(ctx, cv, metav1.UpdateOptions{
					DryRun: []string{metav1.DryRunAll},
				})
				g.Expect(err).To(HaveOccurred())
				g.Expect(err.Error()).To(ContainSubstring(policyName))
				g.Expect(err.Error()).To(ContainSubstring("Upgrading from OpenShift 4 to OpenShift 5 is not allowed"))
			}).WithContext(ctx).WithTimeout(1 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())
		})
	})

	Context("ValidatingAdmissionPolicy (v4.17+)", func() {
		var vapClient func(ctx context.Context, name string, options metav1.GetOptions) (*unstructured.Unstructured, error)
		var vapCreate func(ctx context.Context, obj *unstructured.Unstructured, options metav1.CreateOptions) (*unstructured.Unstructured, error)
		var vapDelete func(ctx context.Context, name string, options metav1.DeleteOptions) error
		var vapBindingClient func(ctx context.Context, name string, options metav1.GetOptions) (*unstructured.Unstructured, error)
		var vapBindingCreate func(ctx context.Context, obj *unstructured.Unstructured, options metav1.CreateOptions) (*unstructured.Unstructured, error)
		var vapBindingDelete func(ctx context.Context, name string, options metav1.DeleteOptions) error

		BeforeEach(func(ctx context.Context) {
			if !isGuardrailsEnabled(ctx) {
				Skip("Guardrails Controller is not enabled")
			}
			if !clusterIsAtLeast417(ctx) {
				Skip("Cluster is pre-4.17, using Gatekeeper instead of VAP")
			}

			vapObj := &unstructured.Unstructured{}
			vapObj.SetAPIVersion("admissionregistration.k8s.io/v1")
			vapObj.SetKind("ValidatingAdmissionPolicy")
			vc, err := clients.Dynamic.GetClient(vapObj)
			Expect(err).NotTo(HaveOccurred())
			vapClient = vc.Get
			vapCreate = vc.Create
			vapDelete = vc.Delete

			bindingObj := &unstructured.Unstructured{}
			bindingObj.SetAPIVersion("admissionregistration.k8s.io/v1")
			bindingObj.SetKind("ValidatingAdmissionPolicyBinding")
			bc, err := clients.Dynamic.GetClient(bindingObj)
			Expect(err).NotTo(HaveOccurred())
			vapBindingClient = bc.Get
			vapBindingCreate = bc.Create
			vapBindingDelete = bc.Delete
		})

		It("should have all expected VAP policies created", func(ctx context.Context) {
			expectedPolicies := []string{
				"aro-cluster-version-major-upgrade-deny",
				"aro-machines-deny",
				"aro-machine-config-deny",
				"aro-privileged-namespace-deny",
			}

			for _, name := range expectedPolicies {
				By(fmt.Sprintf("verifying ValidatingAdmissionPolicy %s exists", name))
				Eventually(func(g Gomega, ctx context.Context) {
					obj, err := vapClient(ctx, name, metav1.GetOptions{})
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(obj.GetName()).To(Equal(name))
				}).WithContext(ctx).WithTimeout(5 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())
			}
		})

		It("should have all expected VAP bindings created", func(ctx context.Context) {
			expectedBindings := []string{
				"aro-cluster-version-major-upgrade-deny-binding",
				"aro-machines-deny-binding",
				"aro-machine-config-deny-binding",
				"aro-privileged-namespace-deny-binding",
			}

			for _, name := range expectedBindings {
				By(fmt.Sprintf("verifying ValidatingAdmissionPolicyBinding %s exists", name))
				Eventually(func(g Gomega, ctx context.Context) {
					obj, err := vapBindingClient(ctx, name, metav1.GetOptions{})
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(obj.GetName()).To(Equal(name))
				}).WithContext(ctx).WithTimeout(5 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())
			}
		})

		It("should immediately recreate deleted mandatory VAP resources", func(ctx context.Context) {
			resources := []struct {
				name   string
				get    func(context.Context, string, metav1.GetOptions) (*unstructured.Unstructured, error)
				create func(context.Context, *unstructured.Unstructured, metav1.CreateOptions) (*unstructured.Unstructured, error)
				delete func(context.Context, string, metav1.DeleteOptions) error
			}{
				{
					name:   "aro-cluster-version-major-upgrade-deny",
					get:    vapClient,
					create: vapCreate,
					delete: vapDelete,
				},
				{
					name:   "aro-cluster-version-major-upgrade-deny-binding",
					get:    vapBindingClient,
					create: vapBindingCreate,
					delete: vapBindingDelete,
				},
			}

			for _, resource := range resources {
				original, err := resource.get(ctx, resource.name, metav1.GetOptions{})
				Expect(err).NotTo(HaveOccurred())

				DeferCleanup(func(ctx context.Context) {
					_, err := resource.get(ctx, resource.name, metav1.GetOptions{})
					if !kerrors.IsNotFound(err) {
						Expect(err).NotTo(HaveOccurred())
						return
					}

					for _, field := range []string{"creationTimestamp", "generation", "managedFields", "resourceVersion", "uid"} {
						unstructured.RemoveNestedField(original.Object, "metadata", field)
					}
					_, err = resource.create(ctx, original, metav1.CreateOptions{})
					Expect(err).NotTo(HaveOccurred())
				})

				By(fmt.Sprintf("deleting mandatory VAP resource %s", resource.name))
				Expect(resource.delete(ctx, resource.name, metav1.DeleteOptions{})).To(Succeed())

				By(fmt.Sprintf("waiting for mandatory VAP resource %s to be recreated", resource.name))
				Eventually(func(g Gomega, ctx context.Context) {
					obj, err := resource.get(ctx, resource.name, metav1.GetOptions{})
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(obj.GetName()).To(Equal(resource.name))
				}).WithContext(ctx).WithTimeout(1 * time.Minute).WithPolling(1 * time.Second).Should(Succeed())
			}
		})

		It("should remove and recreate VAP policy when toggled via operator flags", func(ctx context.Context) {
			policyName := "aro-machines-deny"
			bindingName := "aro-machines-deny-binding"

			By("verifying the VAP policy exists before disabling")
			Eventually(func(g Gomega, ctx context.Context) {
				_, err := vapClient(ctx, policyName, metav1.GetOptions{})
				g.Expect(err).NotTo(HaveOccurred())
			}).WithContext(ctx).WithTimeout(5 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())

			By("disabling the aro-machines-deny policy via operator flag")
			patchPayload := []byte(`[{"op": "replace", "path": "/spec/operatorflags/aro.guardrails.policies.aro-machines-deny.managed", "value": "false"}]`)
			_, err := clients.AROClusters.AroV1alpha1().Clusters().Patch(ctx, "cluster", types.JSONPatchType, patchPayload, metav1.PatchOptions{})
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func(ctx context.Context) {
				revert := []byte(`[{"op": "replace", "path": "/spec/operatorflags/aro.guardrails.policies.aro-machines-deny.managed", "value": "true"}]`)
				_, err := clients.AROClusters.AroV1alpha1().Clusters().Patch(ctx, "cluster", types.JSONPatchType, revert, metav1.PatchOptions{})
				Expect(err).NotTo(HaveOccurred())
			})

			By("waiting for the VAP policy to be removed")
			Eventually(func(g Gomega, ctx context.Context) {
				_, err := vapClient(ctx, policyName, metav1.GetOptions{})
				g.Expect(err).To(HaveOccurred())
				g.Expect(kerrors.IsNotFound(err)).To(BeTrue())
			}).WithContext(ctx).WithTimeout(5 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())

			By("waiting for the VAP binding to be removed")
			Eventually(func(g Gomega, ctx context.Context) {
				_, err := vapBindingClient(ctx, bindingName, metav1.GetOptions{})
				g.Expect(err).To(HaveOccurred())
				g.Expect(kerrors.IsNotFound(err)).To(BeTrue())
			}).WithContext(ctx).WithTimeout(5 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())

			By("re-enabling the aro-machines-deny policy via operator flag")
			reEnable := []byte(`[{"op": "replace", "path": "/spec/operatorflags/aro.guardrails.policies.aro-machines-deny.managed", "value": "true"}]`)
			_, err = clients.AROClusters.AroV1alpha1().Clusters().Patch(ctx, "cluster", types.JSONPatchType, reEnable, metav1.PatchOptions{})
			Expect(err).NotTo(HaveOccurred())

			By("waiting for the VAP policy to be recreated")
			Eventually(func(g Gomega, ctx context.Context) {
				obj, err := vapClient(ctx, policyName, metav1.GetOptions{})
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(obj.GetName()).To(Equal(policyName))
			}).WithContext(ctx).WithTimeout(5 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())

			By("waiting for the VAP binding to be recreated")
			Eventually(func(g Gomega, ctx context.Context) {
				obj, err := vapBindingClient(ctx, bindingName, metav1.GetOptions{})
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(obj.GetName()).To(Equal(bindingName))
			}).WithContext(ctx).WithTimeout(5 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())
		})
	})
})

var _ = Describe("ARO Operator - Cloud Provider Config ConfigMap", func() {
	const (
		cpcControllerEnabled = operator.CloudProviderConfigEnabled
	)

	It("must have disableOutboundSNAT set to true", func(ctx context.Context) {
		By("checking whether CloudProviderConfig reconciliation is enabled in ARO operator config")
		instance, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())

		if !instance.Spec.OperatorFlags.GetSimpleBoolean(cpcControllerEnabled) {
			Skip("CloudProviderConfig Controller is not enabled, skipping test")
		}

		By("waiting for the ConfigMap to make sure it exists")
		getFunc := clients.Kubernetes.CoreV1().ConfigMaps("openshift-config").Get
		cm := GetK8sObjectWithRetry(ctx, getFunc, "cloud-provider-config", metav1.GetOptions{})

		By("waiting for disableOutboundSNAT to be true")
		Eventually(func(g Gomega, ctx context.Context) {
			disableOutboundSNAT, err := cpcController.GetDisableOutboundSNAT(cm.Data["config"])
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(disableOutboundSNAT).To(BeTrue())
		}).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())
	})
})

var _ = Describe("ARO Operator - Control Plane MachineSets", func() {
	const (
		cpmsEnabled = operator.CPMSEnabled
	)

	getCpmsOrNil := func(ctx context.Context, name string, options metav1.GetOptions) (*machinev1.ControlPlaneMachineSet, error) {
		cpms, err := clients.MachineAPI.MachineV1().ControlPlaneMachineSets("openshift-machine-api").Get(ctx, name, options)
		if err != nil && !kerrors.IsNotFound(err) {
			return nil, err
		}
		return cpms, nil
	}

	BeforeEach(func(ctx context.Context) {
		if err := discovery.ServerSupportsVersion(clients.Kubernetes.Discovery(), machinev1.GroupVersion); err != nil {
			Skip("Cluster does not support machinev1 API, CPMS controller not present")
		}
	})

	It("should ensure CPMS is Inactive", func(ctx context.Context) {
		By("checking whether CPMS is disabled in ARO operator config")
		instance, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())

		if instance.Spec.OperatorFlags.GetSimpleBoolean(cpmsEnabled) {
			Skip("CPMS is enabled (controller disabled), skipping test")
		}

		By("checking whether CPMS is set to Inactive")

		cpms := GetK8sObjectWithRetry(ctx, getCpmsOrNil, "cluster", metav1.GetOptions{})
		Expect(cpms).To(Or(
			BeNil(),
			HaveField("Spec.State", Equal(machinev1.ControlPlaneMachineSetStateInactive)),
		))

		if cpms != nil {
			By("ensuring CPMS is reset to Inactive if enabled")
			cpms.Spec.State = machinev1.ControlPlaneMachineSetStateActive
			Eventually(func(g Gomega, ctx context.Context) {
				_, err := clients.MachineAPI.MachineV1().ControlPlaneMachineSets("openshift-machine-api").Update(ctx, cpms, metav1.UpdateOptions{})
				g.Expect(err).NotTo(HaveOccurred())
			}).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())

			Eventually(func(g Gomega, ctx context.Context) {
				cpms := GetK8sObjectWithRetry(ctx, getCpmsOrNil, "cluster", metav1.GetOptions{})
				g.Expect(cpms).To(HaveField("Spec.State", Equal(machinev1.ControlPlaneMachineSetStateInactive)))
			}).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())
		}
	})
})

var _ = Describe("ARO Operator - Storage Accounts", func() {
	It("must not reconcile storage account service endpoints on MIWI clusters", func(ctx context.Context) {
		if !isMiwi {
			Skip("This test is only relevant for workload identity clusters")
		}

		By("verifying that the StorageAccounts controller is disabled")
		cluster, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(cluster.Spec.OperatorFlags[operator.StorageAccountsEnabled]).To(Equal(operator.FlagFalse))

		By("getting the cluster subnets")
		oc, err := clients.OpenshiftClusters.Get(ctx, vnetResourceGroup, clusterName, nil)
		Expect(err).NotTo(HaveOccurred())
		ocpSubnets := clusterSubnets(oc.OpenShiftCluster)
		Expect(ocpSubnets).NotTo(BeEmpty())

		testSubnetID := ocpSubnets[0]
		vnetID, subnetName, err := apisubnet.Split(testSubnetID)
		Expect(err).NotTo(HaveOccurred())
		vnetR, err := azure.ParseResourceID(vnetID)
		Expect(err).NotTo(HaveOccurred())

		By("ensuring the test subnet has a Microsoft.Storage service endpoint")
		resp, err := clients.Subnet.Get(ctx, vnetResourceGroup, vnetR.ResourceName, subnetName, nil)
		Expect(err).NotTo(HaveOccurred())
		subnet := resp.Subnet

		addedServiceEndpoint := false
		hasStorageEndpoint := false
		if subnet.Properties != nil && subnet.Properties.ServiceEndpoints != nil {
			for _, se := range subnet.Properties.ServiceEndpoints {
				if se.Service != nil && *se.Service == "Microsoft.Storage" {
					hasStorageEndpoint = true
					break
				}
			}
		}

		if !hasStorageEndpoint {
			if subnet.Properties == nil {
				subnet.Properties = &armnetwork.SubnetPropertiesFormat{}
			}
			if subnet.Properties.ServiceEndpoints == nil {
				subnet.Properties.ServiceEndpoints = []*armnetwork.ServiceEndpointPropertiesFormat{}
			}
			subnet.Properties.ServiceEndpoints = append(subnet.Properties.ServiceEndpoints, &armnetwork.ServiceEndpointPropertiesFormat{
				Service:   new("Microsoft.Storage"),
				Locations: []*string{new("*")},
			})
			err = clients.Subnet.CreateOrUpdateAndWait(ctx, vnetResourceGroup, vnetR.ResourceName, subnetName, subnet, nil)
			Expect(err).NotTo(HaveOccurred())
			addedServiceEndpoint = true
		}

		DeferCleanup(func(ctx context.Context) {
			if !addedServiceEndpoint {
				return
			}
			By("removing the Microsoft.Storage service endpoint added during the test")
			resp, err := clients.Subnet.Get(ctx, vnetResourceGroup, vnetR.ResourceName, subnetName, nil)
			if err != nil {
				log.Warnf("failed to get subnet for cleanup: %v", err)
				return
			}
			s := resp.Subnet
			if s.Properties != nil {
				filtered := []*armnetwork.ServiceEndpointPropertiesFormat{}
				for _, se := range s.Properties.ServiceEndpoints {
					if se.Service == nil || *se.Service != "Microsoft.Storage" {
						filtered = append(filtered, se)
					}
				}
				s.Properties.ServiceEndpoints = filtered
			}
			err = clients.Subnet.CreateOrUpdateAndWait(ctx, vnetResourceGroup, vnetR.ResourceName, subnetName, s, nil)
			if err != nil {
				log.Warnf("failed to remove service endpoint during cleanup: %v", err)
			}
		})

		By("recording the current storage account vnet rules")
		rgName := stringutils.LastTokenByte(cluster.Spec.ClusterResourceGroupID, '/')
		storageAccountName := "cluster" + cluster.Spec.StorageSuffix

		snapshotVNetRules := func(ctx context.Context) []string {
			account, err := clients.Storage.GetProperties(ctx, rgName, storageAccountName, "")
			Expect(err).NotTo(HaveOccurred())

			rules := []string{}
			if account.AccountProperties != nil && account.NetworkRuleSet != nil && account.NetworkRuleSet.VirtualNetworkRules != nil {
				for _, rule := range *account.NetworkRuleSet.VirtualNetworkRules {
					if rule.Action == mgmtstorage.ActionAllow && rule.VirtualNetworkResourceID != nil {
						rules = append(rules, strings.ToLower(*rule.VirtualNetworkResourceID))
					}
				}
			}
			sort.Strings(rules)
			return rules
		}

		originalRules := snapshotVNetRules(ctx)

		By("triggering a reconcile by updating an unrelated operator flag on the ARO Cluster CR")
		err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
			co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
			if err != nil {
				return err
			}
			if co.Spec.OperatorFlags[operator.CheckerEnabled] == operator.FlagTrue {
				co.Spec.OperatorFlags[operator.CheckerEnabled] = operator.FlagFalse
			} else {
				co.Spec.OperatorFlags[operator.CheckerEnabled] = operator.FlagTrue
			}
			_, err = clients.AROClusters.AroV1alpha1().Clusters().Update(ctx, co, metav1.UpdateOptions{})
			return err
		})
		Expect(err).NotTo(HaveOccurred())

		DeferCleanup(func(ctx context.Context) {
			By("restoring the checker flag to its default value")
			err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				co, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
				if err != nil {
					return err
				}
				co.Spec.OperatorFlags[operator.CheckerEnabled] = operator.FlagTrue
				_, err = clients.AROClusters.AroV1alpha1().Clusters().Update(ctx, co, metav1.UpdateOptions{})
				return err
			})
			if err != nil {
				log.Warnf("failed to restore checker flag: %v", err)
			}
		})

		By("verifying the storage account vnet rules are not modified by the controller")
		Consistently(func(g Gomega, ctx context.Context) {
			currentRules := snapshotVNetRules(ctx)
			g.Expect(currentRules).To(Equal(originalRules))
		}).WithContext(ctx).WithTimeout(1 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())

		By("verifying no storage account reconciliation errors appear in operator logs")
		pods := ListK8sObjectWithRetry(ctx, clients.Kubernetes.CoreV1().Pods(aroOperatorNamespace).List, metav1.ListOptions{})
		for _, pod := range pods.Items {
			body, err := clients.Kubernetes.CoreV1().Pods(aroOperatorNamespace).GetLogs(pod.Name, &corev1.PodLogOptions{SinceSeconds: new(int64(120))}).DoRaw(ctx)
			Expect(err).NotTo(HaveOccurred())

			for _, line := range strings.Split(string(body), "\n") {
				if strings.Contains(strings.ToLower(line), "storageaccounts") {
					Expect(line).NotTo(ContainSubstring("level=error"))
				}
			}
		}
	})
})

var _ = Describe("ARO Operator - etchosts", func() {
	const (
		etchostsEnabled     = operator.EtcHostsEnabled
		etchostsManaged     = operator.EtcHostsManaged
		forceReconciliation = operator.ForceReconciliation
	)

	It("must have etchosts machineconfigs", func(ctx context.Context) {
		By("checking whether EtcHosts reconciliation is enabled in ARO operator config")
		instance, err := clients.AROClusters.AroV1alpha1().Clusters().Get(ctx, "cluster", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())

		if !instance.Spec.OperatorFlags.GetSimpleBoolean(etchostsEnabled) {
			Skip("EtcHosts Controller is not enabled, skipping test")
		}

		if instance.Spec.OperatorFlags.GetSimpleBoolean(etchostsManaged) && instance.Spec.OperatorFlags.GetSimpleBoolean(forceReconciliation) {
			By("waiting for the etchosts machineconfigs to exist")
			Eventually(func(g Gomega, ctx context.Context) {
				getFunc := clients.MachineConfig.MachineconfigurationV1().MachineConfigs().Get
				_ = GetK8sObjectWithRetry(ctx, getFunc, "99-master-aro-etc-hosts-gateway-domains", metav1.GetOptions{})
				_ = GetK8sObjectWithRetry(ctx, getFunc, "99-worker-aro-etc-hosts-gateway-domains", metav1.GetOptions{})
			}).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).Should(Succeed())
		}

		if !instance.Spec.OperatorFlags.GetSimpleBoolean(etchostsManaged) && instance.Spec.OperatorFlags.GetSimpleBoolean(forceReconciliation) {
			getMachineConfigNames := func(g Gomega, ctx context.Context) []string {
				machineConfigs, err := clients.MachineConfig.MachineconfigurationV1().MachineConfigs().List(ctx, metav1.ListOptions{})
				g.Expect(err).NotTo(HaveOccurred())
				names := []string{}
				for _, mc := range machineConfigs.Items {
					names = append(names, mc.Name)
				}
				return names
			}
			By("waiting for the etchosts machineconfigs to not exist")
			Eventually(func(g Gomega, _ctx context.Context) {
				machineConfigs := getMachineConfigNames(g, _ctx)
				g.Expect(machineConfigs).NotTo(ContainElement("99-master-aro-etc-hosts-gateway-domains"))
				g.Expect(machineConfigs).NotTo(ContainElement("99-worker-aro-etc-hosts-gateway-domains"))
			}).WithContext(ctx).WithTimeout(DefaultEventuallyTimeout).WithPolling(PollingInterval).Should(Succeed())
		}
	})
})
