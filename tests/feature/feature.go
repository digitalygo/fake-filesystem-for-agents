// Package feature provides feature-level (integration) tests for the
// virtual filesystem service.
//
// Plan 1 bootstrap: real infrastructure validation via tests/feature/run.sh.
// The shell script verifies compose infrastructure state (postgres health,
// blob-storage health, bucket creation, ltree availability).
//
// This Go package is a placeholder for future Go-based feature tests that
// will exercise HTTP endpoints, database migrations, and blob storage
// through real runtime boundaries once those services are implemented.
//
// See tests/feature/run.sh for the current bootstrap feature test suite.
package feature
