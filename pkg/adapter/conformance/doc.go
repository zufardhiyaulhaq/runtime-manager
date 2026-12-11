// Package conformance is a public test kit for the adapter interfaces in
// pkg/adapter. A private build imports it in its own tests and runs one
// function per interface against its own adapter.
//
// The package uses only the standard library and pkg/... packages. It needs
// no database, no cluster and no network.
package conformance
