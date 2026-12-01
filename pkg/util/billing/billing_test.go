package billing

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/onsi/gomega"
	"github.com/sirupsen/logrus"
	"github.com/ugorji/go/codec"
	"go.uber.org/mock/gomock"

	"github.com/Azure/ARO-RP/pkg/api"
	"github.com/Azure/ARO-RP/pkg/database/cosmosdb"
	mock_env "github.com/Azure/ARO-RP/pkg/util/mocks/env"
	testdatabase "github.com/Azure/ARO-RP/test/database"
	utilerror "github.com/Azure/ARO-RP/test/util/error"
	testlog "github.com/Azure/ARO-RP/test/util/log"
)

func TestDeleteConflictRetries(t *testing.T) {
	const original = `{"id":"billing-id","_etag":"version-1","futureField":"preserved","billing":{"lastBillingTime":150,"futureBillingField":"preserved"}}`
	const concurrent = `{"id":"billing-id","_etag":"version-2","futureField":"preserved","billing":{"lastBillingTime":200,"futureBillingField":"preserved"}}`
	for _, tt := range []struct {
		name         string
		conflicts    int32
		finalStatus  int
		wantAttempts int32
		wantStatus   int
		getStatus    int
		document     string
		wantError    string
		wantReads    int32
	}{
		{name: "conflict then success", conflicts: 1, finalStatus: http.StatusOK, wantAttempts: 2},
		{name: "exhaustion returns conflict", conflicts: 5, wantAttempts: 5, wantStatus: http.StatusPreconditionFailed},
		{name: "non-conflict error is not retried", finalStatus: http.StatusInternalServerError, wantAttempts: 1, wantStatus: http.StatusInternalServerError},
		{name: "document removed after conflict", conflicts: 1, finalStatus: http.StatusNotFound, wantAttempts: 2},
		{name: "missing record", getStatus: http.StatusNotFound, wantReads: 1},
		{name: "read failure", getStatus: http.StatusInternalServerError, wantStatus: http.StatusInternalServerError, wantReads: 1},
		{name: "missing ETag", document: `{"id":"billing-id","billing":{}}`, wantError: cosmosdb.ErrETagRequired.Error(), wantReads: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var reads, writes atomic.Int32
			h := &codec.JsonHandle{}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path != "/dbs/test-db/colls/Billing/docs/billing-id" {
					t.Errorf("unexpected path: %s", r.URL.Path)
				}
				if got := r.Header.Get("X-Ms-Documentdb-Partitionkey"); got != `["billing-id"]` {
					t.Errorf("unexpected partition key: %q", got)
				}
				switch r.Method {
				case http.MethodGet:
					attempt := reads.Add(1)
					if tt.getStatus != 0 {
						w.WriteHeader(tt.getStatus)
						return
					}
					if attempt != writes.Load()+1 {
						t.Error("expected one read before each replacement")
					}
					body := concurrent
					if attempt == 1 {
						body = original
					}
					if tt.document != "" {
						body = tt.document
					}
					if _, err := io.WriteString(w, body); err != nil {
						t.Error(err)
					}
				case http.MethodPut:
					attempt := writes.Add(1)
					if attempt != reads.Load() || attempt > tt.wantAttempts {
						t.Error("unexpected replacement or missing fresh read")
					}
					body := concurrent
					if attempt == 1 {
						body = original
					}
					var got, want api.BillingDocument
					if err := codec.NewDecoder(strings.NewReader(body), h).Decode(&want); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					if err := codec.NewDecoder(r.Body, h).Decode(&got); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if diff := cmp.Diff(want, got, cmp.AllowUnexported(api.MissingFields{})); diff != "" {
						t.Errorf("replacement (-want +got):\n%s", diff)
					}
					if got := r.Header.Get("If-Match"); got != want.ETag {
						t.Errorf("If-Match: want %q, got %q", want.ETag, got)
					}
					if got := r.Header.Get("X-Ms-Documentdb-Pre-Trigger-Include"); got != "setDeletionBillingTimeStamp" {
						t.Errorf("unexpected deletion trigger: %q", got)
					}
					status := tt.finalStatus
					if attempt <= tt.conflicts {
						status = http.StatusPreconditionFailed
					}
					w.WriteHeader(status)
					if _, err := io.WriteString(w, body); err != nil {
						t.Error(err)
					}
				default:
					t.Errorf("unexpected method: %s", r.Method)
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			}))
			defer server.Close()
			dbc := cosmosdb.NewDatabaseClient(nil, server.Client(), h, strings.TrimPrefix(server.URL, "https://"), nil)
			billingClient := cosmosdb.NewBillingDocumentClient(cosmosdb.NewCollectionClient(dbc, "test-db"), "Billing")
			_, log := testlog.LogForTesting(t)
			m := &manager{billingClient: billingClient, log: log}
			err := m.Delete(context.Background(), &api.OpenShiftClusterDocument{ID: "billing-id"})
			switch {
			case tt.wantError != "":
				utilerror.AssertErrorMessage(t, err, tt.wantError)
			case tt.wantStatus != 0:
				if !cosmosdb.IsErrorStatusCode(err, tt.wantStatus) {
					t.Fatalf("want status %d, got %v", tt.wantStatus, err)
				}
			case err != nil:
				t.Fatal(err)
			}
			wantReads := tt.wantReads
			if wantReads == 0 {
				wantReads = tt.wantAttempts
			}
			if reads.Load() != wantReads || writes.Load() != tt.wantAttempts {
				t.Errorf("want %d reads/%d writes, got %d reads/%d writes", wantReads, tt.wantAttempts, reads.Load(), writes.Load())
			}
		})
	}
}

func TestEnsureRequests(t *testing.T) {
	for _, tt := range []struct {
		name       string
		status     int
		wantStatus int
	}{
		{name: "created", status: http.StatusCreated},
		{name: "already exists", status: http.StatusConflict},
		{name: "service failure", status: http.StatusInternalServerError, wantStatus: http.StatusInternalServerError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32
			h := &codec.JsonHandle{}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/dbs/test-db/colls/Billing/docs" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				if got := r.Header.Get("X-Ms-Documentdb-Partitionkey"); got != `["billing-id"]` {
					t.Errorf("unexpected partition key: %q", got)
				}
				if got := r.Header.Get("X-Ms-Documentdb-Pre-Trigger-Include"); got != "setCreationBillingTimeStamp" {
					t.Errorf("unexpected creation trigger: %q", got)
				}
				if got := r.Header.Get("If-Match"); got != "" {
					t.Errorf("unexpected If-Match for creation: %q", got)
				}
				var got api.BillingDocument
				if err := codec.NewDecoder(r.Body, h).Decode(&got); err != nil {
					t.Error(err)
				}
				want := api.BillingDocument{
					ID: "billing-id", Key: "cluster-key", ClusterResourceGroupIDKey: "cluster-rg", InfraID: "infra-id",
					Billing: &api.Billing{TenantID: "tenant-id", Location: "eastus"},
				}
				if diff := cmp.Diff(want, got, cmp.AllowUnexported(api.MissingFields{})); diff != "" {
					t.Errorf("creation (-want +got):\n%s", diff)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				if _, err := io.WriteString(w, `{}`); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			dbc := cosmosdb.NewDatabaseClient(nil, server.Client(), h, strings.TrimPrefix(server.URL, "https://"), nil)
			_, log := testlog.LogForTesting(t)
			m := &manager{
				billingClient: cosmosdb.NewBillingDocumentClient(cosmosdb.NewCollectionClient(dbc, "test-db"), "Billing"),
				log:           log,
			}
			err := m.Ensure(t.Context(), &api.OpenShiftClusterDocument{
				ID: "billing-id", Key: "cluster-key", ClusterResourceGroupIDKey: "cluster-rg",
				OpenShiftCluster: &api.OpenShiftCluster{
					Location: "eastus", Properties: api.OpenShiftClusterProperties{InfraID: "infra-id"},
				},
			}, &api.SubscriptionDocument{
				Subscription: &api.Subscription{Properties: &api.SubscriptionProperties{TenantID: "tenant-id"}},
			})
			if tt.wantStatus != 0 {
				if !cosmosdb.IsErrorStatusCode(err, tt.wantStatus) {
					t.Fatalf("want status %d, got %v", tt.wantStatus, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if got := requests.Load(); got != 1 {
				t.Errorf("want one creation attempt, got %d", got)
			}
		})
	}
}

func TestDeletePreservesTimestamps(t *testing.T) {
	for _, tt := range []struct {
		name         string
		deletionTime int
		attempts     int
	}{
		{name: "first marking", attempts: 1},
		{name: "already marked", deletionTime: 123, attempts: 1},
		{name: "repeated marking", deletionTime: 123, attempts: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := testdatabase.NewFakeBilling()
			_, err := client.Create(t.Context(), "billing-id", &api.BillingDocument{
				ID: "billing-id",
				Billing: &api.Billing{
					CreationTime: 100, DeletionTime: tt.deletionTime, LastBillingTime: 150,
				},
			}, &cosmosdb.Options{PreTriggers: []string{"setCreationBillingTimeStamp"}})
			if err != nil {
				t.Fatal(err)
			}
			_, log := testlog.LogForTesting(t)
			m := &manager{billingClient: client, log: log}
			for range tt.attempts {
				if err := m.Delete(t.Context(), &api.OpenShiftClusterDocument{ID: "billing-id"}); err != nil {
					t.Fatal(err)
				}
			}
			got, err := client.Get(t.Context(), "billing-id", "billing-id", nil)
			if err != nil {
				t.Fatal(err)
			}
			want := &api.Billing{CreationTime: 100, DeletionTime: tt.deletionTime, LastBillingTime: 150}
			if tt.deletionTime == 0 {
				if got.Billing.DeletionTime == 0 {
					t.Fatal("deletion timestamp was not set")
				}
				want.DeletionTime = got.Billing.DeletionTime
			}
			if diff := cmp.Diff(want, got.Billing, cmp.AllowUnexported(api.MissingFields{})); diff != "" {
				t.Errorf("billing timestamps (-want +got):\n%s", diff)
			}
		})
	}
}

func TestDelete(t *testing.T) {
	ctx := context.Background()

	const (
		docID       = "00000000-0000-0000-0000-000000000000"
		subID       = "11111111-1111-1111-1111-111111111111"
		tenantID    = "22222222-2222-2222-2222-222222222222"
		mockInfraID = "infra"
		location    = "eastus"
	)

	type test struct {
		name          string
		fixture       func(*testdatabase.Fixture)
		wantDocuments func(*testdatabase.Checker)
		wantLogs      []testlog.ExpectedLogEntry
		dbError       error
		wantErr       string
	}

	for _, tt := range []*test{
		{
			name: "successful mark for deletion on billing entity, with a subscription not registered for e2e",
			fixture: func(f *testdatabase.Fixture) {
				f.AddBillingDocuments(&api.BillingDocument{
					Key:                       strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName")),
					ClusterResourceGroupIDKey: fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID),
					ID:                        docID,
					Billing: &api.Billing{
						TenantID: tenantID,
						Location: location,
					},
				})
			},
			wantDocuments: func(c *testdatabase.Checker) {
				c.AddBillingDocuments(&api.BillingDocument{
					Key:                       strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName")),
					ClusterResourceGroupIDKey: fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID),
					ID:                        docID,
					Billing: &api.Billing{
						TenantID:     tenantID,
						Location:     location,
						DeletionTime: 1,
					},
				})
			},
			wantLogs: []testlog.ExpectedLogEntry{
				{
					"msg":                       gomega.Equal("billing record marked for deletion"),
					"level":                     gomega.Equal(logrus.InfoLevel),
					"resource_id":               gomega.Equal(strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName"))),
					"billing_id":                gomega.Equal(docID),
					"cluster_resource_group_id": gomega.Equal(fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID)),
					"infra_id":                  gomega.Equal(mockInfraID),
				},
			},
		},
		{
			name: "no error on mark for deletion on billing entry that is not found",
			fixture: func(f *testdatabase.Fixture) {
				f.AddOpenShiftClusterDocuments(&api.OpenShiftClusterDocument{
					Key:                       strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName")),
					ClusterResourceGroupIDKey: fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID),
					ID:                        docID,
					OpenShiftCluster: &api.OpenShiftCluster{
						Location: location,
					},
				})
			},
			wantLogs: []testlog.ExpectedLogEntry{
				{
					"msg":                       gomega.Equal("billing record not found, nothing to mark for deletion"),
					"level":                     gomega.Equal(logrus.InfoLevel),
					"resource_id":               gomega.Equal(strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName"))),
					"billing_id":                gomega.Equal(docID),
					"cluster_resource_group_id": gomega.Equal(fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID)),
					"infra_id":                  gomega.Equal(mockInfraID),
				},
			},
		},
		{
			name: "error on mark for deletion on billing entry",
			fixture: func(f *testdatabase.Fixture) {
				f.AddOpenShiftClusterDocuments(&api.OpenShiftClusterDocument{
					Key:                       strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName")),
					ClusterResourceGroupIDKey: fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID),
					ID:                        docID,
					OpenShiftCluster: &api.OpenShiftCluster{
						Location: location,
					},
				})
			},
			dbError: errors.New("random error"),
			wantErr: "random error",
			wantLogs: []testlog.ExpectedLogEntry{
				{
					"msg":                       gomega.Equal("failed to mark billing record for deletion"),
					"level":                     gomega.Equal(logrus.ErrorLevel),
					"resource_id":               gomega.Equal(strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName"))),
					"billing_id":                gomega.Equal(docID),
					"cluster_resource_group_id": gomega.Equal(fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID)),
					"infra_id":                  gomega.Equal(mockInfraID),
					"error":                     gomega.MatchError("random error"),
				},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			hook, log := testlog.LogForTesting(t)
			openShiftClusterDatabase, _ := testdatabase.NewFakeOpenShiftClusters()
			billingClient := testdatabase.NewFakeBilling()
			subscriptionsDatabase, _ := testdatabase.NewFakeSubscriptions()

			if tt.fixture != nil {
				fixture := testdatabase.NewFixture().
					WithOpenShiftClusters(openShiftClusterDatabase).
					WithBilling(billingClient).
					WithSubscriptions(subscriptionsDatabase)
				tt.fixture(fixture)
				err := fixture.Create()
				if err != nil {
					t.Fatal(err)
				}
			}

			if tt.dbError != nil {
				billingClient.SetError(tt.dbError)
			}

			m := &manager{
				log:           log,
				billingClient: billingClient,
			}

			err := m.Delete(ctx, &api.OpenShiftClusterDocument{
				Key:                       strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName")),
				ClusterResourceGroupIDKey: fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID),
				ID:                        docID,
				OpenShiftCluster: &api.OpenShiftCluster{
					Properties: api.OpenShiftClusterProperties{
						InfraID: mockInfraID,
					},
				},
			})
			utilerror.AssertErrorMessage(t, err, tt.wantErr)

			if tt.wantDocuments != nil {
				checker := testdatabase.NewChecker()
				tt.wantDocuments(checker)
				errs := checker.CheckBilling(billingClient)
				for _, err := range errs {
					t.Error(err)
				}
			}

			if err := testlog.AssertLoggingOutput(hook, tt.wantLogs); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestEnsure(t *testing.T) {
	ctx := context.Background()

	const (
		docID       = "00000000-0000-0000-0000-000000000000"
		subID       = "11111111-1111-1111-1111-111111111111"
		tenantID    = "22222222-2222-2222-2222-222222222222"
		mockInfraID = "infra"
		location    = "eastus"
	)

	type test struct {
		name          string
		fixture       func(*testdatabase.Fixture)
		wantDocuments func(*testdatabase.Checker)
		wantLogs      []testlog.ExpectedLogEntry
		dbError       error
		wantErr       string
	}

	for _, tt := range []*test{
		{
			name: "create a new billing entry with a subscription not registered for e2e",
			fixture: func(f *testdatabase.Fixture) {
				f.AddOpenShiftClusterDocuments(&api.OpenShiftClusterDocument{
					Key:                       strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName")),
					ClusterResourceGroupIDKey: fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID),
					ID:                        docID,
					OpenShiftCluster: &api.OpenShiftCluster{
						Properties: api.OpenShiftClusterProperties{
							InfraID: mockInfraID,
						},
						Location: location,
					},
				})
				f.AddSubscriptionDocuments(&api.SubscriptionDocument{
					ID: subID,
					Subscription: &api.Subscription{
						Properties: &api.SubscriptionProperties{
							TenantID: tenantID,
						},
					},
				})
			},
			wantDocuments: func(c *testdatabase.Checker) {
				c.AddBillingDocuments(&api.BillingDocument{
					Key:                       strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName")),
					ClusterResourceGroupIDKey: fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID),
					ID:                        docID,
					Billing: &api.Billing{
						TenantID: tenantID,
						Location: location,
					},
					InfraID: mockInfraID,
				})
			},
			wantLogs: []testlog.ExpectedLogEntry{
				{
					"msg":                       gomega.Equal("billing record created in DB"),
					"level":                     gomega.Equal(logrus.InfoLevel),
					"resource_id":               gomega.Equal(strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName"))),
					"billing_id":                gomega.Equal(docID),
					"cluster_resource_group_id": gomega.Equal(fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID)),
					"infra_id":                  gomega.Equal(mockInfraID),
				},
			},
		},
		{
			name: "error on create a new billing entry",
			fixture: func(f *testdatabase.Fixture) {
				f.AddOpenShiftClusterDocuments(&api.OpenShiftClusterDocument{
					Key:                       strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName")),
					ClusterResourceGroupIDKey: fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID),
					ID:                        docID,
					OpenShiftCluster: &api.OpenShiftCluster{
						Properties: api.OpenShiftClusterProperties{
							InfraID: mockInfraID,
						},
						Location: location,
					},
				})
				f.AddSubscriptionDocuments(&api.SubscriptionDocument{
					ID: subID,
					Subscription: &api.Subscription{
						Properties: &api.SubscriptionProperties{
							TenantID: tenantID,
						},
					},
				})
			},
			dbError: errors.New("random error"),
			wantErr: "random error",
		},
		{
			name: "billing document already existing on DB on create",
			fixture: func(f *testdatabase.Fixture) {
				f.AddOpenShiftClusterDocuments(&api.OpenShiftClusterDocument{
					Key:                       strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName")),
					ClusterResourceGroupIDKey: fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID),
					ID:                        docID,
					OpenShiftCluster: &api.OpenShiftCluster{
						Properties: api.OpenShiftClusterProperties{
							InfraID: mockInfraID,
						},
						Location: location,
					},
				})
				f.AddSubscriptionDocuments(&api.SubscriptionDocument{
					ID: subID,
					Subscription: &api.Subscription{
						Properties: &api.SubscriptionProperties{
							TenantID: tenantID,
						},
					},
				})
				f.AddBillingDocuments(&api.BillingDocument{
					Key:                       testdatabase.GetResourcePath(subID, "resourceName"),
					ClusterResourceGroupIDKey: fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID),
					ID:                        docID,
					Billing: &api.Billing{
						TenantID: tenantID,
						Location: location,
					},
					InfraID: mockInfraID,
				})
			},
			wantLogs: []testlog.ExpectedLogEntry{
				{
					"msg":                       gomega.Equal("billing record already present in DB"),
					"level":                     gomega.Equal(logrus.InfoLevel),
					"resource_id":               gomega.Equal(strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName"))),
					"billing_id":                gomega.Equal(docID),
					"cluster_resource_group_id": gomega.Equal(fmt.Sprintf("/subscriptions/%s/resourcegroups/resourceGroup", subID)),
					"infra_id":                  gomega.Equal(mockInfraID),
				},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			controller := gomock.NewController(t)

			_env := mock_env.NewMockInterface(controller)
			_env.EXPECT().IsLocalDevelopmentMode().AnyTimes().Return(false)

			hook, log := testlog.LogForTesting(t)
			openShiftClusterDatabase, _ := testdatabase.NewFakeOpenShiftClusters()
			billingClient := testdatabase.NewFakeBilling()
			subscriptionsDatabase, _ := testdatabase.NewFakeSubscriptions()

			if tt.fixture != nil {
				fixture := testdatabase.NewFixture().
					WithOpenShiftClusters(openShiftClusterDatabase).
					WithBilling(billingClient).
					WithSubscriptions(subscriptionsDatabase)
				tt.fixture(fixture)
				err = fixture.Create()
				if err != nil {
					t.Fatal(err)
				}
			}

			if tt.dbError != nil {
				billingClient.SetError(tt.dbError)
			}

			m := &manager{
				log:           log,
				billingClient: billingClient,
			}

			doc, err := openShiftClusterDatabase.Get(ctx, strings.ToLower(testdatabase.GetResourcePath(subID, "resourceName")))
			if err != nil {
				t.Fatal(err)
			}
			subDoc, err := subscriptionsDatabase.Get(ctx, subID)
			if err != nil {
				t.Fatal(err)
			}
			err = m.Ensure(ctx, doc, subDoc)
			utilerror.AssertErrorMessage(t, err, tt.wantErr)

			if tt.wantDocuments != nil {
				checker := testdatabase.NewChecker()
				tt.wantDocuments(checker)
				errs := checker.CheckBilling(billingClient)
				for _, err := range errs {
					t.Error(err)
				}
			}

			if err := testlog.AssertLoggingOutput(hook, tt.wantLogs); err != nil {
				t.Error(err)
			}
		})
	}
}
