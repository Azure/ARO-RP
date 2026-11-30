// Package elevatedgroups verifies AAD group membership for the SRE portal's
// elevated (JIT) access tier by calling the Microsoft Graph checkMemberGroups
// API with the RP's first-party service principal (app-only, client
// certificate credential).
//
// The elevated groups (e.g. AME-ARO-Portal-Elevated) are AAD groups, not ACIS
// roles, so membership cannot be read from the Geneva Actions claim set. The
// RP resolves it on demand: fail closed on any error, never on a maybe.
package elevatedgroups

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gofrs/uuid"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

// maxGraphGroups is Graph's documented per-request limit for checkMemberGroups.
const maxGraphGroups = 20

// maxResponseBody bounds how much of a Graph error/response body is read.
const maxResponseBody = 1 << 20

// Checker reports whether a user holds membership in one of the configured
// elevated AAD groups.
type Checker interface {
	// IsMember returns true when the user identified by userID (an Entra ID
	// object id, or a UPN when no object id was forwarded) is a member of at
	// least one configured elevated group. It returns an error when
	// membership could not be determined; callers must fail closed on error.
	IsMember(ctx context.Context, userID string) (bool, error)
}

// GraphChecker implements Checker against the Microsoft Graph
// checkMemberGroups API, authenticated app-only with the credential of the
// RP's own service principal. That service principal must hold the Graph
// application permission GroupMember.Read.All (admin-consented) in the RP's
// tenant.
type GraphChecker struct {
	credential    azcore.TokenCredential
	scope         string
	graphEndpoint string
	groupIDs      []string

	client *http.Client
	// do is swappable so tests can serve fake Graph responses.
	do func(*http.Request) (*http.Response, error)
}

// NewGraphChecker returns a Checker that resolves membership of groupIDs via
// graphEndpoint (e.g. https://graph.microsoft.com), authenticating with
// credential for scope (e.g. https://graph.microsoft.com/.default).
func NewGraphChecker(credential azcore.TokenCredential, graphEndpoint, scope string, groupIDs []string) (*GraphChecker, error) {
	if credential == nil {
		return nil, fmt.Errorf("credential cannot be nil")
	}
	if strings.TrimSpace(graphEndpoint) == "" {
		return nil, fmt.Errorf("graphEndpoint cannot be empty")
	}
	if strings.TrimSpace(scope) == "" {
		return nil, fmt.Errorf("scope cannot be empty")
	}
	if len(groupIDs) == 0 {
		return nil, fmt.Errorf("at least one elevated group ID is required")
	}
	if len(groupIDs) > maxGraphGroups {
		return nil, fmt.Errorf("at most %d elevated group IDs are supported, got %d", maxGraphGroups, len(groupIDs))
	}
	for _, id := range groupIDs {
		if _, err := uuid.FromString(id); err != nil {
			return nil, fmt.Errorf("invalid elevated group ID %q: %w", id, err)
		}
	}

	return &GraphChecker{
		credential:    credential,
		scope:         scope,
		graphEndpoint: strings.TrimSuffix(strings.TrimSpace(graphEndpoint), "/"),
		groupIDs:      groupIDs,
		client:        &http.Client{Timeout: 30 * time.Second},
	}, nil
}

type checkMemberGroupsRequest struct {
	GroupIDs []string `json:"groupIds"`
}

type checkMemberGroupsResponse struct {
	Value []string `json:"value"`
}

// IsMember implements Checker.
func (g *GraphChecker) IsMember(ctx context.Context, userID string) (bool, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return false, fmt.Errorf("userID cannot be empty")
	}

	tok, err := g.credential.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{g.scope}})
	if err != nil {
		return false, fmt.Errorf("could not acquire a Graph token: %w", err)
	}

	body, err := json.Marshal(checkMemberGroupsRequest{GroupIDs: g.groupIDs})
	if err != nil {
		return false, fmt.Errorf("could not encode the checkMemberGroups request: %w", err)
	}

	uri := fmt.Sprintf("%s/v1.0/users/%s/checkMemberGroups", g.graphEndpoint, url.PathEscape(userID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uri, bytes.NewReader(body))
	if err != nil {
		return false, fmt.Errorf("could not build the checkMemberGroups request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok.Token)

	resp, err := g.roundTrip(req)
	if err != nil {
		return false, fmt.Errorf("could not reach Microsoft Graph: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBody))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return false, fmt.Errorf("graph checkMemberGroups returned %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}

	var r checkMemberGroupsResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBody)).Decode(&r); err != nil {
		return false, fmt.Errorf("could not decode the Graph checkMemberGroups response: %w", err)
	}

	return containsAnyGroup(g.groupIDs, r.Value), nil
}

// containsAnyGroup returns true when the returned group ID array and the
// configured elevated group IDs intersect (case-insensitive; Graph returns
// lowercase object ids).
func containsAnyGroup(groupIDs, returned []string) bool {
	want := make(map[string]struct{}, len(groupIDs))
	for _, id := range groupIDs {
		want[strings.ToLower(strings.TrimSpace(id))] = struct{}{}
	}
	for _, id := range returned {
		if _, ok := want[strings.ToLower(strings.TrimSpace(id))]; ok {
			return true
		}
	}
	return false
}

func (g *GraphChecker) roundTrip(req *http.Request) (*http.Response, error) {
	if g.do != nil {
		return g.do(req)
	}
	return g.client.Do(req)
}

// ParseGroupIDs parses a comma-separated list of AAD group object IDs, as
// configured through AZURE_PORTAL_ELEVATED_GROUP_IDS. Every element must be a
// valid UUID.
func ParseGroupIDs(s string) ([]string, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}

	parts := strings.Split(s, ",")
	groupIDs := make([]string, 0, len(parts))
	for _, part := range parts {
		groupID := strings.TrimSpace(part)
		if _, err := uuid.FromString(groupID); err != nil {
			return nil, fmt.Errorf("invalid group ID %q: %w", part, err)
		}
		groupIDs = append(groupIDs, groupID)
	}
	return groupIDs, nil
}
