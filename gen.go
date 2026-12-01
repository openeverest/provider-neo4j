// Package providerneo4j contains the //go:generate directives
// for generating the Provider CR spec for the Helm chart and docs/reference.md.
package providerneo4j

//go:generate go tool provider-sdk generate
//go:generate go run ./hack/reference-docs
