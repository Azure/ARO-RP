package azureerrors

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/go-autorest/autorest"
	"github.com/Azure/go-autorest/autorest/azure"

	"github.com/Azure/ARO-RP/pkg/api"
)

// transientConflictBody is the ARM body text for transient 409s; undocumented, observed in production.
const transientConflictBody = "Please retry later"

// storageAccountOperationInProgress is the Storage RP code for a transient 409 returned while another
// operation holds exclusive access to the account. Inside a template deployment it is only visible in
// the nested error text, because the deployment itself fails with DeploymentFailed.
const storageAccountOperationInProgress = "StorageAccountOperationInProgress"

// federatedIdentityCredentialWrite is the ARM action for writing federated identity credentials.
const federatedIdentityCredentialWrite = "Microsoft.ManagedIdentity/userAssignedIdentities/federatedIdentityCredentials/write"

const (
	CODE_AUTHFAILED       = "AuthorizationFailed"
	CODE_DEPLOYACTIVE     = "DeploymentActive"
	CODE_DEPLOYFAILED     = "DeploymentFailed"
	CODE_FORBIDDEN        = "Forbidden"
	CODE_INVALIDTEMPL     = "InvalidTemplateDeployment"
	CODE_LINKEDAUTHFAILED = "LinkedAuthorizationFailed"
	CODE_RGNOTFOUND       = "ResourceGroupNotFound"

	// VM SKU availability error codes
	CODE_INVALIDPARAM          = "InvalidParameter"
	CODE_NOTAVAILABLEFORSUBSCR = "NotAvailableForSubscription"
	CODE_OPERATIONNOTALLOWED   = "OperationNotAllowed"
	CODE_QUOTAEXCEEDED         = "QuotaExceeded"
	CODE_SKUNOTAVAILABLE       = "SkuNotAvailable"
)

// quotaKeywords are terms that, combined with OperationNotAllowed, indicate a
// VM quota error rather than a generic permission denial.
var quotaKeywords = []string{"quota", "cores", "current limit", "new limit required"}

// VMProfileType identifies which VM profile (master or worker) is affected by an error.
type VMProfileType int

const (
	VMProfileUnknown VMProfileType = iota
	VMProfileMaster
	VMProfileWorker
)

func IsAuthorizationError(err error) bool {
	return err != nil &&
		(IsUnauthorizedClientError(err) ||
			IsStatusForbiddenError(err) ||
			HasAuthorizationFailedError(err) ||
			HasLinkedAuthorizationFailedError(err) ||
			IsInvalidSecretError(err) ||
			IsDeploymentMissingPermissionsError(err))
}

// HasAuthorizationFailedError returns true it the error is, or contains, an
// AuthorizationFailed error
func HasAuthorizationFailedError(err error) bool {
	return deploymentFailedDueToAuthError(err, CODE_AUTHFAILED)
}

// HasLinkedAuthorizationFailedError returns true it the error is, or contains, a
// LinkedAuthorizationFailed error
func HasLinkedAuthorizationFailedError(err error) bool {
	return deploymentFailedDueToAuthError(err, CODE_LINKEDAUTHFAILED)
}

func deploymentFailedDueToAuthError(err error, authCode string) bool {
	// Check go-autorest SDK errors (old SDK)
	if detailedErr, ok := err.(autorest.DetailedError); ok {
		if serviceErr, ok := detailedErr.Original.(*azure.ServiceError); ok {
			if serviceErr.Code == authCode {
				return true
			}
		}
		if requestErr, ok := detailedErr.Original.(*azure.RequestError); ok &&
			requestErr.ServiceError != nil &&
			requestErr.ServiceError.Code == authCode {
			return true
		}
	}

	if serviceErr, ok := err.(*azure.ServiceError); ok &&
		serviceErr.Code == CODE_DEPLOYFAILED {
		for _, d := range serviceErr.Details {
			if code, ok := d["code"].(string); ok &&
				code == CODE_FORBIDDEN {
				if message, ok := d["message"].(string); ok {
					var ce *api.CloudError
					if json.Unmarshal([]byte(message), &ce) == nil &&
						ce.CloudErrorBody != nil &&
						ce.Code == authCode {
						return true
					}
				}
			}
		}
	}

	// Check azcore SDK errors (new SDK)
	var responseError *azcore.ResponseError
	if errors.As(err, &responseError) {
		if responseError.ErrorCode == authCode {
			return true
		}
	}

	return false
}

// IsDeploymentMissingPermissionsError returns true if the error indicates that
// ARM rejected a template deployment pre-flight due to missing role
// assignments. This can be an indicator of role assignment propagation delay.
func IsDeploymentMissingPermissionsError(err error) bool {
	// Check go-autorest SDK errors (old SDK)
	if detailedErr, ok := err.(autorest.DetailedError); ok {
		if serviceErr, ok := detailedErr.Original.(*azure.ServiceError); ok {
			if serviceErr.Code == CODE_INVALIDTEMPL && strings.Contains(serviceErr.Message, "Authorization failed for template resource") {
				return true
			}
		}
	}

	// Check azcore SDK errors (new SDK)
	var responseError *azcore.ResponseError
	if errors.As(err, &responseError) {
		if responseError.ErrorCode == CODE_INVALIDTEMPL && strings.Contains(err.Error(), "Authorization failed for template resource") {
			return true
		}
	}

	return false
}

// IsDeploymentActiveError returns true it the error is a DeploymentActive
// error.
func IsDeploymentActiveError(err error) bool {
	// Check go-autorest SDK errors (old SDK)
	if detailedErr, ok := err.(autorest.DetailedError); ok {
		if requestErr, ok := detailedErr.Original.(azure.RequestError); ok &&
			requestErr.ServiceError != nil &&
			requestErr.ServiceError.Code == CODE_DEPLOYACTIVE {
			return true
		}
	}

	// Check azcore SDK errors (new SDK)
	var responseError *azcore.ResponseError
	if errors.As(err, &responseError) {
		if responseError.ErrorCode == CODE_DEPLOYACTIVE {
			return true
		}
	}

	return false
}

func isStatusCodeError(err error, statusCode int) bool {
	var detailedErr autorest.DetailedError
	if errors.As(err, &detailedErr) {
		return detailedErr.StatusCode == statusCode
	}

	var responseError *azcore.ResponseError
	if errors.As(err, &responseError) {
		return responseError.StatusCode == statusCode
	}

	return false
}

func IsStatusNotFoundError(err error) bool {
	return isStatusCodeError(err, http.StatusNotFound)
}

func IsStatusConflictError(err error) bool {
	return isStatusCodeError(err, http.StatusConflict)
}

func IsStatusUnauthorizedError(err error) bool {
	return isStatusCodeError(err, http.StatusUnauthorized)
}

func IsStatusForbiddenError(err error) bool {
	return isStatusCodeError(err, http.StatusForbidden)
}

// IsInvalidSecretError returns if errors is InvalidCredentials error
// Example: (adal.tokenRefreshError) adal: Refresh request failed. Status Code = '401'.
// Response body: {"error":"invalid_client","error_description":"AADSTS7000215:
// Invalid client secret is provided.
func IsInvalidSecretError(err error) bool {
	return strings.Contains(err.Error(), "AADSTS7000215")
}

// IsUnauthorizedClientError return if errors is UnauthorizedClient
// Example: {"error": "unauthorized_client", "error_description": "AADSTS700016:
// Application with identifier 'xxx' was not found in the directory 'xxx'. This
// can happen if the application has not been installed by the administrator of
// the tenant or consented to by any user in the tenant. You may have sent your
// authentication request to the wrong tenant. ...", "error_codes": [700016]}`.
// This can be an indicator of AAD propagation delay.
func IsUnauthorizedClientError(err error) bool {
	return strings.Contains(err.Error(), "AADSTS700016")
}

// Returns true when the error is due to expired application client/secret keys.
// See https://learn.microsoft.com/en-us/entra/identity-platform/reference-error-codes#aadsts-error-codes
func IsClientSecretKeysExpired(err error) bool {
	return strings.Contains(err.Error(), "AADSTS7000222")
}

// IsFederatedIdentityCredentialWriteForbiddenError returns true if the error is a 403 Forbidden error
// that occurred during an attempt to write a federated identity credential.
func IsFederatedIdentityCredentialWriteForbiddenError(err error) bool {
	return strings.Contains(err.Error(), "does not have authorization to perform action '"+federatedIdentityCredentialWrite+"'")
}

// ResourceGroupNotFound returns true if the error is an ResourceGroupNotFound error
func ResourceGroupNotFound(err error) bool {
	// Check go-autorest SDK errors (old SDK)
	if detailedErr, ok := err.(autorest.DetailedError); ok {
		if serviceErr, ok := detailedErr.Original.(*azure.ServiceError); ok {
			if serviceErr.Code == CODE_RGNOTFOUND {
				return true
			}
		}
		if requestErr, ok := detailedErr.Original.(*azure.RequestError); ok &&
			requestErr.ServiceError != nil &&
			requestErr.ServiceError.Code == CODE_RGNOTFOUND {
			return true
		}
	}

	// Check azcore SDK errors (new SDK)
	var responseError *azcore.ResponseError
	if errors.As(err, &responseError) {
		if responseError.ErrorCode == CODE_RGNOTFOUND {
			return true
		}
	}

	return false
}

// isQuotaOperationNotAllowed checks if a message contains OperationNotAllowed
// combined with quota-specific wording. Bare OperationNotAllowed without quota
// context is NOT classified as a quota error.
// Azure resource quota errors: https://learn.microsoft.com/en-us/azure/azure-resource-manager/troubleshooting/error-resource-quota
func isQuotaOperationNotAllowed(msg string) bool {
	if !strings.Contains(msg, CODE_OPERATIONNOTALLOWED) {
		return false
	}
	msgLower := strings.ToLower(msg)
	for _, kw := range quotaKeywords {
		if strings.Contains(msgLower, kw) {
			return true
		}
	}
	return false
}

// ContainsVMSKUErrorMessage checks if a message string contains patterns
// indicating a VM SKU availability or quota error. Use this to inspect raw
// status messages (e.g. Machine ProviderStatus) for VM-size-related failures.
func ContainsVMSKUErrorMessage(msg string) bool {
	if strings.Contains(msg, CODE_SKUNOTAVAILABLE) ||
		strings.Contains(msg, CODE_NOTAVAILABLEFORSUBSCR) ||
		strings.Contains(msg, CODE_QUOTAEXCEEDED) {
		return true
	}
	return isQuotaOperationNotAllowed(msg)
}

// IsVMSKUError checks if the error is a VM SKU availability error and returns
// which profile (master/worker) is affected.
// Azure Resource Manager error codes: https://learn.microsoft.com/en-us/azure/azure-resource-manager/troubleshooting/error-sku-not-available
func IsVMSKUError(err error) (bool, VMProfileType) {
	if err == nil {
		return false, VMProfileUnknown
	}

	// Check azcore SDK errors (new SDK)
	var responseError *azcore.ResponseError
	if errors.As(err, &responseError) {
		if responseError.ErrorCode == CODE_SKUNOTAVAILABLE ||
			responseError.ErrorCode == CODE_NOTAVAILABLEFORSUBSCR ||
			responseError.ErrorCode == CODE_QUOTAEXCEEDED {
			return true, detectVMProfile(err.Error())
		}
		// ARO RP validation error
		if responseError.ErrorCode == CODE_INVALIDPARAM && strings.Contains(err.Error(), "SKU") {
			return true, detectVMProfile(err.Error())
		}
	}

	// Check go-autorest SDK errors (old SDK)
	if detailedErr, ok := err.(autorest.DetailedError); ok {
		if serviceErr, ok := detailedErr.Original.(*azure.ServiceError); ok {
			if serviceErr.Code == CODE_SKUNOTAVAILABLE ||
				serviceErr.Code == CODE_NOTAVAILABLEFORSUBSCR ||
				serviceErr.Code == CODE_QUOTAEXCEEDED {
				return true, detectVMProfile(err.Error())
			}
			// ARO RP validation error
			if serviceErr.Code == CODE_INVALIDPARAM && strings.Contains(serviceErr.Message, "SKU") {
				return true, detectVMProfile(err.Error())
			}
		}
		if requestErr, ok := detailedErr.Original.(*azure.RequestError); ok &&
			requestErr.ServiceError != nil {
			if requestErr.ServiceError.Code == CODE_SKUNOTAVAILABLE ||
				requestErr.ServiceError.Code == CODE_NOTAVAILABLEFORSUBSCR ||
				requestErr.ServiceError.Code == CODE_QUOTAEXCEEDED {
				return true, detectVMProfile(err.Error())
			}
			if requestErr.ServiceError.Code == CODE_INVALIDPARAM && strings.Contains(requestErr.ServiceError.Message, "SKU") {
				return true, detectVMProfile(err.Error())
			}
		}
	}

	errStr := err.Error()
	if ContainsVMSKUErrorMessage(errStr) {
		return true, detectVMProfile(errStr)
	}
	if strings.Contains(errStr, CODE_INVALIDPARAM) && strings.Contains(errStr, "SKU") {
		return true, detectVMProfile(errStr)
	}
	if strings.Contains(errStr, "not available in location") && strings.Contains(errStr, "size") {
		return true, detectVMProfile(errStr)
	}

	return false, VMProfileUnknown
}

func detectVMProfile(errStr string) VMProfileType {
	if strings.Contains(errStr, "workerProfiles") || strings.Contains(errStr, "WorkerProfiles") {
		return VMProfileWorker
	}
	if strings.Contains(errStr, "masterProfile") || strings.Contains(errStr, "MasterProfile") {
		return VMProfileMaster
	}
	return VMProfileUnknown
}

var rxResourceID = regexp.MustCompile(`(?i)/subscriptions/[^/']+/resourceGroups/([^/']+)`)

// ResourceGroupsFromError attempts to extract the Azure resource group names from
// error. It checks (in order):
//  1. The HTTP request URL from the response attached to the error
//  2. All resource IDs in the error message text
func ResourceGroupsFromError(err error) []string {
	if err == nil {
		return nil
	}

	if rg, ok := resourceGroupFromResponse(err); ok {
		return []string{rg}
	}

	return resourceGroupsFromMessage(err.Error())
}

func IsManagedResourceGroupError(err error, managedRGName string) bool {
	for _, rg := range ResourceGroupsFromError(err) {
		if strings.EqualFold(rg, managedRGName) {
			return true
		}
	}
	return false
}

func resourceGroupFromResponse(err error) (string, bool) {
	var url string

	var detailedErr autorest.DetailedError
	if errors.As(err, &detailedErr) && detailedErr.Response != nil && detailedErr.Response.Request != nil {
		url = detailedErr.Response.Request.URL.Path
	}

	var respErr *azcore.ResponseError
	if url == "" && errors.As(err, &respErr) && respErr.RawResponse != nil && respErr.RawResponse.Request != nil {
		url = respErr.RawResponse.Request.URL.Path
	}

	if url == "" {
		return "", false
	}

	rgs := resourceGroupsFromMessage(url)
	if len(rgs) == 0 {
		return "", false
	}
	return rgs[0], true
}

func resourceGroupsFromMessage(msg string) []string {
	var rgs []string
	for _, match := range rxResourceID.FindAllStringSubmatch(msg, -1) {
		if len(match) >= 2 {
			rgs = append(rgs, match[1])
		}
	}
	return rgs
}

// IsRetryableError returns true for transient ARM errors: 429, Retry-After header present, transientConflictBody,
// storageAccountOperationInProgress, or "RetryableError" in the message.
func IsRetryableError(err error) bool {
	if err == nil {
		return false
	}

	errMsg := err.Error()

	// api.CloudError wraps storage 429s (ThrottlingLimitExceeded) that the ARM roundtripper converts.
	var cloudErr *api.CloudError
	if errors.As(err, &cloudErr) && cloudErr.StatusCode == http.StatusTooManyRequests {
		return true
	}

	var responseError *azcore.ResponseError
	if errors.As(err, &responseError) {
		if responseError.StatusCode == http.StatusTooManyRequests {
			return true
		}
		if responseError.RawResponse != nil && responseError.RawResponse.Header.Get("Retry-After") != "" {
			return true
		}
	}

	var detailedErr autorest.DetailedError
	if errors.As(err, &detailedErr) {
		if detailedErr.StatusCode == http.StatusTooManyRequests {
			return true
		}
		if detailedErr.Response != nil && detailedErr.Response.Header.Get("Retry-After") != "" {
			return true
		}
	}

	if strings.Contains(errMsg, transientConflictBody) || strings.Contains(errMsg, storageAccountOperationInProgress) {
		return true
	}

	// AADSTS errors indicate transient AAD token propagation failures (e.g. newly
	// issued secret not yet propagated). These appear in the error message string
	// once the SDK has deserialized the response. The same codes are also defined
	// as named constants in azureclient/azuresdk/common/options.go.
	if strings.Contains(errMsg, "AADSTS7000215") || strings.Contains(errMsg, "AADSTS7000216") {
		return true
	}

	return strings.Contains(errMsg, "RetryableError")
}
