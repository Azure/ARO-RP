package mirror

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Azure/ARO-RP/pkg/util/version"
)

func mustParseVersion(ver string) version.Version {
	r, err := version.ParseVersion(ver)
	if err != nil {
		panic(err.Error())
	}
	return r
}

func TestVersionFilter(t *testing.T) {
	testCases := []struct {
		minVersion      version.Version
		maxVersion      version.Version
		versionToFilter version.Version
		expectedResult  bool
	}{
		{
			minVersion:      version.NewVersion(4, 19, 0),
			maxVersion:      SupportedOpenShiftVersionLimit,
			versionToFilter: version.NewVersion(4, 19, 0),
			expectedResult:  true,
		},
		{
			minVersion:      version.NewVersion(4, 19, 0),
			maxVersion:      SupportedOpenShiftVersionLimit,
			versionToFilter: version.NewVersion(4, 19, 1),
			expectedResult:  true,
		},
		{
			minVersion:      version.NewVersion(4, 19, 0),
			maxVersion:      SupportedOpenShiftVersionLimit,
			versionToFilter: version.NewVersion(4, 20, 0),
			expectedResult:  true,
		},
		{
			minVersion:      version.NewVersion(4, 19, 0),
			maxVersion:      version.NewVersion(4, 20, 0),
			versionToFilter: version.NewVersion(4, 19, 1),
			expectedResult:  true,
		},
		{
			minVersion:      version.NewVersion(4, 19, 0),
			maxVersion:      version.NewVersion(4, 20, 0),
			versionToFilter: version.NewVersion(4, 20, 0),
			expectedResult:  false,
		},
		{
			minVersion:      version.NewVersion(4, 19, 0),
			maxVersion:      version.NewVersion(4, 20, 0),
			versionToFilter: version.NewVersion(5, 0, 0),
			expectedResult:  false,
		},
		{
			minVersion:      version.NewVersion(4, 19, 0),
			maxVersion:      version.NewVersion(5, 0, 0),
			versionToFilter: version.NewVersion(5, 0, 0),
			expectedResult:  false,
		},
		{
			minVersion:      version.NewVersion(4, 19, 0),
			maxVersion:      SupportedOpenShiftVersionLimit,
			versionToFilter: version.NewVersion(4, 18, 0),
			expectedResult:  false,
		},
		{
			minVersion:      version.NewVersion(4, 19, 0),
			maxVersion:      version.NewVersion(4, 20, 0),
			versionToFilter: mustParseVersion("4.19.0rc1"),
			expectedResult:  false,
		},
		{
			minVersion:      version.NewVersion(4, 19, 0),
			maxVersion:      version.NewVersion(4, 20, 0),
			versionToFilter: mustParseVersion("4.19.0-0.nightly-2026-11-27-144234"),
			expectedResult:  false,
		},
	}
	for _, tC := range testCases {
		t.Run(fmt.Sprintf("%s .. %s .. %s == %v", tC.minVersion.String(), tC.versionToFilter.String(), tC.maxVersion.String(), tC.expectedResult), func(t *testing.T) {
			filter := VersionFilter(tC.minVersion, tC.maxVersion)

			gotResult, continueProcessing := filter(tC.versionToFilter)
			require.Equal(t, tC.expectedResult, gotResult)
			require.True(t, continueProcessing)
		})
	}
}
