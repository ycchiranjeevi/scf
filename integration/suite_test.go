// Package integration contains Ginkgo/Gomega integration test suites
// for the LedgerNexa SCF modules. These tests exercise multi-module
// workflows that span the invoice and financing domains end-to-end.
package integration

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// TestSCFIntegration is the standard Go test entry point that bootstraps
// the Ginkgo suite runner. Every *_test.go file in this package that
// uses Describe/It/BeforeEach etc. is automatically picked up.
//
// Run with:
//   go test ./integration/... -v
// Or with the ginkgo CLI:
//   ginkgo -v ./integration/...
func TestSCFIntegration(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "SCF Integration Suite")
}
