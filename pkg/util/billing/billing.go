package billing

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"net/http"

	"github.com/sirupsen/logrus"

	"github.com/Azure/ARO-RP/pkg/api"
	"github.com/Azure/ARO-RP/pkg/database"
	"github.com/Azure/ARO-RP/pkg/database/cosmosdb"
	"github.com/Azure/ARO-RP/pkg/env"
	utillog "github.com/Azure/ARO-RP/pkg/util/log"
)

type Manager interface {
	Ensure(context.Context, *api.OpenShiftClusterDocument, *api.SubscriptionDocument) error
	Delete(context.Context, *api.OpenShiftClusterDocument) error
}

type manager struct {
	billingClient cosmosdb.BillingDocumentClient
	log           *logrus.Entry
}

func NewManager(env env.Interface, billing cosmosdb.BillingDocumentClient, sub database.Subscriptions, log *logrus.Entry) (Manager, error) {
	return &manager{
		billingClient: billing,
		log:           log,
	}, nil
}

func (m *manager) logForDoc(doc *api.OpenShiftClusterDocument) *logrus.Entry {
	infraID := ""
	if doc.OpenShiftCluster != nil {
		infraID = doc.OpenShiftCluster.Properties.InfraID
	}

	return m.log.WithFields(logrus.Fields{
		"resource_id":               utillog.Sanitize(doc.Key),
		"billing_id":                doc.ID,
		"cluster_resource_group_id": utillog.Sanitize(doc.ClusterResourceGroupIDKey),
		"infra_id":                  infraID,
	})
}

func (m *manager) Ensure(ctx context.Context, doc *api.OpenShiftClusterDocument, sub *api.SubscriptionDocument) error {
	log := m.logForDoc(doc)
	// Reuse the cluster document ID as both the billing document ID and partition key.
	// The setCreationBillingTimeStamp pre-trigger sets billing.creationTime during
	// the database write, tying the billing start time to creation of the persisted record.
	_, err := m.billingClient.Create(ctx, doc.ID, &api.BillingDocument{
		ID:                        doc.ID,
		Key:                       doc.Key,
		ClusterResourceGroupIDKey: doc.ClusterResourceGroupIDKey,
		InfraID:                   doc.OpenShiftCluster.Properties.InfraID,
		Billing: &api.Billing{
			TenantID: sub.Subscription.Properties.TenantID,
			Location: doc.OpenShiftCluster.Location,
		},
	}, &cosmosdb.Options{PreTriggers: []string{"setCreationBillingTimeStamp"}})
	if err, ok := err.(*cosmosdb.Error); ok &&
		err.StatusCode == http.StatusConflict {
		// Repeated provisioning must preserve the original start time and billing progress.
		log.Print("billing record already present in DB")
		return nil
	}
	if err != nil {
		return err
	}

	log.Print("billing record created in DB")
	return nil
}

// Delete retains the billing record so outstanding usage can be processed after cluster deletion.
func (m *manager) Delete(ctx context.Context, clusterDoc *api.OpenShiftClusterDocument) error {
	log := m.logForDoc(clusterDoc)
	// Concurrent billing progress does not invalidate cluster deletion. Reread on
	// conflict to preserve that progress.
	err := cosmosdb.RetryOnPreconditionFailed(ctx, func(ctx context.Context) error {
		// Billing records use the cluster document ID as both their ID and partition key.
		billingDoc, err := m.billingClient.Get(ctx, clusterDoc.ID, clusterDoc.ID, nil)
		if err != nil {
			return err
		}
		// The setDeletionBillingTimeStamp pre-trigger sets billing.deletionTime using
		// Cosmos's server time only if unset, so retries preserve the original billing end time.
		_, err = m.billingClient.Replace(ctx, billingDoc.ID, billingDoc, &cosmosdb.Options{
			PreTriggers: []string{"setDeletionBillingTimeStamp"},
			NoETag:      false,
		})
		return err
	})
	if cosmosdb.IsErrorStatusCode(err, http.StatusNotFound) {
		log.Print("billing record not found, nothing to mark for deletion")
		return nil
	}
	if err != nil {
		log.WithError(err).Error("failed to mark billing record for deletion")
		return err
	}

	log.Print("billing record marked for deletion")
	return nil
}
