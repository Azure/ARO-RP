package database

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import "github.com/Azure/ARO-RP/pkg/database/cosmosdb"

func NewBillingClient(dbc cosmosdb.DatabaseClient, dbName string) cosmosdb.BillingDocumentClient {
	collc := cosmosdb.NewCollectionClient(dbc, dbName)
	return cosmosdb.NewBillingDocumentClient(collc, collBilling)
}
