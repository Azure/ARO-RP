package computeskus

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	sdkcompute "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"

	"github.com/Azure/ARO-RP/pkg/util/azureclient/azuresdk/armcompute"
)

const (
	standardDisk          = "StandardSSD_LRS"
	premiumDisk           = "Premium_LRS"
	premiumDiskCapability = "PremiumIO"
)

var ErrListVMResourceSKUs = errors.New("failure listing resource SKUs")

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
// remainder of the (potentially 100+ MB) catalog.
//
// If listing fails with an error wrapping io.ErrUnexpectedEOF, and only while
// ctx is still active, the selection is restarted once from the first page;
// anything collected by the failed attempt is discarded. The typical cause is
// a response body cut short mid-stream, which the SDK cannot retry because the
// streaming List decodes SKUs after the HTTP pipeline has returned.
func SelectVMSkusInCurrentRegion(ctx context.Context, resourceSkusClient armcompute.ResourceSKUsClient, location string, skuNames []string) (map[string]*sdkcompute.ResourceSKU, error) {
	// Sort and compact so that we only have one instance of each SKU in the list
	slices.Sort(skuNames)
	skuNames = slices.Compact(skuNames)

	vmskus, err := selectVMSkusInCurrentRegionOnce(ctx, resourceSkusClient, location, skuNames)
	if errors.Is(err, io.ErrUnexpectedEOF) && ctx.Err() == nil {
		vmskus, err = selectVMSkusInCurrentRegionOnce(ctx, resourceSkusClient, location, skuNames)
	}
	if err != nil {
		return nil, err
	}

	return vmskus, nil
}

// selectVMSkusInCurrentRegionOnce makes a single selection attempt into a
// fresh result map. skuNames must not contain duplicates, as the early exit
// compares counts.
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
// unrestricted VM SKUs in location.
func ListUnrestrictedVMSkusInCurrentRegion(ctx context.Context, resourceSkusClient armcompute.ResourceSKUsClient, location string) ([]string, error) {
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
