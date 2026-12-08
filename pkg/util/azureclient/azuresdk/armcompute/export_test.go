package armcompute

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

// Exported for the selection-level tests in package armcompute_test, which
// reuse this package's HTTP test harness. Those tests live in an external test
// package because computeskus imports armcompute.
var (
	NewTestServer = newTestServer
	NewTestClient = newTestClient
	ServePages    = servePages
)

type SKUPage = skuPage
