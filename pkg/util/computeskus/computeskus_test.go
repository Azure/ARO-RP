package computeskus

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"

	armcomputeaddons "github.com/Azure/ARO-RP/pkg/util/azureclient/azuresdk/armcompute"
	"github.com/Azure/ARO-RP/pkg/util/azureclient/azuresdk/common"
	"github.com/Azure/ARO-RP/pkg/util/cmp"
	mock_armcompute "github.com/Azure/ARO-RP/pkg/util/mocks/azureclient/azuresdk/armcompute"
	"github.com/Azure/ARO-RP/pkg/util/pointerutils"
	testlog "github.com/Azure/ARO-RP/test/util/log"
)

func TestZones(t *testing.T) {
	for _, tt := range []struct {
		name      string
		sku       *armcompute.ResourceSKU
		wantZones []string
	}{
		{
			name: "sku with location info present",
			sku: &armcompute.ResourceSKU{
				LocationInfo: pointerutils.ToSlicePtr([]armcompute.ResourceSKULocationInfo{
					{Zones: pointerutils.ToSlicePtr([]string{"1", "2", "3"})},
				}),
			},
			wantZones: []string{"1", "2", "3"},
		},
		{
			name: "sku with location info present, but zones field is nil",
			sku: &armcompute.ResourceSKU{
				LocationInfo: pointerutils.ToSlicePtr([]armcompute.ResourceSKULocationInfo{
					{Zones: nil},
				}),
			},
		},
		{
			name: "sku with location info present, but empty",
			sku: &armcompute.ResourceSKU{
				LocationInfo: pointerutils.ToSlicePtr([]armcompute.ResourceSKULocationInfo{}),
			},
		},
		{
			name: "sku with location info missing",
			sku:  &armcompute.ResourceSKU{},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			zones := Zones(tt.sku)

			if !reflect.DeepEqual(tt.wantZones, zones) {
				t.Error(cmp.Diff(tt.wantZones, zones))
			}
		})
	}
}

func TestHasCapability(t *testing.T) {
	fakeCapabilityName := "fakeCapability"

	for _, tt := range []struct {
		name       string
		sku        *armcompute.ResourceSKU
		wantResult bool
	}{
		{
			name: "sku explicitly supports capability",
			sku: &armcompute.ResourceSKU{
				Capabilities: pointerutils.ToSlicePtr([]armcompute.ResourceSKUCapabilities{
					{Name: &fakeCapabilityName, Value: new("True")},
				}),
			},
			wantResult: true,
		},
		{
			name: "sku explicitly does not support capability",
			sku: &armcompute.ResourceSKU{
				Capabilities: pointerutils.ToSlicePtr([]armcompute.ResourceSKUCapabilities{
					{Name: &fakeCapabilityName, Value: new("False")},
				}),
			},
		},
		{
			name: "sku implicitly does not support capability because it is missing from the list",
			sku: &armcompute.ResourceSKU{
				Capabilities: pointerutils.ToSlicePtr([]armcompute.ResourceSKUCapabilities{}),
			},
		},
		{
			name: "sku implicitly does not support capability, because capabilities info missing",
			sku:  &armcompute.ResourceSKU{},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result := HasCapability(tt.sku, fakeCapabilityName)

			if result != tt.wantResult {
				t.Error(result)
			}
		})
	}
}

func TestIsRestricted(t *testing.T) {
	for _, tt := range []struct {
		name       string
		location   string
		vmsize     string
		sku        map[string]*armcompute.ResourceSKU
		wantResult bool
	}{
		{
			name:     "sku is restricted in one location",
			location: "eastus",
			vmsize:   "Standard_Sku_1",
			sku: map[string]*armcompute.ResourceSKU{
				"Standard_Sku_1": {Restrictions: pointerutils.ToSlicePtr([]armcompute.ResourceSKURestrictions{
					{
						RestrictionInfo: &armcompute.ResourceSKURestrictionInfo{Locations: pointerutils.ToSlicePtr([]string{"eastus"})},
					},
				})},
			},
			wantResult: true,
		},
		{
			name:     "sku is restricted in multiple locations",
			location: "eastus",
			vmsize:   "Standard_Sku_1",
			sku: map[string]*armcompute.ResourceSKU{
				"Standard_Sku_1": {Restrictions: pointerutils.ToSlicePtr([]armcompute.ResourceSKURestrictions{
					{
						RestrictionInfo: &armcompute.ResourceSKURestrictionInfo{Locations: pointerutils.ToSlicePtr([]string{
							"eastus",
							"eastus2",
						})},
					},
				})},
			},
			wantResult: true,
		},
		{
			name:     "sku is not restricted",
			location: "eastus",
			vmsize:   "Standard_Sku_2",
			sku: map[string]*armcompute.ResourceSKU{
				"Standard_Sku_2": {Restrictions: pointerutils.ToSlicePtr([]armcompute.ResourceSKURestrictions{
					{
						RestrictionInfo: &armcompute.ResourceSKURestrictionInfo{Locations: pointerutils.ToSlicePtr([]string{""})},
					},
				})},
			},
			wantResult: false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result := IsRestricted(tt.sku[tt.vmsize], tt.location)

			if result != tt.wantResult {
				t.Error(result)
			}
		})
	}
}

func TestSupportedOSDisk(t *testing.T) {
	for _, tt := range []struct {
		name                string
		vmSku               string
		supportsPremiumDisk string
		wantOSDisk          string
	}{
		{
			name:                "Premium disk supported on VMSize",
			vmSku:               "premium_disk_supported",
			supportsPremiumDisk: "True",
			wantOSDisk:          premiumDisk,
		},
		{
			name:                "Premium disk not supported on VMSize",
			vmSku:               "premium_disk_not_supported",
			supportsPremiumDisk: "False",
			wantOSDisk:          standardDisk,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resourceSku := &armcompute.ResourceSKU{
				Name: &tt.vmSku,
				Capabilities: pointerutils.ToSlicePtr([]armcompute.ResourceSKUCapabilities{
					{
						Name:  new(premiumDiskCapability),
						Value: &tt.supportsPremiumDisk,
					},
				}),
			}

			result := SupportedOSDisk(resourceSku)
			if result != tt.wantOSDisk {
				t.Errorf("got %v but want %v", result, tt.wantOSDisk)
			}
		})
	}
}

func TestSelectVMSkusInCurrentRegion(t *testing.T) {
	for _, tt := range []struct {
		name      string
		vmSkus    []string
		mocks     func(*mock_armcompute.MockResourceSKUsClient)
		desired   map[string]*armcompute.ResourceSKU
		wantError string
	}{
		{
			name:   "happypath",
			vmSkus: []string{"bigmachine_v1", "smallmachine_v4", "smallmachine_v5"},
			mocks: func(mrsc *mock_armcompute.MockResourceSKUsClient) {
				mrsc.EXPECT().List(gomock.Any(), "location eq northus2", false).
					Return(func(yield func(armcompute.ResourceSKU, error) bool) {
						for _, s := range []armcompute.ResourceSKU{
							{
								Name:         new("bigmachine_v1"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
							{
								Name:         new("smallmachine_v4"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
							// Capitalisation of region
							{
								Name:         new("smallmachine_v10"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"Northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("Northus2"),
									},
								},
							},
							// Not actually in our region
							{
								Name:         new("smallmachine_v9"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus1"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus1"),
									},
								},
							},
							// Nil region
							{
								Name:         new("smallmachine_v11"),
								ResourceType: new("virtualMachines"),
								Locations:    []*string{nil},
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
							// Restricted in this region
							{
								Name:         new("smallmachine_v2"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
								Restrictions: []*armcompute.ResourceSKURestrictions{
									{
										RestrictionInfo: &armcompute.ResourceSKURestrictionInfo{
											Locations: pointerutils.ToSlicePtr([]string{"somewhereelse"}),
										},
									},
									{
										RestrictionInfo: &armcompute.ResourceSKURestrictionInfo{
											Locations: pointerutils.ToSlicePtr([]string{"northus2"}),
										},
									},
								},
							},
							// Restricted in this region, equal fold
							{
								Name:         new("smallmachine_v20"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
								Restrictions: []*armcompute.ResourceSKURestrictions{
									{
										RestrictionInfo: &armcompute.ResourceSKURestrictionInfo{
											Locations: pointerutils.ToSlicePtr([]string{"Northus2"}),
										},
									},
								},
							},
							// Zero-value SKU (no name, no type)
							{},
							// Nil restriction info
							{
								Name:         new("smallmachine_v1"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
								Restrictions: []*armcompute.ResourceSKURestrictions{
									{},
									nil,
								},
							},
							// Machine that has no locations/locationinfo
							{
								Name:         new("smallmachine_v3"),
								ResourceType: new("virtualMachines"),
								Locations:    nil,
								LocationInfo: nil,
							},
							// Actually an availabilitySet
							{
								Name:         new("Classic"),
								ResourceType: new("availabilitySets"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
						} {
							if !yield(s, nil) {
								return
							}
						}
					})
			},
			desired: map[string]*armcompute.ResourceSKU{
				"bigmachine_v1": {
					Name:         new("bigmachine_v1"),
					ResourceType: new("virtualMachines"),
					Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
					LocationInfo: []*armcompute.ResourceSKULocationInfo{
						{
							Location: new("northus2"),
						},
					},
				},
				"smallmachine_v4": {
					Name:         new("smallmachine_v4"),
					ResourceType: new("virtualMachines"),
					Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
					LocationInfo: []*armcompute.ResourceSKULocationInfo{
						{
							Location: new("northus2"),
						},
					},
				},
			},
		},
		{
			name:   "duplicate skus in vmskus input list does not error",
			vmSkus: []string{"bigmachine_v1", "bigmachine_v1", "smallmachine_v4"},
			mocks: func(mrsc *mock_armcompute.MockResourceSKUsClient) {
				mrsc.EXPECT().List(gomock.Any(), "location eq northus2", false).
					Return(func(yield func(armcompute.ResourceSKU, error) bool) {
						for _, s := range []armcompute.ResourceSKU{
							{
								Name:         new("bigmachine_v1"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
							{
								Name:         new("smallmachine_v4"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
						} {
							if !yield(s, nil) {
								return
							}
						}
					})
			},
			desired: map[string]*armcompute.ResourceSKU{
				"bigmachine_v1": {
					Name:         new("bigmachine_v1"),
					ResourceType: new("virtualMachines"),
					Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
					LocationInfo: []*armcompute.ResourceSKULocationInfo{
						{
							Location: new("northus2"),
						},
					},
				},
				"smallmachine_v4": {
					Name:         new("smallmachine_v4"),
					ResourceType: new("virtualMachines"),
					Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
					LocationInfo: []*armcompute.ResourceSKULocationInfo{
						{
							Location: new("northus2"),
						},
					},
				},
			},
		},
		{
			name:   "error in pagination",
			vmSkus: []string{"bigmachine_v5"},
			mocks: func(mrsc *mock_armcompute.MockResourceSKUsClient) {
				mrsc.EXPECT().List(gomock.Any(), "location eq northus2", false).
					Return(func(yield func(armcompute.ResourceSKU, error) bool) {
						for _, s := range []armcompute.ResourceSKU{
							{
								Name:         new("bigmachine_v1"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
							{
								Name:         new("smallmachine_v4"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
						} {
							if !yield(s, nil) {
								return
							}
						}
						yield(armcompute.ResourceSKU{}, errors.New("this is an error"))
					})
			},
			wantError: "this is an error",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			controller := gomock.NewController(t)
			mock_skus := mock_armcompute.NewMockResourceSKUsClient(controller)
			tt.mocks(mock_skus)

			_, log := testlog.New()
			r, err := SelectVMSkusInCurrentRegion(t.Context(), log, mock_skus, "northus2", tt.vmSkus)
			if tt.wantError != "" {
				require.ErrorContains(t, err, tt.wantError)
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.desired, r)
			}
		})
	}
}

func TestSelectVMSkusInCurrentRegionRetry(t *testing.T) {
	// With retryDelay = 15s, the mock budget-exhaustion test would sleep
	// ~95s (12-19.5s + 36-58.5s + 60s capped); tests need this near zero.
	orig := retryDelayFn
	retryDelayFn = func(int32) time.Duration { return 0 }
	t.Cleanup(func() { retryDelayFn = orig })

	sku := func(name string) armcompute.ResourceSKU {
		return armcompute.ResourceSKU{
			Name:         new(name),
			ResourceType: new("virtualMachines"),
			Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
			LocationInfo: []*armcompute.ResourceSKULocationInfo{{Location: new("northus2")}},
		}
	}

	// listOnce mocks one List call yielding names as complete SKUs, then the
	// decode-stage error the streaming client produces for an interrupted
	// response body.
	listOnce := func(mrsc *mock_armcompute.MockResourceSKUsClient, err error, names ...string) *gomock.Call {
		return mrsc.EXPECT().List(gomock.Any(), "location eq northus2", false).
			Return(func(yield func(armcompute.ResourceSKU, error) bool) {
				for _, name := range names {
					if !yield(sku(name), nil) {
						return
					}
				}
				if err != nil {
					yield(armcompute.ResourceSKU{}, fmt.Errorf("%w: %w", armcomputeaddons.ErrDecodingSKUPage, err))
				}
			})
	}

	for _, tt := range []struct {
		name       string
		mocks      func(*mock_armcompute.MockResourceSKUsClient)
		wantSKUs   []string
		wantErrIs  []error
		wantDebugs int
	}{
		{
			name: "interrupted read is retried and the retry's SKUs are returned",
			mocks: func(mrsc *mock_armcompute.MockResourceSKUsClient) {
				gomock.InOrder(
					listOnce(mrsc, io.ErrUnexpectedEOF, "bigmachine_v1"),
					listOnce(mrsc, nil, "bigmachine_v1", "smallmachine_v4"),
				)
			},
			wantSKUs:   []string{"bigmachine_v1", "smallmachine_v4"},
			wantDebugs: 1,
		},
		{
			name: "retry restarts from scratch, discarding the interrupted attempt",
			mocks: func(mrsc *mock_armcompute.MockResourceSKUsClient) {
				gomock.InOrder(
					listOnce(mrsc, io.ErrUnexpectedEOF, "bigmachine_v1"),
					listOnce(mrsc, nil, "smallmachine_v4"),
				)
			},
			// bigmachine_v1 was yielded by the interrupted attempt only, so
			// its absence from the result proves the discard.
			wantSKUs:   []string{"smallmachine_v4"},
			wantDebugs: 1,
		},
		{
			name: "retries stop at the ARM-equivalent budget",
			mocks: func(mrsc *mock_armcompute.MockResourceSKUsClient) {
				listOnce(mrsc, io.ErrUnexpectedEOF, "bigmachine_v1").Times(int(common.RetryOptions.MaxRetries) + 1)
			},
			wantErrIs: []error{
				ErrListVMResourceSKUs,
				armcomputeaddons.ErrDecodingSKUPage,
				io.ErrUnexpectedEOF,
			},
			wantDebugs: int(common.RetryOptions.MaxRetries),
		},
		{
			name: "malformed JSON content is not retried",
			mocks: func(mrsc *mock_armcompute.MockResourceSKUsClient) {
				listOnce(mrsc, armcomputeaddons.NonRetriableError(&json.SyntaxError{Offset: 1}), "bigmachine_v1")
			},
			wantErrIs: []error{
				ErrListVMResourceSKUs,
				armcomputeaddons.ErrDecodingSKUPage,
			},
			wantDebugs: 0,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			controller := gomock.NewController(t)
			mrsc := mock_armcompute.NewMockResourceSKUsClient(controller)
			tt.mocks(mrsc)

			h, log := testlog.New()
			log.Logger.SetLevel(logrus.DebugLevel)
			got, err := SelectVMSkusInCurrentRegion(t.Context(), log, mrsc, "northus2", []string{"bigmachine_v1", "smallmachine_v4"})

			var debugs int
			for _, entry := range h.AllEntries() {
				require.Equal(t, logrus.DebugLevel, entry.Level)
				debugs++
			}
			require.Equal(t, tt.wantDebugs, debugs)

			if tt.wantErrIs != nil {
				require.Error(t, err)
				for _, target := range tt.wantErrIs {
					require.ErrorIs(t, err, target)
				}
				if debugs == 0 {
					var nonRetriable armcomputeaddons.NonRetriable
					require.ErrorAs(t, err, &nonRetriable)
					var syntaxErr *json.SyntaxError
					require.ErrorAs(t, err, &syntaxErr)
				}
				return
			}
			require.NoError(t, err)
			names := make([]string, 0, len(got))
			for name := range got {
				names = append(names, name)
			}
			require.ElementsMatch(t, tt.wantSKUs, names)
		})
	}
}

func TestSelectVMSkusInCurrentRegionRetryContextCanceledDuringBackoff(t *testing.T) {
	orig := retryDelayFn
	retryDelayFn = func(int32) time.Duration { return time.Hour }
	t.Cleanup(func() { retryDelayFn = orig })

	// The expired context must stop the retry during the backoff sleep,
	// before a second List call is made.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	controller := gomock.NewController(t)
	mrsc := mock_armcompute.NewMockResourceSKUsClient(controller)
	mrsc.EXPECT().List(gomock.Any(), "location eq northus2", false).
		Return(func(yield func(armcompute.ResourceSKU, error) bool) {
			yield(armcompute.ResourceSKU{}, fmt.Errorf("%w: %w", armcomputeaddons.ErrDecodingSKUPage, io.ErrUnexpectedEOF))
		})

	h, log := testlog.New()
	log.Logger.SetLevel(logrus.DebugLevel)
	_, err := SelectVMSkusInCurrentRegion(ctx, log, mrsc, "northus2", []string{"bigmachine_v1"})

	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Len(t, h.AllEntries(), 1)
	require.Equal(t, logrus.DebugLevel, h.AllEntries()[0].Level)
}

func TestCalculateRetryDelay(t *testing.T) {
	// ((2^try)-1) * common.RetryOptions.RetryDelay * jitter [0.8, 1.3),
	// capped at common.RetryOptions.MaxRetryDelay.
	rd := common.RetryOptions.RetryDelay
	md := common.RetryOptions.MaxRetryDelay

	d1 := calculateRetryDelay(1)
	require.GreaterOrEqual(t, d1, time.Duration(float64(rd)*0.8))
	require.Less(t, d1, time.Duration(float64(rd)*1.3))

	d2 := calculateRetryDelay(2)
	require.GreaterOrEqual(t, d2, time.Duration(float64(3*rd)*0.8))
	require.Less(t, d2, time.Duration(float64(3*rd)*1.3))

	// 7 * 15s = 105s * jitter, always above the 60s cap.
	d3 := calculateRetryDelay(3)
	require.Equal(t, md, d3)
}

func TestListUnrestrictedSKUNamesRetry(t *testing.T) {
	orig := retryDelayFn
	retryDelayFn = func(int32) time.Duration { return 0 }
	t.Cleanup(func() { retryDelayFn = orig })

	sku := func(name string) armcompute.ResourceSKU {
		return armcompute.ResourceSKU{
			Name:         new(name),
			ResourceType: new("virtualMachines"),
			Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
			LocationInfo: []*armcompute.ResourceSKULocationInfo{{Location: new("northus2")}},
		}
	}

	controller := gomock.NewController(t)
	mrsc := mock_armcompute.NewMockResourceSKUsClient(controller)
	gomock.InOrder(
		mrsc.EXPECT().List(gomock.Any(), "location eq northus2", false).
			Return(func(yield func(armcompute.ResourceSKU, error) bool) {
				if !yield(sku("bigmachine_v1"), nil) {
					return
				}
				yield(armcompute.ResourceSKU{}, fmt.Errorf("%w: %w", armcomputeaddons.ErrDecodingSKUPage, io.ErrUnexpectedEOF))
			}),
		mrsc.EXPECT().List(gomock.Any(), "location eq northus2", false).
			Return(func(yield func(armcompute.ResourceSKU, error) bool) {
				yield(sku("smallmachine_v4"), nil)
			}),
	)

	_, log := testlog.New()
	r, err := ListUnrestrictedVMSkusInCurrentRegion(t.Context(), log, mrsc, "northus2")

	require.NoError(t, err)
	// The interrupted attempt yielded bigmachine_v1 only, so its absence
	// from the result proves the retry started from scratch.
	require.Equal(t, []string{"smallmachine_v4"}, r)
}

func TestListUnrestrictedSKUNames(t *testing.T) {
	for _, tt := range []struct {
		name      string
		mocks     func(*mock_armcompute.MockResourceSKUsClient)
		desired   []string
		wantError string
	}{
		{
			name: "happypath",
			mocks: func(mrsc *mock_armcompute.MockResourceSKUsClient) {
				mrsc.EXPECT().List(gomock.Any(), "location eq northus2", false).
					Return(func(yield func(armcompute.ResourceSKU, error) bool) {
						for _, s := range []armcompute.ResourceSKU{
							{
								Name:         new("bigmachine_v1"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
							{
								Name:         new("smallmachine_v4"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
							// Capitalisation of region
							{
								Name:         new("smallmachine_v10"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"Northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("Northus2"),
									},
								},
							},
							// Duplicated struct, in case we get two
							{
								Name:         new("smallmachine_v4"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
								Restrictions: []*armcompute.ResourceSKURestrictions{},
							},
							// Not actually in our region
							{
								Name:         new("smallmachine_v9"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus1"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus1"),
									},
								},
							},
							// Nil region
							{
								Name:         new("smallmachine_v11"),
								ResourceType: new("virtualMachines"),
								Locations:    []*string{nil},
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
							// Zero-value SKU (no name, no type)
							{},
							// Restricted in this region
							{
								Name:         new("smallmachine_v2"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
								Restrictions: []*armcompute.ResourceSKURestrictions{
									{
										RestrictionInfo: &armcompute.ResourceSKURestrictionInfo{
											Locations: pointerutils.ToSlicePtr([]string{"somewhereelse"}),
										},
									},
									{
										RestrictionInfo: &armcompute.ResourceSKURestrictionInfo{
											Locations: pointerutils.ToSlicePtr([]string{"northus2"}),
										},
									},
								},
							},
							// Restricted in this region, equal fold
							{
								Name:         new("smallmachine_v20"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
								Restrictions: []*armcompute.ResourceSKURestrictions{
									{
										RestrictionInfo: &armcompute.ResourceSKURestrictionInfo{
											Locations: pointerutils.ToSlicePtr([]string{"Northus2"}),
										},
									},
								},
							},
							// Nil restriction info
							{
								Name:         new("smallmachine_v1"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
								Restrictions: []*armcompute.ResourceSKURestrictions{
									{},
									nil,
								},
							},
							// Machine that has no locations/locationinfo
							{
								Name:         new("smallmachine_v3"),
								ResourceType: new("virtualMachines"),
								Locations:    nil,
								LocationInfo: nil,
							},
							// Actually an availabilitySet
							{
								Name:         new("Classic"),
								ResourceType: new("availabilitySets"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
						} {
							if !yield(s, nil) {
								return
							}
						}
					})
			},
			desired: []string{"bigmachine_v1", "smallmachine_v1", "smallmachine_v10", "smallmachine_v4"},
		},
		{
			name: "duplicate VM structs don't lead to duplicated names",
			mocks: func(mrsc *mock_armcompute.MockResourceSKUsClient) {
				mrsc.EXPECT().List(gomock.Any(), "location eq northus2", false).Return(
					func(yield func(armcompute.ResourceSKU, error) bool) {
						for _, s := range []armcompute.ResourceSKU{
							{
								Name:         new("bigmachine_v1"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
							{
								Name:         new("bigmachine_v1"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
							{
								Name:         new("smallmachine_v4"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
							// Restricted in this region
							{
								Name:         new("smallmachine_v2"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
								Restrictions: []*armcompute.ResourceSKURestrictions{
									{
										RestrictionInfo: &armcompute.ResourceSKURestrictionInfo{
											Locations: pointerutils.ToSlicePtr([]string{"northus2"}),
										},
									},
								},
							},
							// Machine that has no locations/locationinfo
							{
								Name:         new("smallmachine_v3"),
								ResourceType: new("virtualMachines"),
								Locations:    nil,
								LocationInfo: nil,
							},
							// Actually an availabilitySet
							{
								Name:         new("Classic"),
								ResourceType: new("availabilitySets"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
						} {
							if !yield(s, nil) {
								return
							}
						}
					})
			},
			desired: []string{"bigmachine_v1", "smallmachine_v4"},
		},
		{
			name: "error in pagination",
			mocks: func(mrsc *mock_armcompute.MockResourceSKUsClient) {
				mrsc.EXPECT().List(gomock.Any(), "location eq northus2", false).
					Return(func(yield func(armcompute.ResourceSKU, error) bool) {
						for _, s := range []armcompute.ResourceSKU{
							{
								Name:         new("bigmachine_v1"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
							{
								Name:         new("smallmachine_v4"),
								ResourceType: new("virtualMachines"),
								Locations:    pointerutils.ToSlicePtr([]string{"northus2"}),
								LocationInfo: []*armcompute.ResourceSKULocationInfo{
									{
										Location: new("northus2"),
									},
								},
							},
						} {
							if !yield(s, nil) {
								return
							}
						}
						yield(armcompute.ResourceSKU{}, errors.New("this is an error"))
					})
			},
			wantError: "this is an error",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			controller := gomock.NewController(t)
			mock_skus := mock_armcompute.NewMockResourceSKUsClient(controller)
			tt.mocks(mock_skus)

			_, log := testlog.New()
			r, err := ListUnrestrictedVMSkusInCurrentRegion(t.Context(), log, mock_skus, "northus2")
			if tt.wantError != "" {
				require.ErrorContains(t, err, tt.wantError)
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.desired, r)
			}
		})
	}
}
