package frontend

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"net/http"
	"strings"

	"github.com/sirupsen/logrus"

	"github.com/Azure/ARO-RP/pkg/api"
	utillog "github.com/Azure/ARO-RP/pkg/util/log"
)

const (
	// headerClientObjectID is set by the ARO Geneva Actions extension on
	// elevated admin calls, forwarding the calling SRE's immutable Entra ID
	// object id (oid claim). It is honoured on the admin plane only, which
	// is authenticated by TLS client certificate, so the value is bound to
	// an authenticated Geneva Actions caller.
	headerClientObjectID = "X-Ms-Client-Object-Id"

	// headerClientTenantID carries the calling SRE's Entra ID tenant id
	// (tid claim), when forwarded. When present it must match the RP's own
	// tenant, because the RP's Graph client can only resolve group
	// membership for users in its tenant.
	headerClientTenantID = "X-Ms-Client-Tenant-Id"
)

// msgElevatedNotMember mirrors the guidance the retired GA-side precheck
// gave, so SREs are told how to activate the JIT tier rather than just
// seeing "Forbidden".
const msgElevatedNotMember = "Elevated access requires active membership in the elevated security group (AME-ARO-Portal-Elevated). Activate it through the JIT access portal for this environment (Elevated Security Group (AAD) -> Azure Red Hat OpenShift -> AME-ARO-Portal-Elevated, Access Level: Member; this tier requires lead approval), then retry."

// checkElevatedCaller enforces the elevated (JIT) AAD group membership gate
// for the admin "newelevated" endpoints. The Geneva Action calling these
// routes is authenticated by TLS client certificate and forwards the calling
// SRE's identity; the RP resolves that identity's membership of the elevated
// groups through Microsoft Graph (see ARO-30923). It fails closed: an
// unverifiable caller or an unavailable Graph never yields elevated
// credentials.
//
// The caller is resolved in order of preference:
//  1. X-Ms-Client-Object-Id (the forwarded Entra ID object id; immutable)
//  2. the SRE username (ARM SystemData, or X-Ms-Client-Principal-Name)
func (f *frontend) checkElevatedCaller(ctx context.Context, log *logrus.Entry, r *http.Request) error {
	// Unset elevated group IDs (local development) leave the endpoints
	// gated only upstream by the ACIS manifest, as before this check
	// existed.
	if len(f.elevatedGroupIDs) == 0 {
		return nil
	}

	// A configured-but-missing checker means construction failed, which is
	// fatal at startup; defend in depth anyway and fail closed.
	if f.elevatedGroups == nil {
		return api.NewCloudError(http.StatusServiceUnavailable, api.CloudErrorCodeInternalServerError, "", "Elevated group membership verification is not available; the request was rejected.")
	}

	userID := strings.TrimSpace(r.Header.Get(headerClientObjectID))
	if userID == "" {
		userID = sreUsername(ctx)
	}
	if userID == "" {
		return api.NewCloudError(http.StatusForbidden, api.CloudErrorCodeForbidden, "", "The caller identity could not be determined, so elevated group membership cannot be verified.")
	}

	tenantID := strings.TrimSpace(r.Header.Get(headerClientTenantID))
	if tenantID != "" && !strings.EqualFold(tenantID, f.env.TenantID()) {
		return api.NewCloudError(http.StatusForbidden, api.CloudErrorCodeForbidden, "", "The caller identity belongs to a different tenant than this environment.")
	}

	member, err := f.elevatedGroups.IsMember(ctx, userID)
	if err != nil {
		log.WithFields(logrus.Fields{
			"username": utillog.Sanitize(userID),
		}).WithError(err).Warn("elevated group membership could not be verified")
		return api.NewCloudError(http.StatusServiceUnavailable, api.CloudErrorCodeInternalServerError, "", "Elevated group membership could not be verified; the request was rejected.")
	}

	if !member {
		log.WithFields(logrus.Fields{
			"username": utillog.Sanitize(userID),
		}).Warn("elevated access denied: caller is not a member of the elevated group")
		return api.NewCloudError(http.StatusForbidden, api.CloudErrorCodeForbidden, "", msgElevatedNotMember)
	}

	return nil
}
