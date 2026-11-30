package frontend

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	cryptossh "golang.org/x/crypto/ssh"

	"github.com/Azure/ARO-RP/pkg/api"
	"github.com/Azure/ARO-RP/pkg/metrics/noop"
	"github.com/Azure/ARO-RP/pkg/util/elevatedgroups"
	testdatabase "github.com/Azure/ARO-RP/test/database"
)

const elevatedTestGroupID = "6302eaa2-7b5b-4e1e-baa1-d868c0f9b286"

// fakeElevatedChecker records the user IDs it was asked about and replays a
// canned membership decision or error.
type fakeElevatedChecker struct {
	mu     sync.Mutex
	gotIDs []string

	member bool
	err    error
}

func (f *fakeElevatedChecker) IsMember(_ context.Context, userID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.gotIDs = append(f.gotIDs, userID)
	return f.member, f.err
}

func (f *fakeElevatedChecker) userIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.gotIDs...)
}

var _ elevatedgroups.Checker = (*fakeElevatedChecker)(nil)

// TestAdminElevatedGate exercises the in-process elevated (JIT) group gate on
// the admin "newelevated" endpoints (ARO-30923): membership is resolved via
// the injected checker, the non-elevated kubeconfig route is not gated, and
// every unverifiable case fails closed without minting a PortalDocument.
func TestAdminElevatedGate(t *testing.T) {
	mockSubID := "00000000-0000-0000-0000-000000000000"
	ctx := context.Background()

	resourcePath := strings.ToLower(testdatabase.GetResourcePath(mockSubID, "resourceName"))

	const (
		elevatedDeniedMessage = "403: Forbidden: : " + msgElevatedNotMember
		unavailableMessage    = "503: InternalServerError: : Elevated group membership could not be verified; the request was rejected."
		noIdentityMessage     = "403: Forbidden: : The caller identity could not be determined, so elevated group membership cannot be verified."
		tenantMessage         = "403: Forbidden: : The caller identity belongs to a different tenant than this environment."
		notFoundMessage       = "404: ResourceNotFound: : The Resource 'openshiftclusters/resourcename' under resource group 'resourcegroup' was not found."
	)

	type test struct {
		name string

		urlSuffix string // "/ssh/newelevated", "/kubeconfig/newelevated", "/kubeconfig/new"

		// Gate configuration: group IDs empty => the in-process check is
		// disabled (local development behaviour).
		elevatedGroupIDs []string

		// armChecker injects a fake checker; checkerMember/checkerErr are
		// its decision.
		armChecker    bool
		checkerMember bool
		checkerErr    error

		// omitClusterDoc: cluster lookup 404s after the gate, proving the
		// request passed the gate without dragging in Azure mocks.
		omitClusterDoc bool

		systemDataHeader string
		objectIDHeader   string
		tenantIDHeader   string

		wantStatusCode int
		wantError      string
		wantCheckedIDs []string
		// wantPortalDocs: 0 => nothing minted, 1 => credential minted
		wantPortalDocs int
	}

	// One host key per test run. Real deployments load this from the portal
	// keyvault; the test just needs any RSA pubkey so the SSH endpoint is
	// armed past its availability check.
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	hostPub, err := cryptossh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []*test{
		{
			name:             "elevated kubeconfig is issued to a member",
			urlSuffix:        "/kubeconfig/newelevated",
			elevatedGroupIDs: []string{elevatedTestGroupID},
			armChecker:       true,
			checkerMember:    true,
			systemDataHeader: `{"lastModifiedBy":"sre@redhat.com"}`,
			wantStatusCode:   http.StatusOK,
			wantCheckedIDs:   []string{"sre@redhat.com"},
			wantPortalDocs:   1,
		},
		{
			name:             "elevated kubeconfig is denied for a non-member",
			urlSuffix:        "/kubeconfig/newelevated",
			elevatedGroupIDs: []string{elevatedTestGroupID},
			armChecker:       true,
			systemDataHeader: `{"lastModifiedBy":"sre@redhat.com"}`,
			wantStatusCode:   http.StatusForbidden,
			wantError:        elevatedDeniedMessage,
			wantCheckedIDs:   []string{"sre@redhat.com"},
			wantPortalDocs:   0,
		},
		{
			name:             "elevated kubeconfig fails closed when Graph is unavailable",
			urlSuffix:        "/kubeconfig/newelevated",
			elevatedGroupIDs: []string{elevatedTestGroupID},
			armChecker:       true,
			checkerMember:    true,
			checkerErr:       errors.New("graph is down"),
			systemDataHeader: `{"lastModifiedBy":"sre@redhat.com"}`,
			wantStatusCode:   http.StatusServiceUnavailable,
			wantError:        unavailableMessage,
			wantCheckedIDs:   []string{"sre@redhat.com"},
			wantPortalDocs:   0,
		},
		{
			name:             "elevated kubeconfig fails closed without a caller identity",
			urlSuffix:        "/kubeconfig/newelevated",
			elevatedGroupIDs: []string{elevatedTestGroupID},
			armChecker:       true,
			checkerMember:    true,
			wantStatusCode:   http.StatusForbidden,
			wantError:        noIdentityMessage,
			wantPortalDocs:   0,
		},
		{
			name:             "forwarded object id is preferred over the UPN",
			urlSuffix:        "/kubeconfig/newelevated",
			elevatedGroupIDs: []string{elevatedTestGroupID},
			armChecker:       true,
			checkerMember:    true,
			systemDataHeader: `{"lastModifiedBy":"sre@redhat.com"}`,
			objectIDHeader:   "11111111-2222-3333-4444-555555555555",
			wantStatusCode:   http.StatusOK,
			wantCheckedIDs:   []string{"11111111-2222-3333-4444-555555555555"},
			wantPortalDocs:   1,
		},
		{
			name:             "forwarded tenant id must match the RP tenant",
			urlSuffix:        "/kubeconfig/newelevated",
			elevatedGroupIDs: []string{elevatedTestGroupID},
			armChecker:       true,
			checkerMember:    true,
			systemDataHeader: `{"lastModifiedBy":"sre@redhat.com"}`,
			tenantIDHeader:   "99999999-9999-9999-9999-999999999999",
			wantStatusCode:   http.StatusForbidden,
			wantError:        tenantMessage,
			wantPortalDocs:   0,
		},
		{
			name:             "non-elevated kubeconfig is not gated",
			urlSuffix:        "/kubeconfig/new",
			elevatedGroupIDs: []string{elevatedTestGroupID},
			armChecker:       true,
			checkerMember:    false, // would deny if consulted
			systemDataHeader: `{"lastModifiedBy":"sre@redhat.com"}`,
			wantStatusCode:   http.StatusOK,
			wantPortalDocs:   1,
		},
		{
			name:             "elevated ssh is denied for a non-member before any target resolution",
			urlSuffix:        "/ssh/newelevated",
			elevatedGroupIDs: []string{elevatedTestGroupID},
			armChecker:       true,
			systemDataHeader: `{"lastModifiedBy":"sre@redhat.com"}`,
			wantStatusCode:   http.StatusForbidden,
			wantError:        elevatedDeniedMessage,
			wantCheckedIDs:   []string{"sre@redhat.com"},
			wantPortalDocs:   0,
		},
		{
			// The gate opens (member) and the request proceeds to the
			// cluster lookup, which 404s because no cluster doc is seeded:
			// proves the SSH route passes an authorised caller through the
			// gate without Azure action mocks.
			name:             "elevated ssh passes the gate for a member",
			urlSuffix:        "/ssh/newelevated",
			elevatedGroupIDs: []string{elevatedTestGroupID},
			armChecker:       true,
			checkerMember:    true,
			omitClusterDoc:   true,
			systemDataHeader: `{"lastModifiedBy":"sre@redhat.com"}`,
			wantStatusCode:   http.StatusNotFound,
			wantError:        notFoundMessage,
			wantCheckedIDs:   []string{"sre@redhat.com"},
			wantPortalDocs:   0,
		},
		{
			name:             "unconfigured gate mints elevated kubeconfig as before",
			urlSuffix:        "/kubeconfig/newelevated",
			systemDataHeader: `{"lastModifiedBy":"sre@redhat.com"}`,
			wantStatusCode:   http.StatusOK,
			wantPortalDocs:   1,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ti := newTestInfra(t).WithPortal().WithOpenShiftClusters()
			defer ti.done()

			if !tt.omitClusterDoc {
				ti.fixture.AddOpenShiftClusterDocuments(&api.OpenShiftClusterDocument{
					Key: resourcePath,
					OpenShiftCluster: &api.OpenShiftCluster{
						ID:   resourcePath,
						Name: "resourceName",
						Type: "Microsoft.RedHatOpenShift/openshiftClusters",
					},
				})
				if err := ti.buildFixtures(nil); err != nil {
					t.Fatal(err)
				}
			}

			f, err := NewFrontend(ctx, ti.auditLog, ti.log, ti.otelAudit, ti.env, ti.dbGroup, api.APIs, &noop.Noop{}, &noop.Noop{}, nil, nil, nil, nil, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}

			f.portalServingCert = servercerts[0]
			if tt.urlSuffix == "/ssh/newelevated" {
				f.portalSSHHostPubKey = hostPub
			}

			var checker *fakeElevatedChecker
			if tt.armChecker {
				checker = &fakeElevatedChecker{member: tt.checkerMember, err: tt.checkerErr}
			}
			// Arm the gate exactly as WithElevatedGroupCheck would, but
			// with the fake checker.
			f.elevatedGroupIDs = tt.elevatedGroupIDs
			f.elevatedGroups = checker

			if tt.tenantIDHeader != "" {
				ti.env.EXPECT().TenantID().AnyTimes().Return("11111111-1111-1111-1111-111111111111")
			}

			go f.Run(ctx, nil, nil)

			header := http.Header{}
			if tt.systemDataHeader != "" {
				header.Set("X-Ms-Arm-Resource-System-Data", tt.systemDataHeader)
			}
			if tt.objectIDHeader != "" {
				header.Set("X-Ms-Client-Object-Id", tt.objectIDHeader)
			}
			if tt.tenantIDHeader != "" {
				header.Set("X-Ms-Client-Tenant-Id", tt.tenantIDHeader)
			}

			var body any
			if tt.urlSuffix == "/ssh/newelevated" {
				header.Set("Content-Type", "application/json")
				body = map[string]any{"master": 0}
			}

			resp, b, err := ti.request(http.MethodPost,
				"https://server/admin"+resourcePath+tt.urlSuffix,
				header, body)
			if err != nil {
				t.Fatal(err)
			}

			if tt.wantError != "" {
				if err := validateResponse(resp, b, tt.wantStatusCode, tt.wantError, nil); err != nil {
					t.Error(err)
				}
			} else if resp.StatusCode != tt.wantStatusCode {
				t.Fatalf("unexpected status code %d, wanted %d: %s", resp.StatusCode, tt.wantStatusCode, string(b))
			}

			if tt.wantCheckedIDs != nil && checker == nil {
				t.Fatal("test wants checker calls but no checker was armed")
			}
			if checker != nil {
				got := checker.userIDs()
				if len(got) != len(tt.wantCheckedIDs) {
					t.Fatalf("checker consulted with %v, wanted %v", got, tt.wantCheckedIDs)
				}
				for i := range got {
					if got[i] != tt.wantCheckedIDs[i] {
						t.Errorf("checker consulted with %v, wanted %v", got, tt.wantCheckedIDs)
					}
				}
			}

			docs, listErr := ti.portalClient.ListAll(ctx, nil)
			if listErr != nil {
				t.Fatal(listErr)
			}
			if len(docs.PortalDocuments) != tt.wantPortalDocs {
				t.Errorf("expected %d portal documents persisted, got %d", tt.wantPortalDocs, len(docs.PortalDocuments))
			}
		})
	}
}

// TestWithElevatedGroupCheck verifies the constructor option builds a working
// Graph-backed checker from the environment's first-party credential.
func TestWithElevatedGroupCheck(t *testing.T) {
	ctx := context.Background()

	ti := newTestInfra(t)
	defer ti.done()

	ti.env.EXPECT().TenantID().AnyTimes().Return("11111111-1111-1111-1111-111111111111")

	f, err := NewFrontend(ctx, ti.auditLog, ti.log, ti.otelAudit, ti.env, ti.dbGroup, api.APIs, &noop.Noop{}, &noop.Noop{}, nil, nil, nil, nil, nil, nil, nil,
		WithElevatedGroupCheck([]string{elevatedTestGroupID}))
	if err != nil {
		t.Fatal(err)
	}

	if len(f.elevatedGroupIDs) != 1 || f.elevatedGroupIDs[0] != elevatedTestGroupID {
		t.Errorf("elevatedGroupIDs = %v, wanted [%s]", f.elevatedGroupIDs, elevatedTestGroupID)
	}
	if f.elevatedGroups == nil {
		t.Fatal("expected an elevated groups checker to be constructed")
	}

	// Without the option the gate stays unset (local development).
	f2, err := NewFrontend(ctx, ti.auditLog, ti.log, ti.otelAudit, ti.env, ti.dbGroup, api.APIs, &noop.Noop{}, &noop.Noop{}, nil, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f2.elevatedGroupIDs != nil || f2.elevatedGroups != nil {
		t.Error("expected no elevated group configuration without the option")
	}

	// A malformed group ID is rejected at construction time.
	if _, err := NewFrontend(ctx, ti.auditLog, ti.log, ti.otelAudit, ti.env, ti.dbGroup, api.APIs, &noop.Noop{}, &noop.Noop{}, nil, nil, nil, nil, nil, nil, nil,
		WithElevatedGroupCheck([]string{"not-a-uuid"})); err == nil {
		t.Error("expected NewFrontend to reject an invalid elevated group ID")
	}
}
