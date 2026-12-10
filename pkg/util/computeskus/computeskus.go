package computeskus

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"time"

	"github.com/sirupsen/logrus"

	sdkcompute "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"

	"github.com/Azure/ARO-RP/pkg/util/azureclient/azuresdk/armcompute"
	"github.com/Azure/ARO-RP/pkg/util/azureclient/azuresdk/common"
)

const (
	standardDisk          = "StandardSSD_LRS"
	premiumDisk           = "Premium_LRS"
	premiumDiskCapability = "PremiumIO"
)

var ErrListVMResourceSKUs = errors.New("failure listing resource SKUs")

// retryDelayFn is the backoff calculator used between attempts. It is a
// variable so tests can shrink the delays.
var retryDelayFn = calculateRetryDelay

// calculateRetryDelay returns the delay before retry attempt try (try >=
// 1), using the same formula as the SDK retry policy with the ARM
// client's configured base delay:
// ((2^try) - 1) * common.RetryOptions.RetryDelay * jitter [0.8, 1.3),
// capped at common.RetryOptions.MaxRetryDelay.
func calculateRetryDelay(try int32) time.Duration {
	delay := time.Duration(int64(1<<try)-1) * common.RetryOptions.RetryDelay
	delay = time.Duration(float64(delay) * (rand.Float64()/2 + 0.8))
	return min(delay, common.RetryOptions.MaxRetryDelay)
}

func sleepRetryDelay(ctx context.Context, try int32) error {
	timer := time.NewTimer(retryDelayFn(try))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// retryInterruptedRead retries fn on decode-stage failures, with the
// same budget and backoff as the SDK retry policy. fn must restart the
// read from the beginning; anything a failed attempt collected is
// discarded.
func retryInterruptedRead[T any](ctx context.Context, log *logrus.Entry, fn func() (T, error)) (T, error) {
	var zero T
	for try := int32(0); ; try++ {
		if try > 0 {
			if err := sleepRetryDelay(ctx, try); err != nil {
				return zero, err
			}
		}

		res, err := fn()
		if err == nil {
			return res, nil
		}

		var nonRetriable armcompute.NonRetriable
		if ctx.Err() != nil || try >= common.RetryOptions.MaxRetries ||
			!errors.Is(err, armcompute.ErrDecodingSKUPage) ||
			errors.As(err, &nonRetriable) {
			return zero, err
		}

		if log != nil {
			log.Debugf("retrying interrupted Resource SKU catalog read, attempt %d of %d: %v", try+2, common.RetryOptions.MaxRetries+1, err)
		}
	}
}

// Zones returns zone information for the resource SKU
func Zones(sku *sdkcompute.ResourceSKU) []string {
	if len(sku.LocationInfo) == 0 ||
		sku.LocationInfo[0] == nil ||
		(sku.LocationInfo)[0].Zones == nil {
		return nil
	}

	r := []string{}
	for _, x := range sku.LocationInfo[0].Zones {
		r = append(r, *x)
	}
	return r
}

// HasCapability checks whether given resource SKU has specific capability
func HasCapability(sku *sdkcompute.ResourceSKU, capabilityName string) bool {
	if sku.Capabilities == nil {
		return false
	}

	for _, c := range sku.Capabilities {
		if *c.Name == capabilityName {
			return *c.Value == "True"
		}
	}

	return false
}

// IsRestricted checks whether given resource SKU is restricted in a given location
func IsRestricted(sku *sdkcompute.ResourceSKU, location string) bool {
	for _, restriction := range sku.Restrictions {
		if restriction != nil && restriction.RestrictionInfo != nil {
			for _, restrictedLocation := range restriction.RestrictionInfo.Locations {
				if restrictedLocation != nil && strings.EqualFold(*restrictedLocation, location) {
					return true
				}
			}
		}
	}

	return false
}

// SupportedOSDisk returns the type of OSDisk for the given resource. Most VMs will use Premium disks but some SKUs only support Standard SSDs
func SupportedOSDisk(vmSku *sdkcompute.ResourceSKU) string {
	if HasCapability(vmSku, premiumDiskCapability) {
		return premiumDisk
	}
	return standardDisk
}

// rangeVMSkusInCurrentRegion streams Resource SKUs for location and invokes
// visit for each VM SKU found in that location, applying the filtering
// shared by SelectVMSkusInCurrentRegion and ListUnrestrictedVMSkusInCurrentRegion.
// visit returns false to stop iteration early.
func rangeVMSkusInCurrentRegion(ctx context.Context, resourceSkusClient armcompute.ResourceSKUsClient, location string, visit func(sku sdkcompute.ResourceSKU) bool) error {
	filter := fmt.Sprintf("location eq %s", location)

	for sku, err := range resourceSkusClient.List(ctx, filter, false) {
		if err != nil {
			return fmt.Errorf("%w: %w", ErrListVMResourceSKUs, err)
		}

		if sku.ResourceType == nil || sku.Name == nil {
			continue
		}

		// We only care about VMs and ones with locations/locationinfo
		if *sku.ResourceType != "virtualMachines" || len(sku.Locations) == 0 || len(sku.LocationInfo) == 0 {
			continue
		}

		// Make sure it's actually in our location
		if !slices.ContainsFunc(sku.Locations, func(s *string) bool { return s != nil && strings.EqualFold(*s, location) }) {
			continue
		}

		if !visit(sku) {
			break
		}
	}

	return nil
}

// SelectVMSkusInCurrentRegion returns the requested VM SKUs for location.
// It early-exits once all requested SKUs are found, avoiding decoding the
// remainder of the (potentially 100+ MB) catalog. An interrupted catalog
// read is retried with the SDK retry policy's semantics; see
// retryInterruptedRead.
func SelectVMSkusInCurrentRegion(ctx context.Context, log *logrus.Entry, resourceSkusClient armcompute.ResourceSKUsClient, location string, skuNames []string) (map[string]*sdkcompute.ResourceSKU, error) {
	// Sort and compact so that we only have one instance of each SKU in the list
	slices.Sort(skuNames)
	skuNames = slices.Compact(skuNames)

	return retryInterruptedRead(ctx, log, func() (map[string]*sdkcompute.ResourceSKU, error) {
		return selectVMSkusInCurrentRegionOnce(ctx, resourceSkusClient, location, skuNames)
	})
}

// skuNames must not contain duplicates: the early-exit compares
// count against len(skuNames), so duplicates cause premature exit
// with incomplete results.
func selectVMSkusInCurrentRegionOnce(ctx context.Context, resourceSkusClient armcompute.ResourceSKUsClient, location string, skuNames []string) (map[string]*sdkcompute.ResourceSKU, error) {
	vmskus := map[string]*sdkcompute.ResourceSKU{}

	err := rangeVMSkusInCurrentRegion(ctx, resourceSkusClient, location, func(sku sdkcompute.ResourceSKU) bool {
		if slices.Contains(skuNames, *sku.Name) {
			s := sku
			vmskus[*sku.Name] = &s
		}

		// If we've already found all the SKUs we want, stop iterating
		return len(vmskus) != len(skuNames)
	})
	if err != nil {
		return nil, err
	}

	return vmskus, nil
}

// ListUnrestrictedVMSkusInCurrentRegion returns the names of all
// unrestricted VM SKUs in location. An interrupted catalog read is
// retried with the SDK retry policy's semantics; see retryInterruptedRead.
func ListUnrestrictedVMSkusInCurrentRegion(ctx context.Context, log *logrus.Entry, resourceSkusClient armcompute.ResourceSKUsClient, location string) ([]string, error) {
	return retryInterruptedRead(ctx, log, func() ([]string, error) {
		return listUnrestrictedVMSkusInCurrentRegionOnce(ctx, resourceSkusClient, location)
	})
}

func listUnrestrictedVMSkusInCurrentRegionOnce(ctx context.Context, resourceSkusClient armcompute.ResourceSKUsClient, location string) ([]string, error) {
	vmskus := []string{}

	err := rangeVMSkusInCurrentRegion(ctx, resourceSkusClient, location, func(sku sdkcompute.ResourceSKU) bool {
		if !IsRestricted(&sku, location) {
			vmskus = append(vmskus, *sku.Name)
		}
		return true
	})
	if err != nil {
		return nil, err
	}

	slices.Sort(vmskus)
	return slices.Compact(vmskus), nil
}
