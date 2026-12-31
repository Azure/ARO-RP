package azureerrors

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/go-autorest/autorest"
	"github.com/Azure/go-autorest/autorest/azure"

	"github.com/Azure/ARO-RP/pkg/api"
)

// The tests in this file contain verbatim copies of errors returned from Azure
// transcribed using github.com/shurcooL/go-goon.  Consider these errors
// immutable, but feel free to add additional examples.  Rationale: it is really
// easy to introduce regressions here.

func TestIsAuthorizationError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil"},
		{name: "unrelated error", err: errors.New("operation failed")},
		{name: "forbidden message without SDK status", err: errors.New("403 Forbidden")},
		{name: "bare unauthorized status", err: &azcore.ResponseError{StatusCode: http.StatusUnauthorized}},
		{name: "throttling", err: &azcore.ResponseError{StatusCode: http.StatusTooManyRequests}},
		{
			name: "track2 forbidden with arbitrary code",
			err:  &azcore.ResponseError{StatusCode: http.StatusForbidden, ErrorCode: "SomePermissionError"},
			want: true,
		},
		{
			name: "wrapped track1 forbidden",
			err:  fmt.Errorf("reading identity: %w", autorest.DetailedError{StatusCode: http.StatusForbidden}),
			want: true,
		},
		{
			name: "authorization code without forbidden status",
			err:  &azcore.ResponseError{StatusCode: http.StatusBadRequest, ErrorCode: CODE_AUTHFAILED},
			want: true,
		},
		{
			name: "wrapped linked authorization code",
			err:  fmt.Errorf("updating identity: %w", &azcore.ResponseError{StatusCode: http.StatusBadRequest, ErrorCode: CODE_LINKEDAUTHFAILED}),
			want: true,
		},
		{
			name: "nested deployment authorization failure",
			err: &azure.ServiceError{
				Code: CODE_DEPLOYFAILED,
				Details: []map[string]any{{
					"code":    CODE_FORBIDDEN,
					"message": `{"error":{"code":"AuthorizationFailed"}}`,
				}},
			},
			want: true,
		},
		{
			name: "unauthorized client message",
			err:  errors.New("AADSTS700016: application not found"),
			want: true,
		},
		{
			name: "invalid secret message",
			err:  errors.New("AADSTS7000215: invalid client secret"),
			want: true,
		},
		{
			name: "deployment preflight missing permissions",
			err: autorest.DetailedError{Original: &azure.ServiceError{
				Code:    CODE_INVALIDTEMPL,
				Message: "Authorization failed for template resource 'identity'",
			}},
			want: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsAuthorizationError(tt.err); got != tt.want {
				t.Errorf("IsAuthorizationError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestHasAuthorizationFailedError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "Another error",
			err:  errors.New("something happened"),
		},
		{
			name: "Authorization Failed",
			err: autorest.DetailedError{
				Original: &azure.ServiceError{
					Code:    CODE_AUTHFAILED,
					Message: "The client 'a0f3c32d-647d-416c-8997-fb2463b1dcd5' with object id 'a0f3c32d-647d-416c-8997-fb2463b1dcd5' does not have authorization to perform action 'Microsoft.Resources/deployments/write' over scope '/subscriptions/447cf33b-a19b-42f7-ab5e-b0b6f7be7525/resourcegroups/jmintertest/providers/Microsoft.Resources/deployments/deployment' or the scope is invalid. If access was recently granted, please refresh your credentials.",
				},
				PackageType: "resources.DeploymentsClient",
				Method:      "CreateOrUpdate",
				StatusCode:  http.StatusForbidden,
				Message:     "Failure sending request",
				// Response omitted for brevity
			},
			want: true,
		},
		{
			name: "Non-deploy authorization Failed",
			err: autorest.DetailedError{
				Original: &azure.RequestError{
					DetailedError: autorest.DetailedError{
						StatusCode: "403",
					},
					ServiceError: &azure.ServiceError{
						Code:    CODE_AUTHFAILED,
						Message: "The client 'c78f37e4-e979-4b70-8055-d04f6e6c0302' with object id 'c78f37e4-e979-4b70-8055-d04f6e6c0302' does not have authorization to perform action 'Microsoft.Network/virtualNetworks/read' over scope '/subscriptions/46626fc5-476d-41ad-8c76-2ec49c6994eb/resourceGroups/v4-e2e-V36907046-centralus/providers/Microsoft.Network/virtualNetworks/dev-vnet' or the scope is invalid. If access was recently granted, please refresh your credentials.",
					},
				},
				PackageType: "network.VirtualNetworksClient",
				Method:      "Get",
				StatusCode:  http.StatusForbidden,
				Message:     "Failure responding to request",
				// Response omitted for brevity
			},
			want: true,
		},
		{
			name: "Nested authorization failed",
			err: &azure.ServiceError{
				Code:    CODE_DEPLOYFAILED,
				Message: "At least one resource deployment operation failed. Please list deployment operations for details. Please see https://aka.ms/DeployOperations for usage details.",
				Details: []map[string]any{
					{
						"code":    "Forbidden",
						"message": "{\r\n  \"error\": {\r\n    \"code\": \"AuthorizationFailed\",\r\n    \"message\": \"The client 'a0f3c32d-647d-416c-8997-fb2463b1dcd5' with object id 'a0f3c32d-647d-416c-8997-fb2463b1dcd5' does not have authorization to perform action 'Microsoft.Storage/storageAccounts/write' over scope '/subscriptions/225e02bc-43d0-43d1-a01a-17e584a4ef69/resourceGroups/test' or the scope is invalid. If access was recently granted, please refresh your credentials.\"\r\n  }\r\n}",
					},
				},
			},
			want: true,
		},
		{
			name: "azcore ResponseError with AuthorizationFailed",
			err: &azcore.ResponseError{
				StatusCode: http.StatusForbidden,
				ErrorCode:  CODE_AUTHFAILED,
				RawResponse: &http.Response{
					StatusCode: http.StatusForbidden,
				},
			},
			want: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := HasAuthorizationFailedError(tt.err)
			if got != tt.want {
				t.Error(got)
			}
		})
	}
}

func TestIsDeploymentActiveError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "Another error",
			err:  errors.New("something happened"),
		},
		{
			name: "Deployment active",
			err: autorest.DetailedError{
				Original: azure.RequestError{
					ServiceError: &azure.ServiceError{
						Code:    CODE_DEPLOYACTIVE,
						Message: "Unable to edit or replace deployment 'deployment': previous deployment from '4/4/2020 2:17:07 AM' is still active (expiration time is '4/11/2020 2:17:01 AM'). Please see https://aka.ms/arm-deploy for usage details.",
					},
				},
				PackageType: "resources.DeploymentsClient",
				Method:      "CreateOrUpdate",
				Message:     "Failure sending request",
			},
			want: true,
		},
		{
			name: "azcore ResponseError with DeploymentActive",
			err: &azcore.ResponseError{
				ErrorCode: CODE_DEPLOYACTIVE,
			},
			want: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := IsDeploymentActiveError(autorest.NewErrorWithError(tt.err, "", "", nil, ""))
			if got != tt.want {
				t.Error(got)
			}
		})
	}
}

func TestIsDeploymentMissingPermissionsError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "Another error",
			err:  errors.New("something happened"),
		},
		{
			name: "Missing RoleAssignment",
			err: autorest.DetailedError{
				PackageType: "features.DeploymentsClient",
				Method:      "CreateOrUpdate",
				Message:     "Failure sending request",
				Original: &azure.ServiceError{
					Code:    CODE_INVALIDTEMPL,
					Message: "The template deployment failed with error: 'Authorization failed for template resource '$RESOURCE' of type 'Microsoft.Authorization/roleAssignments'. The client '$CLIENT' with object id '$CLIENT' does not have permission to perform action '$ACTION' at scope '$SCOPE'.'.",
				},
			},
			want: true,
		},
		{
			name: "azcore ResponseError with InvalidTemplateDeployment",
			err: &azcore.ResponseError{
				ErrorCode: CODE_INVALIDTEMPL,
			},
			// We want false because it's missing the "Authorization failed for
			// template resource" message.
			want: false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := IsDeploymentMissingPermissionsError(autorest.NewErrorWithError(tt.err, "", "", nil, ""))
			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

// TestIsVMSKUError tests detection of VM SKU availability errors.
// Azure Resource Manager error codes: https://learn.microsoft.com/en-us/azure/azure-resource-manager/troubleshooting/error-sku-not-available
// ARO RP validation uses InvalidParameter with SKU in the message.
func TestIsVMSKUError(t *testing.T) {
	for _, tt := range []struct {
		name            string
		err             error
		wantIsVMError   bool
		wantProfileType VMProfileType
	}{
		{
			name:            "nil error",
			err:             nil,
			wantIsVMError:   false,
			wantProfileType: VMProfileUnknown,
		},
		{
			name:            "non-VM error",
			err:             errors.New("some random error"),
			wantIsVMError:   false,
			wantProfileType: VMProfileUnknown,
		},
		{
			name:            "InvalidParameter without SKU",
			err:             errors.New("Code=\"InvalidParameter\" Message=\"Some other parameter issue\""),
			wantIsVMError:   false,
			wantProfileType: VMProfileUnknown,
		},
		{
			name:            "InvalidParameter SKU error - worker profile",
			err:             errors.New("Code=\"InvalidParameter\" Message=\"The selected SKU 'Standard_D4s_v5' is restricted\" Target=\"properties.workerProfiles[0].VMSize\""),
			wantIsVMError:   true,
			wantProfileType: VMProfileWorker,
		},
		{
			name:            "InvalidParameter SKU error - master profile lowercase",
			err:             errors.New("Code=\"InvalidParameter\" Message=\"The selected SKU 'Standard_D8s_v5' is restricted\" Target=\"properties.masterProfile.VMSize\""),
			wantIsVMError:   true,
			wantProfileType: VMProfileMaster,
		},
		{
			name:            "InvalidParameter SKU error - master profile uppercase",
			err:             errors.New("Code=\"InvalidParameter\" Message=\"The selected SKU 'Standard_D8s_v5' is restricted\" Target=\"properties.MasterProfile.VMSize\""),
			wantIsVMError:   true,
			wantProfileType: VMProfileMaster,
		},
		{
			name:            "InvalidParameter SKU error - no profile info",
			err:             errors.New("Code=\"InvalidParameter\" Message=\"The selected SKU is restricted in this region\""),
			wantIsVMError:   true,
			wantProfileType: VMProfileUnknown,
		},
		{
			name:            "SkuNotAvailable error",
			err:             errors.New("Code=\"SkuNotAvailable\" Message=\"The requested size for resource is currently not available\""),
			wantIsVMError:   true,
			wantProfileType: VMProfileUnknown,
		},
		{
			name:            "SkuNotAvailable error - worker profile",
			err:             errors.New("Code=\"SkuNotAvailable\" Target=\"properties.workerProfiles[0].VMSize\""),
			wantIsVMError:   true,
			wantProfileType: VMProfileWorker,
		},
		{
			name:            "NotAvailableForSubscription error",
			err:             errors.New("Restrictions: NotAvailableForSubscription, type: Zone, locations: westeurope"),
			wantIsVMError:   true,
			wantProfileType: VMProfileUnknown,
		},
		{
			name:            "size not available in location",
			err:             errors.New("The requested size for resource is currently not available in location 'westeurope'"),
			wantIsVMError:   true,
			wantProfileType: VMProfileUnknown,
		},
		{
			name:            "generic deployment error - not a SKU error",
			err:             errors.New("Code=\"DeploymentFailed\" Message=\"Deployment failed\""),
			wantIsVMError:   false,
			wantProfileType: VMProfileUnknown,
		},
		{
			name:            "authorization error - not a SKU error",
			err:             errors.New("Code=\"AuthorizationFailed\" Message=\"The client does not have authorization\""),
			wantIsVMError:   false,
			wantProfileType: VMProfileUnknown,
		},
		{
			name: "azcore ResponseError with SkuNotAvailable",
			err: &azcore.ResponseError{
				ErrorCode: CODE_SKUNOTAVAILABLE,
			},
			wantIsVMError:   true,
			wantProfileType: VMProfileUnknown,
		},
		{
			name: "autorest DetailedError with SkuNotAvailable ServiceError",
			err: autorest.DetailedError{
				Original: &azure.ServiceError{
					Code:    CODE_SKUNOTAVAILABLE,
					Message: "The requested size for resource is currently not available in location 'eastus'",
				},
			},
			wantIsVMError:   true,
			wantProfileType: VMProfileUnknown,
		},
		{
			name: "autorest DetailedError with InvalidParameter SKU ServiceError - worker",
			err: autorest.DetailedError{
				Original: &azure.ServiceError{
					Code:    CODE_INVALIDPARAM,
					Message: "The selected SKU 'Standard_D4s_v5' is restricted for workerProfiles[0].VMSize",
				},
			},
			wantIsVMError:   true,
			wantProfileType: VMProfileWorker,
		},
		{
			name:            "QuotaExceeded error - string contains",
			err:             errors.New("Code=\"QuotaExceeded\" Message=\"Operation could not be completed as it results in exceeding approved standardDSv5Family Cores quota\""),
			wantIsVMError:   true,
			wantProfileType: VMProfileUnknown,
		},
		{
			name:            "QuotaExceeded error - master profile",
			err:             errors.New("Code=\"QuotaExceeded\" Message=\"Operation could not be completed as it results in exceeding approved standardDSv5Family Cores quota\" Target=\"properties.masterProfile.VMSize\""),
			wantIsVMError:   true,
			wantProfileType: VMProfileMaster,
		},
		{
			name: "azcore ResponseError with QuotaExceeded",
			err: &azcore.ResponseError{
				ErrorCode: CODE_QUOTAEXCEEDED,
			},
			wantIsVMError:   true,
			wantProfileType: VMProfileUnknown,
		},
		{
			name: "autorest DetailedError with QuotaExceeded ServiceError",
			err: autorest.DetailedError{
				Original: &azure.ServiceError{
					Code:    CODE_QUOTAEXCEEDED,
					Message: "Operation could not be completed as it results in exceeding approved standardDSv5Family Cores quota",
				},
			},
			wantIsVMError:   true,
			wantProfileType: VMProfileUnknown,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gotIsVMError, gotProfileType := IsVMSKUError(tt.err)

			if gotIsVMError != tt.wantIsVMError {
				t.Errorf("IsVMSKUError() isVMError = %v, want %v", gotIsVMError, tt.wantIsVMError)
			}
			if gotProfileType != tt.wantProfileType {
				t.Errorf("IsVMSKUError() profileType = %v, want %v", gotProfileType, tt.wantProfileType)
			}
		})
	}
}

func TestIsStatusCodeError(t *testing.T) {
	for _, tt := range []struct {
		name       string
		err        error
		statusCode int
		want       bool
	}{
		{
			name:       "nil error",
			err:        nil,
			statusCode: http.StatusNotFound,
			want:       false,
		},
		{
			name:       "unrelated error",
			err:        errors.New("something happened"),
			statusCode: http.StatusNotFound,
			want:       false,
		},
		{
			name: "autorest DetailedError matching status code",
			err: autorest.DetailedError{
				StatusCode: http.StatusNotFound,
			},
			statusCode: http.StatusNotFound,
			want:       true,
		},
		{
			name: "autorest DetailedError non-matching status code",
			err: autorest.DetailedError{
				StatusCode: http.StatusConflict,
			},
			statusCode: http.StatusNotFound,
			want:       false,
		},
		{
			name: "azcore ResponseError matching status code",
			err: &azcore.ResponseError{
				StatusCode: http.StatusNotFound,
			},
			statusCode: http.StatusNotFound,
			want:       true,
		},
		{
			name: "azcore ResponseError non-matching status code",
			err: &azcore.ResponseError{
				StatusCode: http.StatusConflict,
			},
			statusCode: http.StatusNotFound,
			want:       false,
		},
		{
			name: "autorest DetailedError wrapping azcore ResponseError uses outer status code",
			err: autorest.DetailedError{
				StatusCode: http.StatusForbidden,
				Original: &azcore.ResponseError{
					StatusCode: http.StatusNotFound,
				},
			},
			statusCode: http.StatusForbidden,
			want:       true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := isStatusCodeError(tt.err, tt.statusCode)
			if got != tt.want {
				t.Errorf("isStatusCodeError() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsStatusConflictError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "Another error",
			err:  errors.New("something happened"),
		},
		{
			name: "autorest detailederror",
			err: autorest.DetailedError{
				StatusCode: http.StatusConflict,
			},
			want: true,
		},
		{
			name: "azcore ResponseError",
			err: &azcore.ResponseError{
				StatusCode: http.StatusConflict,
			},
			want: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := IsStatusConflictError(tt.err)
			if got != tt.want {
				t.Error(got)
			}
		})
	}
}

func TestIsStatusUnauthorizedError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "Another error",
			err:  errors.New("something happened"),
		},
		{
			name: "autorest detailederror",
			err: autorest.DetailedError{
				StatusCode: http.StatusUnauthorized,
			},
			want: true,
		},
		{
			name: "azcore ResponseError",
			err: &azcore.ResponseError{
				StatusCode: http.StatusUnauthorized,
			},
			want: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := IsStatusUnauthorizedError(tt.err)
			if got != tt.want {
				t.Error(got)
			}
		})
	}
}

func TestIsStatusForbiddenError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "Another error",
			err:  errors.New("something happened"),
		},
		{
			name: "autorest detailederror",
			err: autorest.DetailedError{
				StatusCode: http.StatusForbidden,
			},
			want: true,
		},
		{
			name: "azcore ResponseError",
			err: &azcore.ResponseError{
				StatusCode: http.StatusForbidden,
			},
			want: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := IsStatusForbiddenError(tt.err)
			if got != tt.want {
				t.Error(got)
			}
		})
	}
}

func TestIsFederatedIdentityCredentialWriteForbiddenError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "federated identity credential write is forbidden",
			err:  errors.New("the client does not have authorization to perform action 'Microsoft.ManagedIdentity/userAssignedIdentities/federatedIdentityCredentials/write' over the requested scope"),
			want: true,
		},
		{
			name: "different action is forbidden",
			err:  errors.New("the client does not have authorization to perform action 'Microsoft.ManagedIdentity/userAssignedIdentities/read' over the requested scope"),
		},
		{
			name: "unrelated error",
			err:  errors.New("something happened"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := IsFederatedIdentityCredentialWriteForbiddenError(tt.err)
			if got != tt.want {
				t.Errorf("IsFederatedIdentityCredentialWriteForbiddenError() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsRetryableError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil error",
		},
		{
			name: "generic error",
			err:  errors.New("something happened"),
		},
		{
			name: "autorest 429",
			err: autorest.DetailedError{
				StatusCode: http.StatusTooManyRequests,
			},
			want: true,
		},
		{
			name: "azcore 429",
			err: &azcore.ResponseError{
				StatusCode: http.StatusTooManyRequests,
			},
			want: true,
		},
		{
			name: "autorest transient 409 with Please retry later",
			err: autorest.DetailedError{
				StatusCode: http.StatusConflict,
				Original:   errors.New(`Code="ConflictingConcurrentWriteNotAllowed" Message="The operation was interrupted by a conflicting concurrent write on the same entity. Please retry later."`),
			},
			want: true,
		},
		{
			name: "azcore transient 409 with Please retry later",
			err: &azcore.ResponseError{
				StatusCode: http.StatusConflict,
				RawResponse: &http.Response{
					StatusCode: http.StatusConflict,
					Body:       io.NopCloser(strings.NewReader(`{"code":"ConflictingConcurrentWriteNotAllowed","message":"Please retry later."}`)),
				},
				ErrorCode: "ConflictingConcurrentWriteNotAllowed",
			},
			want: true,
		},
		{
			name: "azcore LRO failure 200 with Please retry later",
			err: &azcore.ResponseError{
				StatusCode: http.StatusOK,
				RawResponse: &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"status":"Failed","error":{"code":"RegistrationOfImplicitNicViaArmFailed","message":"Registration of implicit NIC failed with error: ConflictingConcurrentWriteNotAllowed, message: The operation was interrupted by a conflicting concurrent write on the same entity. Please retry later."}}`)),
				},
				ErrorCode: "RegistrationOfImplicitNicViaArmFailed",
			},
			want: true,
		},
		{
			name: "azcore 409 without Please retry later (not retryable)",
			err: &azcore.ResponseError{
				StatusCode: http.StatusConflict,
				RawResponse: &http.Response{
					StatusCode: http.StatusConflict,
				},
				ErrorCode: "ConflictingConcurrentWriteNotAllowed",
			},
		},
		{
			name: "azcore 409 with Retry-After header",
			err: &azcore.ResponseError{
				StatusCode: http.StatusConflict,
				RawResponse: &http.Response{
					StatusCode: http.StatusConflict,
					Header:     http.Header{"Retry-After": []string{"5"}},
				},
				ErrorCode: "CanceledAndSupersededDueToAnotherOperation",
			},
			want: true,
		},
		{
			name: "autorest 409 with Retry-After header",
			err: autorest.DetailedError{
				StatusCode: http.StatusConflict,
				Original:   errors.New(`Code="CanceledAndSupersededDueToAnotherOperation" Message="Operation was canceled."`),
				Response: &http.Response{
					StatusCode: http.StatusConflict,
					Header:     http.Header{"Retry-After": []string{"5"}},
				},
			},
			want: true,
		},
		{
			name: "azcore non-409 with Retry-After header",
			err: &azcore.ResponseError{
				StatusCode: http.StatusInternalServerError,
				RawResponse: &http.Response{
					StatusCode: http.StatusInternalServerError,
					Header:     http.Header{"Retry-After": []string{"5"}},
				},
			},
			want: true,
		},
		{
			name: "autorest non-409 with Retry-After header",
			err: autorest.DetailedError{
				StatusCode: http.StatusInternalServerError,
				Response: &http.Response{
					StatusCode: http.StatusInternalServerError,
					Header:     http.Header{"Retry-After": []string{"5"}},
				},
			},
			want: true,
		},
		{
			name: "autorest LRO failure 200 with Please retry later",
			err: autorest.DetailedError{
				StatusCode: http.StatusOK,
				Original:   errors.New(`Code="RegistrationOfImplicitNicViaArmFailed" Message="Registration of implicit NIC failed with error: ConflictingConcurrentWriteNotAllowed, message: The operation was interrupted by a conflicting concurrent write on the same entity. Please retry later."`),
			},
			want: true,
		},
		{
			name: "autorest permanent 409 without Please retry later",
			err: autorest.DetailedError{
				StatusCode: http.StatusConflict,
				Original:   errors.New(`Code="ScopeLocked" Message="The scope is locked."`),
			},
		},
		{
			name: "error containing RetryableError",
			err:  errors.New("RetryableError: something"),
			want: true,
		},
		{
			name: "api.CloudError 429 (storage throttling)",
			err:  &api.CloudError{StatusCode: http.StatusTooManyRequests},
			want: true,
		},
		{
			name: "api.CloudError DeploymentFailed wrapping StorageAccountOperationInProgress",
			err: &api.CloudError{
				StatusCode: http.StatusBadRequest,
				CloudErrorBody: &api.CloudErrorBody{
					Code:    api.CloudErrorCodeDeploymentFailed,
					Message: "Deployment failed.",
					Details: []api.CloudErrorBody{
						{
							Message: `{"code":"DeploymentFailed","message":"At least one resource deployment operation failed.","target":null,"details":[{"code":"Conflict","message":"{\r\n \"error\": {\r\n \"code\": \"StorageAccountOperationInProgress\",\r\n \"message\": \"An operation is currently performing on this storage account that requires exclusive access.\"\r\n }\r\n}"}],"innererror":null,"additionalInfo":null}`,
						},
					},
				},
			},
			want: true,
		},
		{
			name: "api.CloudError DeploymentFailed wrapping another conflict (not retryable)",
			err: &api.CloudError{
				StatusCode: http.StatusBadRequest,
				CloudErrorBody: &api.CloudErrorBody{
					Code:    api.CloudErrorCodeDeploymentFailed,
					Message: "Deployment failed.",
					Details: []api.CloudErrorBody{
						{
							Message: `{"code":"DeploymentFailed","details":[{"code":"Conflict","message":"{\"error\":{\"code\":\"StorageAccountAlreadyTaken\"}}"}]}`,
						},
					},
				},
			},
		},
		{
			name: "autorest 409 StorageAccountOperationInProgress without Retry-After",
			err: autorest.DetailedError{
				StatusCode: http.StatusConflict,
				Original:   errors.New(`Code="StorageAccountOperationInProgress" Message="An operation is currently performing on this storage account that requires exclusive access."`),
			},
			want: true,
		},
		{
			name: "AADSTS7000215 invalid client secret",
			err:  errors.New("AADSTS7000215: Invalid client secret is provided"),
			want: true,
		},
		{
			name: "AADSTS7000216 missing required parameters",
			err:  errors.New("AADSTS7000216: Missing required parameters"),
			want: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := IsRetryableError(tt.err)
			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestResourceGroupsFromError(t *testing.T) {
	for _, tt := range []struct {
		name    string
		err     error
		wantRGs []string
	}{
		{
			name: "nil error",
			err:  nil,
		},
		{
			name: "error with no resource group info",
			err:  errors.New("something went wrong"),
		},
		{
			name: "response URL returns single resource group",
			err: autorest.DetailedError{
				StatusCode: http.StatusForbidden,
				Response: &http.Response{
					Request: &http.Request{
						URL: &url.URL{
							Path: "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/aro-managed-rg/providers/Microsoft.Network/loadBalancers/lb",
						},
					},
				},
			},
			wantRGs: []string{"aro-managed-rg"},
		},
		{
			name: "azcore response URL returns single resource group",
			err: &azcore.ResponseError{
				StatusCode: http.StatusConflict,
				ErrorCode:  "Conflict",
				RawResponse: &http.Response{
					Request: &http.Request{
						URL: &url.URL{
							Path: "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/my-cluster-rg/providers/Microsoft.Network/publicIPAddresses/pip1",
						},
					},
				},
			},
			wantRGs: []string{"my-cluster-rg"},
		},
		{
			name: "response URL takes precedence over message",
			err: autorest.DetailedError{
				Original: &azure.ServiceError{
					Code:    CODE_AUTHFAILED,
					Message: "over scope '/subscriptions/sub/resourceGroups/rg-from-message/providers/...'",
				},
				Response: &http.Response{
					Request: &http.Request{
						URL: &url.URL{
							Path: "/subscriptions/sub/resourceGroups/rg-from-url/providers/Microsoft.Network/loadBalancers/lb",
						},
					},
				},
			},
			wantRGs: []string{"rg-from-url"},
		},
		{
			name: "azcore ResponseError with no request in response",
			err: &azcore.ResponseError{
				StatusCode: http.StatusForbidden,
				ErrorCode:  CODE_AUTHFAILED,
				RawResponse: &http.Response{
					StatusCode: http.StatusForbidden,
				},
			},
		},
		{
			name: "message fallback returns single resource group",
			err: autorest.DetailedError{
				Original: &azure.ServiceError{
					Code:    CODE_AUTHFAILED,
					Message: "does not have authorization over scope '/subscriptions/sub/resourceGroups/aro-managed-rg/providers/Microsoft.Network/loadBalancers/lb'",
				},
				StatusCode: http.StatusForbidden,
			},
			wantRGs: []string{"aro-managed-rg"},
		},
		{
			name: "message with multiple resource groups returns all",
			err: autorest.DetailedError{
				Original: &azure.ServiceError{
					Code:    CODE_AUTHFAILED,
					Message: "principal '/subscriptions/sub/resourceGroups/customer-vnet-rg/providers/Microsoft.Network/virtualNetworks/vnet' does not have authorization over scope '/subscriptions/sub/resourceGroups/aro-managed-rg/providers/Microsoft.Network/loadBalancers/lb'",
				},
				StatusCode: http.StatusForbidden,
			},
			wantRGs: []string{"customer-vnet-rg", "aro-managed-rg"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gotRGs := ResourceGroupsFromError(tt.err)
			if len(gotRGs) != len(tt.wantRGs) {
				t.Errorf("ResourceGroupsFromError() = %v, want %v", gotRGs, tt.wantRGs)
				return
			}
			for i := range gotRGs {
				if gotRGs[i] != tt.wantRGs[i] {
					t.Errorf("ResourceGroupsFromError()[%d] = %q, want %q", i, gotRGs[i], tt.wantRGs[i])
				}
			}
		})
	}
}

func Test_isQuotaOperationNotAllowed(t *testing.T) {
	for _, tt := range []struct {
		name string
		msg  string
		want bool
	}{
		{
			name: "empty string",
			msg:  "",
			want: false,
		},
		{
			name: "bare OperationNotAllowed without quota wording",
			msg:  `RESPONSE 409, ERROR CODE: OperationNotAllowed, Message: Some generic denial`,
			want: false,
		},
		{
			name: "OperationNotAllowed with quota keyword",
			msg:  `RESPONSE 409, ERROR CODE: OperationNotAllowed, Message: Operation could not be completed as it results in exceeding approved standardDSv5Family Cores quota`,
			want: true,
		},
		{
			name: "OperationNotAllowed with Cores keyword",
			msg:  `OperationNotAllowed: exceeding approved standardDSv5Family Cores`,
			want: true,
		},
		{
			name: "OperationNotAllowed with Current Limit keyword",
			msg:  `OperationNotAllowed: Current Limit: 200, Current Usage: 200`,
			want: true,
		},
		{
			name: "OperationNotAllowed with New Limit Required keyword",
			msg:  `OperationNotAllowed: (Minimum) New Limit Required: 204`,
			want: true,
		},
		{
			name: "quota keyword without OperationNotAllowed",
			msg:  `Some other error with Cores quota exceeded`,
			want: false,
		},
		{
			name: "realistic Azure quota error",
			msg:  `{"error":{"code":"OperationNotAllowed","message":"Operation could not be completed as it results in exceeding approved standardDSv5Family Cores quota. Additional details - Deployment Model: Resource Manager, Location: centralus, Current Limit: 200, Current Usage: 200, Additional Required: 4, (Minimum) New Limit Required: 204."}}`,
			want: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := isQuotaOperationNotAllowed(tt.msg)
			if got != tt.want {
				t.Errorf("isQuotaOperationNotAllowed(%q) = %v, want %v", tt.msg, got, tt.want)
			}
		})
	}
}

func TestContainsVMSKUErrorMessage(t *testing.T) {
	for _, tt := range []struct {
		name string
		msg  string
		want bool
	}{
		{
			name: "empty string",
			msg:  "",
			want: false,
		},
		{
			name: "generic error",
			msg:  "some random error message",
			want: false,
		},
		{
			name: "SkuNotAvailable",
			msg:  `Code="SkuNotAvailable" Message="The requested size is not available"`,
			want: true,
		},
		{
			name: "NotAvailableForSubscription",
			msg:  `Restrictions: NotAvailableForSubscription, type: Zone`,
			want: true,
		},
		{
			name: "QuotaExceeded",
			msg:  `Code="QuotaExceeded" Message="Exceeded cores quota"`,
			want: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ContainsVMSKUErrorMessage(tt.msg)
			if got != tt.want {
				t.Errorf("ContainsVMSKUErrorMessage(%q) = %v, want %v", tt.msg, got, tt.want)
			}
		})
	}
}

func TestIsVMSKUError_OperationNotAllowed(t *testing.T) {
	for _, tt := range []struct {
		name            string
		err             error
		wantIsVMError   bool
		wantProfileType VMProfileType
	}{
		{
			name:            "OperationNotAllowed with quota wording - string error",
			err:             errors.New(`Code="OperationNotAllowed" Message="Operation could not be completed as it results in exceeding approved standardDSv5Family Cores quota. Current Limit: 200"`),
			wantIsVMError:   true,
			wantProfileType: VMProfileUnknown,
		},
		{
			name:            "OperationNotAllowed with quota wording and worker profile",
			err:             errors.New(`Code="OperationNotAllowed" Message="exceeding approved Cores quota" Target="properties.workerProfiles[0].VMSize"`),
			wantIsVMError:   true,
			wantProfileType: VMProfileWorker,
		},
		{
			name:            "OperationNotAllowed without quota wording",
			err:             errors.New(`Code="OperationNotAllowed" Message="Some generic operation not allowed"`),
			wantIsVMError:   false,
			wantProfileType: VMProfileUnknown,
		},
		{
			name: "azcore ResponseError with OperationNotAllowed but no quota message",
			err: &azcore.ResponseError{
				StatusCode: http.StatusConflict,
				ErrorCode:  CODE_OPERATIONNOTALLOWED,
				RawResponse: &http.Response{
					StatusCode: http.StatusConflict,
				},
			},
			wantIsVMError:   false,
			wantProfileType: VMProfileUnknown,
		},
		{
			name: "autorest DetailedError with OperationNotAllowed and quota in ServiceError message",
			err: autorest.DetailedError{
				Original: &azure.ServiceError{
					Code:    CODE_OPERATIONNOTALLOWED,
					Message: "Operation could not be completed as it results in exceeding approved standardDSv5Family Cores quota. Current Limit: 200, Current Usage: 200",
				},
			},
			wantIsVMError:   true,
			wantProfileType: VMProfileUnknown,
		},
		{
			name: "autorest DetailedError with OperationNotAllowed but no quota wording",
			err: autorest.DetailedError{
				Original: &azure.ServiceError{
					Code:    CODE_OPERATIONNOTALLOWED,
					Message: "The operation is not allowed on this resource",
				},
			},
			wantIsVMError:   false,
			wantProfileType: VMProfileUnknown,
		},
		{
			name: "autorest RequestError with OperationNotAllowed and quota message",
			err: autorest.DetailedError{
				Original: &azure.RequestError{
					ServiceError: &azure.ServiceError{
						Code:    CODE_OPERATIONNOTALLOWED,
						Message: "exceeding approved standardDSv5Family Cores quota. Current Limit: 200",
					},
				},
			},
			wantIsVMError:   true,
			wantProfileType: VMProfileUnknown,
		},
		{
			name:            "sanitized CloudError with QuotaExceeded from worker condition",
			err:             errors.New(`500: QuotaExceeded: properties.workerProfiles[0].VMSize: Worker VM quota or capacity error detected`),
			wantIsVMError:   true,
			wantProfileType: VMProfileWorker,
		},
		{
			name:            "generic minimumWorkerNodesReady timeout does not trigger VM-size retry",
			err:             errors.New("500: DeploymentFailed: : Minimum number of worker nodes have not been successfully created. Please retry, and if the issue persists, raise an Azure support ticket"),
			wantIsVMError:   false,
			wantProfileType: VMProfileUnknown,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gotIsVMError, gotProfileType := IsVMSKUError(tt.err)
			if gotIsVMError != tt.wantIsVMError {
				t.Errorf("IsVMSKUError() isVMError = %v, want %v", gotIsVMError, tt.wantIsVMError)
			}
			if gotProfileType != tt.wantProfileType {
				t.Errorf("IsVMSKUError() profileType = %v, want %v", gotProfileType, tt.wantProfileType)
			}
		})
	}
}

func TestIsManagedResourceGroupError(t *testing.T) {
	for _, tt := range []struct {
		name       string
		err        error
		managedRG  string
		wantResult bool
	}{
		{
			name:       "nil error returns false",
			managedRG:  "aro-managed-rg",
			err:        nil,
			wantResult: false,
		},
		{
			name:      "matches managed resource group",
			managedRG: "aro-managed-rg",
			err: autorest.DetailedError{
				StatusCode: http.StatusForbidden,
				Response: &http.Response{
					Request: &http.Request{
						URL: &url.URL{
							Path: "/subscriptions/sub/resourceGroups/aro-managed-rg/providers/Microsoft.Network/loadBalancers/lb",
						},
					},
				},
			},
			wantResult: true,
		},
		{
			name:      "does not match customer resource group",
			managedRG: "aro-managed-rg",
			err: autorest.DetailedError{
				StatusCode: http.StatusForbidden,
				Response: &http.Response{
					Request: &http.Request{
						URL: &url.URL{
							Path: "/subscriptions/sub/resourceGroups/customer-vnet-rg/providers/Microsoft.Network/virtualNetworks/vnet",
						},
					},
				},
			},
			wantResult: false,
		},
		{
			name:      "case-insensitive match",
			managedRG: "ARO-Managed-RG",
			err: autorest.DetailedError{
				StatusCode: http.StatusNotFound,
				Response: &http.Response{
					Request: &http.Request{
						URL: &url.URL{
							Path: "/subscriptions/sub/resourceGroups/aro-managed-rg/providers/Microsoft.Storage/storageAccounts/sa",
						},
					},
				},
			},
			wantResult: true,
		},
		{
			name:      "multiple resource groups matches managed RG appearing second",
			managedRG: "aro-managed-rg",
			err: autorest.DetailedError{
				Original: &azure.ServiceError{
					Code:    CODE_AUTHFAILED,
					Message: "principal '/subscriptions/sub/resourceGroups/customer-vnet-rg/providers/Microsoft.Network/virtualNetworks/vnet' does not have authorization over scope '/subscriptions/sub/resourceGroups/aro-managed-rg/providers/Microsoft.Network/loadBalancers/lb'",
				},
				StatusCode: http.StatusForbidden,
			},
			wantResult: true,
		},
		{
			name:      "multiple resource groups none match managed RG",
			managedRG: "aro-managed-rg",
			err: autorest.DetailedError{
				Original: &azure.ServiceError{
					Code:    CODE_AUTHFAILED,
					Message: "principal '/subscriptions/sub/resourceGroups/customer-vnet-rg/providers/Microsoft.Network/virtualNetworks/vnet' does not have authorization over scope '/subscriptions/sub/resourceGroups/other-rg/providers/Microsoft.Network/loadBalancers/lb'",
				},
				StatusCode: http.StatusForbidden,
			},
			wantResult: false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := IsManagedResourceGroupError(tt.err, tt.managedRG)
			if got != tt.wantResult {
				t.Errorf("IsManagedResourceGroupError() = %v, want %v", got, tt.wantResult)
			}
		})
	}
}
