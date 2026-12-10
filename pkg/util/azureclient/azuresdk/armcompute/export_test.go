package armcompute

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

// Exported for tests in package armcompute_test, which reuse this
// package's HTTP harness from an external test package (computeskus
// imports armcompute, so the tests can't live in this one).
var (
	NewTestServer = newTestServer
	NewTestClient = newTestClient
	ServePages    = servePages
)

type SKUPage = skuPage
