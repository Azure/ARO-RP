package database

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Azure/ARO-RP/pkg/api"
	"github.com/Azure/ARO-RP/pkg/database/cosmosdb"
	"github.com/Azure/ARO-RP/pkg/util/uuid"
)

const (
	manifestPendingFragment           = `doc.maintenanceManifest.state IN ("Pending")`
	manifestExpiryFragment            = "(doc.leaseExpires ?? 0) < GetCurrentTimestamp() / 1000"
	manifestFetchOnlyRunAfterFragment = "doc.maintenanceManifest.runAfter < GetCurrentTimestamp() / 1000"

	// scheduler queries
	// fetch all future manifests up to a look forward point
	manifestFetchOnlyRunAfterInFutureFragment = `doc.maintenanceManifest.runAfter > GetCurrentTimestamp() / 1000`
	manifestFetchOnlyByScheduleID             = `doc.maintenanceManifest.createdBySchedule = @scheduleID`

	MaintenanceManifestDequeueQueryForCluster         = "SELECT * FROM MaintenanceManifests doc WHERE " + manifestPendingFragment + " AND doc.clusterResourceID = @clusterResourceID AND " + manifestExpiryFragment + " AND " + manifestFetchOnlyRunAfterFragment
	MaintenanceManifestClustersWithRunnableTasksQuery = "SELECT doc.clusterResourceID FROM MaintenanceManifests doc WHERE " + manifestPendingFragment + " AND " + manifestExpiryFragment + " AND " + manifestFetchOnlyRunAfterFragment + " GROUP BY doc.clusterResourceID "
	MaintenanceManifestQueryForCluster                = "SELECT * FROM MaintenanceManifests doc WHERE doc.clusterResourceID = @clusterResourceID"
	MaintenanceManifestQueueOverallQuery              = "SELECT * FROM MaintenanceManifests doc WHERE " + manifestPendingFragment + " AND " + manifestExpiryFragment
	MaintenanceManifestQueueLengthQuery               = "SELECT VALUE COUNT(1) FROM MaintenanceManifests doc WHERE " + manifestPendingFragment + " AND " + manifestExpiryFragment + " AND " + manifestFetchOnlyRunAfterFragment

	MaintenanceManifestGetFutureForScheduleIDAndCluster = MaintenanceManifestQueryForCluster + " AND " + manifestPendingFragment + " AND " + manifestFetchOnlyByScheduleID + " AND " + manifestFetchOnlyRunAfterInFutureFragment
	MaintenanceManifestGetFutureForScheduleID           = "SELECT * FROM MaintenanceManifests doc WHERE " + manifestPendingFragment + " AND " + manifestFetchOnlyByScheduleID + " AND " + manifestFetchOnlyRunAfterInFutureFragment
)

// List API time filters. Query text is fixed so fake Cosmos handlers can match exactly.
// Parameter.Value is a string in this client, so StringToNumber is required for numeric compare.
// Pending/InProgress manifests are always included so fleet cancellation never misses a live task.
var manifestActiveStateFragment = fmt.Sprintf(`doc.maintenanceManifest.state IN (%q, %q)`, api.MaintenanceManifestStatePending, api.MaintenanceManifestStateInProgress)

var MaintenanceManifestQueryForClusterAfter = MaintenanceManifestQueryForCluster +
	" AND (" + manifestActiveStateFragment + " OR doc.maintenanceManifest.runAfter >= StringToNumber(@after))"

var MaintenanceManifestQueryForClusterAfterBefore = MaintenanceManifestQueryForCluster +
	" AND (" + manifestActiveStateFragment + " OR (doc.maintenanceManifest.runAfter >= StringToNumber(@after) AND doc.maintenanceManifest.runAfter <= StringToNumber(@before)))"

// MaintenanceManifestListOptions controls time filtering for cluster manifest list queries.
// After is required (the list handler defaults it to now-30d when the client omits after/before).
type MaintenanceManifestListOptions struct {
	After  int64  // inclusive lower bound on runAfter
	Before *int64 // optional inclusive upper bound on runAfter
}

type MaintenanceManifestDocumentMutator func(*api.MaintenanceManifestDocument) error

type maintenanceManifests struct {
	c             cosmosdb.MaintenanceManifestDocumentClient
	collc         cosmosdb.CollectionClient
	uuid          string
	uuidGenerator uuid.Generator
}

type MaintenanceManifests interface {
	Create(context.Context, *api.MaintenanceManifestDocument) (*api.MaintenanceManifestDocument, error)
	GetByClusterResourceID(ctx context.Context, clusterResourceID string, continuation string, opts MaintenanceManifestListOptions) (cosmosdb.MaintenanceManifestDocumentIterator, error)
	GetClustersWithRunnableTasks(ctx context.Context) ([]string, error)
	GetQueuedByClusterResourceID(ctx context.Context, clusterResourceID string, continuation string) (cosmosdb.MaintenanceManifestDocumentIterator, error)
	GetFutureTasksForScheduleID(ctx context.Context, scheduleID string, continuation string) cosmosdb.MaintenanceManifestDocumentIterator
	GetFutureTasksForClusterAndScheduleID(ctx context.Context, clusterResourceID string, scheduleID string, continuation string) (cosmosdb.MaintenanceManifestDocumentIterator, error)

	Patch(context.Context, string, string, MaintenanceManifestDocumentMutator) (*api.MaintenanceManifestDocument, error)
	PatchWithLease(context.Context, string, string, MaintenanceManifestDocumentMutator) (*api.MaintenanceManifestDocument, error)
	Lease(ctx context.Context, clusterResourceID string, id string) (*api.MaintenanceManifestDocument, error)
	EndLease(context.Context, string, string, api.MaintenanceManifestState, *string) (*api.MaintenanceManifestDocument, error)
	Get(context.Context, string, string) (*api.MaintenanceManifestDocument, error)
	Delete(context.Context, string, string) error
	QueueLength(context.Context) (int, error)
	Queued(ctx context.Context, continuation string) (cosmosdb.MaintenanceManifestDocumentIterator, error)

	NewUUID() string
}

func NewMaintenanceManifests(ctx context.Context, dbc cosmosdb.DatabaseClient, dbName string) (MaintenanceManifests, error) {
	collc := cosmosdb.NewCollectionClient(dbc, dbName)

	documentClient := cosmosdb.NewMaintenanceManifestDocumentClient(collc, collMaintenanceManifests)
	return NewMaintenanceManifestsWithProvidedClient(documentClient, collc, uuid.DefaultGenerator.Generate(), uuid.DefaultGenerator), nil
}

func NewMaintenanceManifestsWithProvidedClient(client cosmosdb.MaintenanceManifestDocumentClient, collectionClient cosmosdb.CollectionClient, uuid string, uuidGenerator uuid.Generator) MaintenanceManifests {
	return &maintenanceManifests{
		c:             client,
		uuid:          uuid,
		collc:         collectionClient,
		uuidGenerator: uuidGenerator,
	}
}

func (c *maintenanceManifests) NewUUID() string {
	return c.uuidGenerator.Generate()
}

func (c *maintenanceManifests) Create(ctx context.Context, doc *api.MaintenanceManifestDocument) (*api.MaintenanceManifestDocument, error) {
	if doc.ID != strings.ToLower(doc.ID) {
		return nil, fmt.Errorf("id %q is not lower case", doc.ID)
	}

	doc, err := c.c.Create(ctx, doc.ClusterResourceID, doc, nil)

	if err, ok := err.(*cosmosdb.Error); ok && err.StatusCode == http.StatusConflict {
		err.StatusCode = http.StatusPreconditionFailed
	}

	return doc, err
}

func (c *maintenanceManifests) Get(ctx context.Context, clusterResourceID string, id string) (*api.MaintenanceManifestDocument, error) {
	if id != strings.ToLower(id) {
		return nil, fmt.Errorf("id %q is not lower case", id)
	}

	return c.c.Get(ctx, clusterResourceID, id, nil)
}

// QueueLength returns the number of MaintenanceManifests which are waiting to
// be unqueued. If error occurs, 0 is returned with error message
func (c *maintenanceManifests) QueueLength(ctx context.Context) (int, error) {
	partitions, err := c.collc.PartitionKeyRanges(ctx, "MaintenanceManifests")
	if err != nil {
		return 0, err
	}

	var countTotal int
	for _, r := range partitions.PartitionKeyRanges {
		result := c.c.Query("", &cosmosdb.Query{
			Query: MaintenanceManifestQueueLengthQuery,
		}, &cosmosdb.Options{
			PartitionKeyRangeID: r.ID,
		})
		// because we aggregate count we don't expect pagination in this query result,
		// so we gonna call Next() only once per partition.
		var data struct {
			api.MissingFields
			Document []int `json:"Documents,omitempty"`
		}
		err := result.NextRaw(ctx, -1, &data)
		if err != nil {
			return 0, err
		}

		countTotal = countTotal + data.Document[0]
	}
	return countTotal, nil
}

// Queued returns the number of MaintenanceManifests which are waiting to
// be unqueued. If error occurs, 0 is returned with error message
func (c *maintenanceManifests) Queued(ctx context.Context, continuation string) (cosmosdb.MaintenanceManifestDocumentIterator, error) {
	return c.c.Query("", &cosmosdb.Query{
		Query:      MaintenanceManifestQueueOverallQuery,
		Parameters: []cosmosdb.Parameter{},
	}, &cosmosdb.Options{Continuation: continuation}), nil
}

func (c *maintenanceManifests) Patch(ctx context.Context, clusterResourceID string, id string, f MaintenanceManifestDocumentMutator) (*api.MaintenanceManifestDocument, error) {
	return c.patch(ctx, clusterResourceID, id, f, nil)
}

func (c *maintenanceManifests) patch(ctx context.Context, clusterResourceID string, id string, f MaintenanceManifestDocumentMutator, options *cosmosdb.Options) (*api.MaintenanceManifestDocument, error) {
	var doc *api.MaintenanceManifestDocument

	err := cosmosdb.RetryOnPreconditionFailed(ctx, func(ctx context.Context) (err error) {
		doc, err = c.Get(ctx, clusterResourceID, id)
		if err != nil {
			return
		}

		err = f(doc)
		if err != nil {
			return
		}

		doc, err = c.update(ctx, doc, options)
		return
	})

	return doc, err
}

// PatchWithLease performs a patch on the cluster that verifies the lease is
// being held by this client before applying.
func (c *maintenanceManifests) PatchWithLease(ctx context.Context, clusterResourceID string, id string, f MaintenanceManifestDocumentMutator) (*api.MaintenanceManifestDocument, error) {
	return c.patchWithLease(ctx, clusterResourceID, id, f, &cosmosdb.Options{PreTriggers: []string{"renewLease"}})
}

func (c *maintenanceManifests) patchWithLease(ctx context.Context, clusterResourceID string, id string, f MaintenanceManifestDocumentMutator, options *cosmosdb.Options) (*api.MaintenanceManifestDocument, error) {
	return c.patch(ctx, clusterResourceID, id, func(doc *api.MaintenanceManifestDocument) error {
		if doc.LeaseOwner != c.uuid {
			return ErrLostLease
		}

		return f(doc)
	}, options)
}

func (c *maintenanceManifests) update(ctx context.Context, doc *api.MaintenanceManifestDocument, options *cosmosdb.Options) (*api.MaintenanceManifestDocument, error) {
	if doc.ID != strings.ToLower(doc.ID) {
		return nil, fmt.Errorf("id %q is not lower case", doc.ID)
	}

	return c.c.Replace(ctx, doc.ClusterResourceID, doc, options)
}

func (c *maintenanceManifests) ChangeFeed() cosmosdb.MaintenanceManifestDocumentIterator {
	return c.c.ChangeFeed(nil)
}

func (c *maintenanceManifests) GetByClusterResourceID(ctx context.Context, clusterResourceID string, continuation string, opts MaintenanceManifestListOptions) (cosmosdb.MaintenanceManifestDocumentIterator, error) {
	if clusterResourceID != strings.ToLower(clusterResourceID) {
		return nil, fmt.Errorf("clusterResourceID %q is not lower case", clusterResourceID)
	}

	query := MaintenanceManifestQueryForClusterAfter
	params := []cosmosdb.Parameter{
		{
			Name:  "@clusterResourceID",
			Value: clusterResourceID,
		},
		{
			Name:  "@after",
			Value: strconv.FormatInt(opts.After, 10),
		},
	}
	if opts.Before != nil {
		query = MaintenanceManifestQueryForClusterAfterBefore
		params = append(params, cosmosdb.Parameter{
			Name:  "@before",
			Value: strconv.FormatInt(*opts.Before, 10),
		})
	}

	return c.c.Query(clusterResourceID, &cosmosdb.Query{
		Query:      query,
		Parameters: params,
	}, &cosmosdb.Options{Continuation: continuation}), nil
}

func (c *maintenanceManifests) GetFutureTasksForClusterAndScheduleID(ctx context.Context, clusterResourceID, scheduleID, continuation string) (cosmosdb.MaintenanceManifestDocumentIterator, error) {
	if clusterResourceID != strings.ToLower(clusterResourceID) {
		return nil, fmt.Errorf("clusterResourceID %q is not lower case", clusterResourceID)
	}

	return c.c.Query(clusterResourceID, &cosmosdb.Query{
		Query: MaintenanceManifestGetFutureForScheduleIDAndCluster,
		Parameters: []cosmosdb.Parameter{
			{
				Name:  "@clusterResourceID",
				Value: clusterResourceID,
			},
			{
				Name:  "@scheduleID",
				Value: scheduleID,
			},
		},
	}, &cosmosdb.Options{Continuation: continuation}), nil
}

func (c *maintenanceManifests) GetFutureTasksForScheduleID(ctx context.Context, scheduleID, continuation string) cosmosdb.MaintenanceManifestDocumentIterator {
	return c.c.Query("", &cosmosdb.Query{
		Query: MaintenanceManifestGetFutureForScheduleID,
		Parameters: []cosmosdb.Parameter{
			{
				Name:  "@scheduleID",
				Value: scheduleID,
			},
		},
	}, &cosmosdb.Options{Continuation: continuation})
}

func (c *maintenanceManifests) GetQueuedByClusterResourceID(ctx context.Context, clusterResourceID string, continuation string) (cosmosdb.MaintenanceManifestDocumentIterator, error) {
	if clusterResourceID != strings.ToLower(clusterResourceID) {
		return nil, fmt.Errorf("clusterResourceID %q is not lower case", clusterResourceID)
	}

	return c.c.Query(clusterResourceID, &cosmosdb.Query{
		Query: MaintenanceManifestDequeueQueryForCluster,
		Parameters: []cosmosdb.Parameter{
			{
				Name:  "@clusterResourceID",
				Value: clusterResourceID,
			},
		},
	}, &cosmosdb.Options{Continuation: continuation}), nil
}

// Gets clusters that have an available task to run. It is up to the caller to
// determine if the cluster is in a bucket they serve.
func (c *maintenanceManifests) GetClustersWithRunnableTasks(ctx context.Context) ([]string, error) {
	clusters := make([]string, 0)

	partitions, err := c.collc.PartitionKeyRanges(ctx, "MaintenanceManifests")
	if err != nil {
		return clusters, err
	}

	for _, r := range partitions.PartitionKeyRanges {
		result := c.c.Query("", &cosmosdb.Query{
			Query:      MaintenanceManifestClustersWithRunnableTasksQuery,
			Parameters: []cosmosdb.Parameter{},
		}, &cosmosdb.Options{
			PartitionKeyRangeID: r.ID,
		})

		for {
			// Because we're using an aggregation we shouldn't need to poll
			// Next(), but do it anyway
			docs, err := result.Next(ctx, -1)
			if err != nil {
				return []string{}, err
			}
			if docs == nil {
				break
			}

			for _, cl := range docs.Docs() {
				clusters = append(clusters, cl.ClusterResourceID)
			}
		}
	}

	slices.Sort(clusters)
	return slices.Compact(clusters), nil
}

func (c *maintenanceManifests) EndLease(ctx context.Context, clusterResourceID string, id string, provisioningState api.MaintenanceManifestState, statusString *string) (*api.MaintenanceManifestDocument, error) {
	return c.patchWithLease(ctx, clusterResourceID, id, func(doc *api.MaintenanceManifestDocument) error {
		doc.MaintenanceManifest.State = provisioningState
		if statusString != nil {
			doc.MaintenanceManifest.StatusText = *statusString
		}

		doc.LeaseOwner = ""
		doc.LeaseExpires = 0

		return nil
	}, nil)
}

// Lease performs the initial lease/dequeue on the document.
func (c *maintenanceManifests) Lease(ctx context.Context, clusterResourceID string, id string) (*api.MaintenanceManifestDocument, error) {
	if clusterResourceID != strings.ToLower(clusterResourceID) {
		return nil, fmt.Errorf("clusterID %q is not lower case", clusterResourceID)
	}

	return c.patch(ctx, clusterResourceID, id, func(doc *api.MaintenanceManifestDocument) error {
		doc.LeaseOwner = c.uuid
		doc.Dequeues++
		doc.MaintenanceManifest.State = api.MaintenanceManifestStateInProgress
		return nil
	}, &cosmosdb.Options{PreTriggers: []string{"renewLease"}})
}

func (c *maintenanceManifests) Delete(ctx context.Context, clusterResourceID string, id string) error {
	if clusterResourceID != strings.ToLower(clusterResourceID) {
		return fmt.Errorf("clusterID %q is not lower case", clusterResourceID)
	}

	return c.c.Delete(ctx, clusterResourceID, &api.MaintenanceManifestDocument{ID: id}, nil)
}
