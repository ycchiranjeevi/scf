# Go Testing Guide: Testify Unit Tests + Ginkgo/Gomega Integration Tests
## LedgerNexa SCF Modules — Complete Walkthrough

---

What's included
Two Go modules (SCF domain)
invoice — the receivable lifecycle domain:

Invoice aggregate with a typed state machine (Draft → Submitted → Accepted → Discounted → Paid)
GSTIN validation (15-char), present-value discounting (DiscountedValue), days-to-maturity
Repository and GSTValidator interfaces (ports for DI)
Service with CreateInvoice, SubmitToExchange, ApplyDiscount

financing — the credit facility domain:

Facility with utilisation tracking, expiry checks, basis-point rate conversion
Drawdown with simple interest accrual (AccrueInterest)
Intelligent Financing Router — heuristic decision tree: TReDS → OCEN → Reverse Factoring by invoice size, exchange listing, and Bayesian risk band (P10/P50/P90)
Service with AllocateFacility, RequestDrawdown, RecordRepayment, RouteFinancing


Mockery setup

.mockery.yaml config at project root with with-expecter: true
5 mocks generated: MockRepository, MockGSTValidator, MockFacilityRepository, MockDrawdownRepository, MockRiskEvaluator
Each mock's constructor registers AssertExpectations via t.Cleanup — no manual teardown needed


Testify unit tests

Table-driven tests for pure domain methods (Validate, CanTransitionTo, DiscountedValue, AvailableBalance, RouteFinancing)
Suite-based service tests (InvoiceServiceSuite, FinancingServiceSuite) with SetupTest for per-test mock isolation
Tests cover happy paths, error paths, guard clauses, and state machine violations


Ginkgo/Gomega integration tests

suite_test.go — single bootstrap (RegisterFailHandler + RunSpecs)
fixtures_test.go — in-memory repos and stub validators (real state, zero I/O)
invoice_integration_test.go — full Describe/Context/It coverage of invoice lifecycle
financing_integration_test.go — facility allocation, drawdown limits, utilisation integrity, DescribeTable for router
crossdomain_integration_test.go — end-to-end TReDS workflow (invoice upload → exchange listing → anchor acceptance → discounting → drawdown → repayment), OCEN workflow for Udyam-registered MSME, and multi-drawdown utilisation integrity



## 1. Project Structure

```
scf-go/
├── go.mod
├── go.sum
├── .mockery.yaml                          ← mockery v2 config
│
├── invoice/
│   ├── invoice.go                         ← Domain model + Service
│   └── invoice_test.go                    ← Testify unit tests
│
├── financing/
│   ├── financing.go                       ← Domain model + Service
│   └── financing_test.go                  ← Testify unit tests
│
├── mocks/
│   ├── invoice/
│   │   ├── mock_Repository.go             ← Generated mock
│   │   └── mock_GSTValidator.go           ← Generated mock
│   └── financing/
│       └── mock_financing.go              ← Generated mocks
│
└── integration/
    ├── suite_test.go                      ← Ginkgo bootstrap
    ├── fixtures_test.go                   ← In-memory repos + stubs
    ├── invoice_integration_test.go        ← Invoice Ginkgo specs
    ├── financing_integration_test.go      ← Financing Ginkgo specs
    └── crossdomain_integration_test.go    ← Cross-domain specs
```

---

## 2. Initialise the Go Module

```bash
mkdir scf-go && cd scf-go
go mod init github.com/ycchiranjeevi/scf
```

---

## 3. Install Dependencies

### 3.1 Core test libraries

```bash
# testify — assertions, mocks, test suites
go get github.com/stretchr/testify@v1.9.0

# testify mock sub-package (used by mockery-generated code)
go get github.com/stretchr/mock@v1.6.0

# Ginkgo v2 — BDD test framework
go get github.com/onsi/ginkgo/v2@v2.19.0

# Gomega — matcher library (used with Ginkgo)
go get github.com/onsi/gomega@v1.34.0
```

### 3.2 Install the Ginkgo CLI (optional but highly recommended)

The `ginkgo` binary provides a richer runner with parallel test support,
watch mode, and focused spec filtering.

```bash
go install github.com/onsi/ginkgo/v2/ginkgo@v2.19.0

# Verify
ginkgo version
# → Ginkgo Version 2.19.0
```

> The `ginkgo` binary lands in `$GOPATH/bin`. Make sure that is on your `$PATH`:
> ```bash
> export PATH=$PATH:$(go env GOPATH)/bin
> ```

---

## 4. Install and Configure mockery

mockery v2 reads a `.mockery.yaml` config file and generates type-safe
mock structs that implement your interfaces, including an `EXPECT()` fluent API.

### 4.1 Install mockery

```bash
# Option A: go install (recommended — pins to a version)
go install github.com/vektra/mockery/v2@v2.43.0

# Option B: Homebrew (macOS)
brew install mockery

# Option C: download binary directly
# https://github.com/vektra/mockery/releases

# Verify
mockery --version
# → v2.43.0
```

### 4.2 .mockery.yaml explained

```yaml
# .mockery.yaml — placed at the project root

quiet: false
disable-version-string: false
with-expecter: true       # ← generates EXPECT() fluent helpers
log-level: info

# Where generated files land: mocks/<packagename>/mock_<Interface>.go
dir: "mocks/{{.PackageName}}"
outpkg: "mock_{{.PackageName}}"
filename: "mock_{{.InterfaceName}}.go"

packages:
  github.com/ycchiranjeevi/scf/invoice:
    interfaces:
      Repository:          # generates MockRepository
      GSTValidator:        # generates MockGSTValidator

  github.com/ycchiranjeevi/scf/financing:
    interfaces:
      FacilityRepository:  # generates MockFacilityRepository
      DrawdownRepository:  # generates MockDrawdownRepository
      RiskEvaluator:       # generates MockRiskEvaluator
```

### 4.3 Generate mocks

```bash
# Run from the project root (where .mockery.yaml lives)
mockery

# Output:
# INF Starting mockery
# INF Walking dry-run
# INF Generating mocks/invoice/mock_Repository.go
# INF Generating mocks/invoice/mock_GSTValidator.go
# INF Generating mocks/financing/mock_FacilityRepository.go
# INF Generating mocks/financing/mock_DrawdownRepository.go
# INF Generating mocks/financing/mock_RiskEvaluator.go
```

> **Tip:** Add `go generate` support by placing this comment in your source:
> ```go
> //go:generate mockery
> ```
> Then run `go generate ./...` from the project root.

### 4.4 Regenerate after interface changes

Every time you add a method to a repository or service interface, regenerate:

```bash
mockery
# or
go generate ./...
```

---

## 5. Module 1: invoice package

### invoice.go — Key concepts

| Type | Role |
|---|---|
| `Invoice` | Aggregate root; owns status, GSTIN, amount |
| `Status` | Typed state machine enum (Draft→Submitted→Accepted→Discounted→Paid) |
| `Repository` | Port (interface) for persistence — injected via DI |
| `GSTValidator` | Port for GSTN API validation |
| `Service` | Application service — orchestrates use-cases |

### Domain methods worth noting

```go
// State machine guard
inv.CanTransitionTo(invoice.StatusSubmitted) // → bool

// Present value of invoice for discount pricing
inv.DiscountedValue(annualRatePct, asOf)     // → float64

// Days remaining until due
inv.DaysToMaturity(now)                      // → int
```

---

## 6. Module 2: financing package

### financing.go — Key concepts

| Type | Role |
|---|---|
| `Facility` | Credit limit granted to a supplier by anchor programme |
| `Drawdown` | A single disbursement event against a facility |
| `RiskBand` | Bayesian posterior tier (P10/P50/P90) |
| `RouterInput/Output` | Intelligent Financing Router I/O types |
| `Service` | Orchestrates allocation, drawdowns, repayments, routing |

### Intelligent Financing Router decision tree

```
InvoiceAmount ≥ ₹5L AND anchor on TReDS exchange?
  └─ YES → ProductTReDS   (rate: P90=6.5%, P50=8%, P10=10.5%)
  └─ NO  →
       OCENEligible AND amount < ₹5L?
         └─ YES → ProductOCEN      (rate: P90=7.5%, P50=9.5%, P10=12%)
         └─ NO  → ProductReverseFactoring (flat 9%)
```

---

## 7. Testify Unit Tests

### 7.1 Key imports

```go
import (
    "testing"
    "github.com/stretchr/testify/assert"   // non-fatal assertions
    "github.com/stretchr/testify/require"  // fatal assertions (stops test immediately)
    "github.com/stretchr/testify/suite"    // test suite support
)
```

### 7.2 Patterns used

#### Table-driven tests with `t.Run`

```go
func TestInvoice_Validate(t *testing.T) {
    tests := []struct {
        name    string
        mutate  func(*invoice.Invoice)
        wantErr bool
        errIs   error
    }{
        {"valid invoice passes", func(_ *invoice.Invoice) {}, false, nil},
        {"missing invoice number", func(i *invoice.Invoice) { i.InvoiceNumber = "" }, true, invoice.ErrInvalidInvoice},
        // ...
    }
    for _, tc := range tests {
        t.Run(tc.name, func(t *testing.T) {
            inv := validInvoice()
            tc.mutate(inv)
            err := inv.Validate()
            if tc.wantErr {
                require.Error(t, err)
                assert.ErrorIs(t, err, tc.errIs)
            } else {
                require.NoError(t, err)
            }
        })
    }
}
```

#### Test Suites with shared setup

```go
type InvoiceServiceSuite struct {
    suite.Suite                            // embeds *testing.T helpers
    ctx      context.Context
    mockRepo *mockinvoice.MockRepository
    mockGST  *mockinvoice.MockGSTValidator
    svc      *invoice.Service
}

// SetupTest runs before EACH test method in the suite
func (s *InvoiceServiceSuite) SetupTest() {
    s.mockRepo = mockinvoice.NewMockRepository(s.T())
    s.mockGST  = mockinvoice.NewMockGSTValidator(s.T())
    s.svc = invoice.NewService(s.mockRepo, s.mockGST)
}

// Register the suite with Go's test runner
func TestInvoiceServiceSuite(t *testing.T) {
    suite.Run(t, new(InvoiceServiceSuite))
}
```

#### Using generated mocks

```go
// 1. Set expectation: method + args + return values
s.mockRepo.On("FindByInvoiceNumber", s.ctx, "GST/2024/001").
    Return(nil, invoice.ErrInvoiceNotFound).Once()

// 2. Set expectation for GST validator
s.mockGST.On("Validate", s.ctx, "36AAAPL1234F1Z5").
    Return(true, nil).Once()

// 3. Set expectation for save
s.mockRepo.On("Save", s.ctx, inv).Return(nil).Once()

// 4. Execute
err := s.svc.CreateInvoice(s.ctx, inv)
s.Require().NoError(err)

// 5. AssertExpectations is called automatically via Cleanup registered in
//    NewMockRepository(t) — no manual call needed
```

#### `assert` vs `require`

| | `assert` | `require` |
|---|---|---|
| On failure | marks test failed, continues | marks test failed, stops immediately |
| Use when | checking multiple independent things | preconditions that make later checks meaningless |

---

## 8. Running Unit Tests

```bash
# Run all tests in all packages
go test ./...

# Run with verbose output
go test -v ./...

# Run a specific package
go test -v ./invoice/...
go test -v ./financing/...

# Run a specific test function
go test -v -run TestInvoice_Validate ./invoice/...

# Run a specific suite method
go test -v -run TestInvoiceServiceSuite/TestCreateInvoice_HappyPath ./invoice/...

# With race detector (always do this in CI)
go test -race ./...

# With coverage
go test -cover ./...
go test -coverprofile=coverage.out ./...
go tool cover -html=coverage.out   # open in browser
```

---

## 9. Ginkgo/Gomega Integration Tests

### 9.1 Bootstrap: suite_test.go

Every Ginkgo package needs exactly **one** suite bootstrap:

```go
package integration

import (
    "testing"
    . "github.com/onsi/ginkgo/v2"
    . "github.com/onsi/gomega"
)

func TestSCFIntegration(t *testing.T) {
    RegisterFailHandler(Fail)       // wire Ginkgo's Fail into Gomega
    RunSpecs(t, "SCF Integration Suite")
}
```

> The dot-imports (`. "github.com/onsi/ginkgo/v2"`) bring `Describe`, `It`,
> `BeforeEach`, `By`, `Expect`, `DescribeTable`, `Entry`, etc. into scope.

### 9.2 Ginkgo spec structure

```
Describe("Subject under test")
  └─ Context("given some condition")
       └─ It("behaves in this way", func() { ... })
```

```go
Describe("Invoice Domain — Integration", func() {

    BeforeEach(func() {
        // runs before every It in this Describe
        repo = newInMemInvoiceRepo()
        svc  = invoice.NewService(repo, &stubGSTValidator{})
    })

    Describe("CreateInvoice", func() {
        Context("when all inputs are valid", func() {
            It("persists the invoice in DRAFT status", func() {
                Expect(svc.CreateInvoice(ctx, inv)).To(Succeed())
                stored, err := svc.GetInvoice(ctx, inv.ID)
                Expect(err).NotTo(HaveOccurred())
                Expect(stored.Status).To(Equal(invoice.StatusDraft))
            })
        })
    })
})
```

### 9.3 Gomega matchers reference

```go
Expect(err).To(Succeed())                              // err == nil
Expect(err).NotTo(HaveOccurred())                     // err == nil (alias)
Expect(err).To(MatchError(invoice.ErrDuplicateInvoice))
Expect(err).To(MatchError(ContainSubstring("duplicate")))
Expect(x).To(Equal(y))
Expect(x).To(BeNumerically("~", 19726, 5))            // within ±5
Expect(x).To(BeNumerically("<=", 1000))
Expect(x).To(BeNumerically(">=", 0))
Expect(slice).To(HaveLen(3))
Expect(slice).To(BeEmpty())
Expect(str).NotTo(BeEmpty())
Expect(ptr).NotTo(BeNil())
Expect(b).To(BeTrue())
Expect(b).To(BeFalse())
```

### 9.4 DescribeTable for data-driven Ginkgo specs

```go
DescribeTable("product selection",
    func(input financing.RouterInput, wantProduct financing.ProductType, wantMaxBps int) {
        out := svc.RouteFinancing(ctx, input)
        Expect(out.RecommendedProduct).To(Equal(wantProduct))
        Expect(out.EstimatedRateBps).To(BeNumerically("<=", wantMaxBps))
    },
    Entry("TReDS P50", financing.RouterInput{...}, financing.ProductTReDS, 850),
    Entry("OCEN P90",  financing.RouterInput{...}, financing.ProductOCEN,  800),
)
```

### 9.5 By() — narrative steps in long specs

`By()` adds readable step labels to test output. Invaluable for long
end-to-end specs:

```go
It("completes the full financing lifecycle", func() {
    By("Allocating a ₹50L facility")
    // ...

    By("Drawing ₹24L against the facility")
    // ...

    By("Recording repayment")
    // ...
})
```

Output with `ginkgo -v`:
```
  [It] completes the full financing lifecycle
    STEP: Allocating a ₹50L facility
    STEP: Drawing ₹24L against the facility
    STEP: Recording repayment
```

### 9.6 In-memory repositories vs mocks in integration tests

| | Unit tests (testify) | Integration tests (Ginkgo) |
|---|---|---|
| Dependencies | **Mocks** — verify exact call contracts | **In-memory repos** — real state, no I/O |
| What they test | Service logic in isolation | Multi-step workflows, state transitions |
| Speed | Fastest (no I/O) | Fast (in-process, no network) |
| Coupling | Low (mock ≈ contract test) | Higher (tests real interactions) |

---

## 10. Running Integration Tests

```bash
# Standard go test runner
go test -v ./integration/...

# With the Ginkgo CLI (better output, more options)
ginkgo -v ./integration/...

# Run only specs matching a label pattern
ginkgo -v --label-filter="invoice" ./integration/...

# Focus on a specific Describe/It
ginkgo -v --focus="Full SCF Workflow" ./integration/...

# Run in parallel (Ginkgo manages process-level isolation)
ginkgo -v -p ./integration/...

# Watch mode (re-runs on file change) — great during development
ginkgo watch -v ./integration/...

# Run ALL tests (unit + integration) with race detector
go test -race ./...

# Generate Ginkgo bootstrap for a new package
ginkgo bootstrap             # creates suite_test.go
ginkgo generate invoice      # creates invoice_test.go scaffold
```

---

## 11. CI/CD Integration (GitHub Actions example)

```yaml
# .github/workflows/test.yml
name: Test

on: [push, pull_request]

jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4

      - uses: actions/setup-go@v5
        with:
          go-version: '1.22'

      - name: Install mockery
        run: go install github.com/vektra/mockery/v2@v2.43.0

      - name: Install ginkgo CLI
        run: go install github.com/onsi/ginkgo/v2/ginkgo@v2.19.0

      - name: Download dependencies
        run: go mod download

      - name: Verify mocks are up to date
        run: |
          mockery
          git diff --exit-code mocks/   # fails if mocks are stale

      - name: Unit tests (testify)
        run: go test -race -cover -coverprofile=unit-coverage.out ./invoice/... ./financing/...

      - name: Integration tests (ginkgo)
        run: ginkgo -v -race ./integration/...

      - name: Upload coverage
        uses: codecov/codecov-action@v4
        with:
          files: unit-coverage.out
```

---

## 12. go.mod (final state after all dependencies)

```
module github.com/ycchiranjeevi/scf

go 1.22

require (
    github.com/onsi/ginkgo/v2 v2.19.0
    github.com/onsi/gomega v1.34.0
    github.com/stretchr/mock v1.6.0
    github.com/stretchr/testify v1.9.0
)
```

---

## 13. Common Pitfalls and How to Avoid Them

### Mock expectations not satisfied
```
mock: I]was expected to be called but was not: ...
```
**Cause:** You set up `.On(...)` but the code path didn't reach that method.
**Fix:** Use `.Maybe()` for optional calls; verify your service logic paths.

### Wrong number of `.Once()` calls
```
mock: Unexpected call to ...
```
**Cause:** Mock was configured with `.Once()` but the method was called twice.
**Fix:** Use `.Times(n)` or chain multiple `.Once()` setups.

### Ginkgo `BeforeEach` scope confusion
`BeforeEach` at the outer `Describe` level runs for ALL nested specs.
`BeforeEach` inside a `Context` runs only for specs in that context.
Order is outermost → innermost.

### Gomega `Expect` outside Ginkgo
If you use `Expect` in a goroutine, wrap it with `Eventually`:
```go
Eventually(func() error {
    return checkSomething()
}, 5*time.Second).Should(Succeed())
```

### Interface not matching generated mock
After changing an interface, always run `mockery` again. The compiler
will catch mismatches since mocks implement the interface explicitly.

---

## 14. Quick Reference Cheatsheet

```bash
# Setup (one time)
go mod init github.com/yourorg/scf
go get github.com/stretchr/testify@v1.9.0
go get github.com/stretchr/mock@v1.6.0
go get github.com/onsi/ginkgo/v2@v2.19.0
go get github.com/onsi/gomega@v1.34.0
go install github.com/vektra/mockery/v2@v2.43.0
go install github.com/onsi/ginkgo/v2/ginkgo@v2.19.0

# Generate mocks
mockery                                  # reads .mockery.yaml

# Run unit tests
go test -race -v ./...

# Run unit tests with coverage
go test -race -coverprofile=cov.out ./invoice/... ./financing/...
go tool cover -html=cov.out

# Run integration tests
ginkgo -v ./integration/...

# Focus a single spec
ginkgo -v --focus="OCEN Workflow" ./integration/...

# Watch mode
ginkgo watch -v ./...
```



