package admin

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"time"

	"github.com/Azure/ARO-RP/pkg/api"
)

type maintenanceManifestConverter struct{}

func epochToRFC3339(epoch int64) string {
	if epoch == 0 {
		return ""
	}
	return time.Unix(epoch, 0).UTC().Format(time.RFC3339)
}

func (m maintenanceManifestConverter) ToExternal(d *api.MaintenanceManifestDocument, clusterNamespaced bool) any {
	clusterResourceID := ""
	if !clusterNamespaced {
		clusterResourceID = d.ClusterResourceID
	}
	return &MaintenanceManifest{
		ID: d.ID,

		ClusterResourceID: clusterResourceID,

		State:      MaintenanceManifestState(d.MaintenanceManifest.State),
		StatusText: d.MaintenanceManifest.StatusText,

		MaintenanceTaskID: MIMOTaskID(d.MaintenanceManifest.MaintenanceTaskID),
		CreatedBySchedule: MIMOScheduleID(d.MaintenanceManifest.CreatedBySchedule),
		Priority:          d.MaintenanceManifest.Priority,

		RunAfter:      d.MaintenanceManifest.RunAfter,
		RunAfterTime:  epochToRFC3339(d.MaintenanceManifest.RunAfter),
		RunBefore:     d.MaintenanceManifest.RunBefore,
		RunBeforeTime: epochToRFC3339(d.MaintenanceManifest.RunBefore),
	}
}

func (m maintenanceManifestConverter) ToExternalList(docs []*api.MaintenanceManifestDocument, nextLink string, clusterNamespaced bool) any {
	l := &MaintenanceManifestList{
		MaintenanceManifests: make([]*MaintenanceManifest, 0, len(docs)),
		NextLink:             nextLink,
	}

	for _, doc := range docs {
		l.MaintenanceManifests = append(l.MaintenanceManifests, m.ToExternal(doc, clusterNamespaced).(*MaintenanceManifest))
	}

	return l
}

func (m maintenanceManifestConverter) ToInternal(_i any, out *api.MaintenanceManifestDocument) {
	i := _i.(*MaintenanceManifest)

	out.ID = i.ID
	out.MaintenanceManifest.MaintenanceTaskID = api.MIMOTaskID(i.MaintenanceTaskID)
	out.MaintenanceManifest.CreatedBySchedule = api.MIMOScheduleID(i.CreatedBySchedule)
	out.MaintenanceManifest.Priority = i.Priority
	out.MaintenanceManifest.RunAfter = i.RunAfter
	out.MaintenanceManifest.RunBefore = i.RunBefore
	out.MaintenanceManifest.State = api.MaintenanceManifestState(i.State)
	out.MaintenanceManifest.StatusText = i.StatusText
}
