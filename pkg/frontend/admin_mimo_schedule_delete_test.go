package frontend

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/Azure/ARO-RP/pkg/api"
	"github.com/Azure/ARO-RP/pkg/metrics/noop"
	testdatabase "github.com/Azure/ARO-RP/test/database"
)

func TestMIMODeleteSchedule(t *testing.T) {
	ctx := context.Background()

	type test struct {
		name           string
		scheduleID     string
		fixtures       func(f *testdatabase.Fixture)
		wantStatusCode int
		wantResponse   []byte
		wantResult     func(c *testdatabase.Checker)
		wantError      string
	}

	for _, tt := range []*test{
		{
			name:           "not found",
			scheduleID:     "00000000-0000-0000-0000-000000000000",
			wantStatusCode: http.StatusNotFound,
			wantError:      "404: NotFound: : schedule '00000000-0000-0000-0000-000000000000' not found: 404 : ",
		},
		{
			name:       "delete successfully",
			scheduleID: "08080808-0808-0808-0808-080808080001",
			fixtures: func(f *testdatabase.Fixture) {
				f.AddMaintenanceScheduleDocuments(&api.MaintenanceScheduleDocument{
					ID: "08080808-0808-0808-0808-080808080001",
					MaintenanceSchedule: api.MaintenanceSchedule{
						MaintenanceTaskID: "exampletask",
						State:             api.MaintenanceScheduleStateEnabled,
						Schedule:          "*-*-* 00:00:00",
						LookForwardCount:  1,
					},
				})
			},
			wantResult: func(c *testdatabase.Checker) {
			},
			wantResponse:   []byte("{}\n"),
			wantStatusCode: http.StatusOK,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := func() time.Time { return time.Unix(1000, 0) }

			ti := newTestInfra(t).WithMaintenanceSchedules(now)
			defer ti.done()

			err := ti.buildFixtures(tt.fixtures)
			if err != nil {
				t.Fatal(err)
			}

			if tt.wantResult != nil {
				tt.wantResult(ti.checker)
			}

			f, err := NewFrontend(ctx, ti.auditLog, ti.log, ti.otelAudit, ti.env, ti.dbGroup, api.APIs, &noop.Noop{}, &noop.Noop{}, testdatabase.NewFakeAEAD(), nil, nil, nil, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}

			go f.Run(ctx, nil, nil)

			resp, b, err := ti.request(http.MethodDelete,
				fmt.Sprintf("https://server/admin/maintenanceschedules/%s", tt.scheduleID),
				http.Header{
					"Referer": []string{"https://mockrefererhost/"},
				}, nil)
			if err != nil {
				t.Fatal(err)
			}

			err = validateResponse(resp, b, tt.wantStatusCode, tt.wantError, tt.wantResponse)
			if err != nil {
				t.Error(err)
			}

			for _, err := range ti.checker.CheckMaintenanceSchedules(ti.maintenanceSchedulesClient) {
				t.Error(err)
			}
		})
	}
}
