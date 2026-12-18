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

// retryDelayFn calculates the delay between retry attempts. It is a
// variable so tests can shrink the delays.
var retryDelayFn = calculateRetryDelay

// calculateRetryDelay returns the delay before retry attempt try (try >= 1):
// ((2^try) - 1) * common.RetryOptions.RetryDelay * jitter [0.8, 1.3),
// capped at common.RetryOptions.MaxRetryDelay. The formula and delays
// match the SDK retry policy as configured for the ARM client.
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

func shouldRetry(ctx context.Context, try int32, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if try >= common.RetryOptions.MaxRetries {
		return false
	}
	if !errors.Is(err, armcompute.ErrDecodingSKUPage) {
		return false
	}
	var nonRetriable armcompute.NonRetriable
	return !errors.As(err, &nonRetriable)
}

// retryInterruptedRead retries fn with the SDK retry policy's budget
// and backoff. Every call to fn must be a fresh, complete attempt.
func retryInterruptedRead[T any](ctx context.Context, log *logrus.Entry, fn func() (T, error)) (T, error) {
	var zero T
	for try := int32(0); ; try++ {
		res, err := fn()
		if err == nil {
			return res, nil
		}

		if !shouldRetry(ctx, try, err) {
			return zero, err
		}

		if log != nil {
			log.Debugf("retrying interrupted Resource SKU catalog read, attempt %d of %d: %v",
				try+2, common.RetryOptions.MaxRetries+1, err)
		}

		if err := sleepRetryDelay(ctx, try+1); err != nil {
			return zero, err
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
// remainder of the (potentially 100+ MB) catalog. Interrupted catalog
// reads are retried.
func SelectVMSkusInCurrentRegion(ctx context.Context, log *logrus.Entry, resourceSkusClient armcompute.ResourceSKUsClient, location string, skuNames []string) (map[string]*sdkcompute.ResourceSKU, error) {
	slices.Sort(skuNames)
	skuNames = slices.Compact(skuNames)

	return retryInterruptedRead(ctx, log, func() (map[string]*sdkcompute.ResourceSKU, error) {
		vmskus := map[string]*sdkcompute.ResourceSKU{}

		err := rangeVMSkusInCurrentRegion(ctx, resourceSkusClient, location, func(sku sdkcompute.ResourceSKU) bool {
			if slices.Contains(skuNames, *sku.Name) {
				s := sku
				vmskus[*sku.Name] = &s
			}

			return len(vmskus) != len(skuNames)
		})
		if err != nil {
			return nil, err
		}

		return vmskus, nil
	})
}

// ListUnrestrictedVMSkusInCurrentRegion returns the names of all
// unrestricted VM SKUs in location. Interrupted catalog reads are retried.
func ListUnrestrictedVMSkusInCurrentRegion(ctx context.Context, log *logrus.Entry, resourceSkusClient armcompute.ResourceSKUsClient, location string) ([]string, error) {
	return retryInterruptedRead(ctx, log, func() ([]string, error) {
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
	})
}
