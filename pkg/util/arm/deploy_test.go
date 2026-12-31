package arm

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.uber.org/mock/gomock"

	"k8s.io/apimachinery/pkg/util/wait"

	mgmtfeatures "github.com/Azure/azure-sdk-for-go/services/resources/mgmt/2019-07-01/features"
	"github.com/Azure/go-autorest/autorest"
	"github.com/Azure/go-autorest/autorest/azure"

	mock_features "github.com/Azure/ARO-RP/pkg/util/mocks/azureclient/mgmt/features"
	utilerror "github.com/Azure/ARO-RP/test/util/error"
	testlog "github.com/Azure/ARO-RP/test/util/log"
)

const deploymentName = "test"

func TestDeployARMTemplate(t *testing.T) {
	ctx := context.Background()

	resourceGroup := "fakeResourceGroup"

	armTemplate := &Template{}
	params := map[string]any{}

	deployment := mgmtfeatures.Deployment{
		Properties: &mgmtfeatures.DeploymentProperties{
			Template:   armTemplate,
			Parameters: params,
			Mode:       mgmtfeatures.Incremental,
		},
	}

	activeErr := autorest.NewErrorWithError(azure.RequestError{
		ServiceError: &azure.ServiceError{Code: "DeploymentActive"},
	}, "", "", nil, "")

	for _, tt := range []struct {
		name    string
		mocks   func(*mock_features.MockDeploymentsClient)
		wantErr string
	}{
		{
			name: "Deployment successful with no errors",
			mocks: func(dc *mock_features.MockDeploymentsClient) {
				dc.EXPECT().
					CreateOrUpdateAndWait(ctx, resourceGroup, deploymentName, deployment).
					Return(nil)
			},
		},
		{
			name: "Deployment active error, then wait successfully",
			mocks: func(dc *mock_features.MockDeploymentsClient) {
				dc.EXPECT().
					CreateOrUpdateAndWait(ctx, resourceGroup, deploymentName, deployment).
					Return(activeErr)
				dc.EXPECT().
					Wait(ctx, resourceGroup, deploymentName).
					Return(nil)
			},
		},
		{
			name: "Deployment active error, then timeout",
			mocks: func(dc *mock_features.MockDeploymentsClient) {
				dc.EXPECT().
					CreateOrUpdateAndWait(ctx, resourceGroup, deploymentName, deployment).
					Return(activeErr)
				dc.EXPECT().
					Wait(ctx, resourceGroup, deploymentName).
					Return(wait.ErrorInterrupted(errors.New("timeout occurred")))
			},
			wantErr: "timeout occurred",
		},
		{
			name: "DetailedError which should be returned to user",
			mocks: func(dc *mock_features.MockDeploymentsClient) {
				dc.EXPECT().
					CreateOrUpdateAndWait(ctx, resourceGroup, deploymentName, deployment).
					Return(autorest.DetailedError{
						Original: &azure.ServiceError{
							Code: "AccountIsDisabled",
						},
					})
			},
			wantErr: `400: DeploymentFailed: : Deployment failed. Details: : : {"code":"AccountIsDisabled","message":"","target":null,"details":null,"innererror":null,"additionalInfo":null}`,
		},
		{
			name: "ServiceError which should be returned to user",
			mocks: func(dc *mock_features.MockDeploymentsClient) {
				dc.EXPECT().
					CreateOrUpdateAndWait(ctx, resourceGroup, deploymentName, deployment).
					Return(&azure.ServiceError{
						Code: "AccountIsDisabled",
					})
			},
			wantErr: `400: DeploymentFailed: : Deployment failed. Details: : : {"code":"AccountIsDisabled","message":"","target":null,"details":null,"innererror":null,"additionalInfo":null}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			controller := gomock.NewController(t)

			deploymentsClient := mock_features.NewMockDeploymentsClient(controller)
			tt.mocks(deploymentsClient)

			_, log := testlog.LogForTesting(t)

			err := DeployTemplate(ctx, log, deploymentsClient, resourceGroup, deploymentName, armTemplate, params)

			utilerror.AssertErrorMessage(t, err, tt.wantErr)
		})
	}
}

// must not be called with t.Parallel(); mutates package-level TransientBackoff
func TestDeployTemplateRetriesStorageAccountOperationInProgress(t *testing.T) {
	origBackoff := TransientBackoff
	TransientBackoff = wait.Backoff{Steps: 4, Duration: time.Millisecond, Factor: 2.0}
	defer func() { TransientBackoff = origBackoff }()

	ctx := context.Background()
	storageErr := &azure.ServiceError{
		Code:    "DeploymentFailed",
		Message: "At least one resource deployment operation failed.",
		Details: []map[string]any{
			{
				"code":    "Conflict",
				"message": "{\r\n \"error\": {\r\n \"code\": \"StorageAccountOperationInProgress\",\r\n \"message\": \"An operation is currently performing on this storage account that requires exclusive access.\"\r\n }\r\n}",
			},
		},
	}

	controller := gomock.NewController(t)
	deploymentsClient := mock_features.NewMockDeploymentsClient(controller)
	gomock.InOrder(
		deploymentsClient.EXPECT().CreateOrUpdateAndWait(ctx, "rg", deploymentName, gomock.Any()).Return(storageErr).Times(2),
		deploymentsClient.EXPECT().CreateOrUpdateAndWait(ctx, "rg", deploymentName, gomock.Any()).Return(nil),
	)

	_, log := testlog.LogForTesting(t)
	err := Retryable(ctx, func() error {
		return DeployTemplate(ctx, log, deploymentsClient, "rg", deploymentName, &Template{}, nil)
	}, log, "deploying base resources")
	utilerror.AssertErrorMessage(t, err, "")
}
