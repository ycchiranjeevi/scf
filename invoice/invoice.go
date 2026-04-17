// Package invoice implements the Invoice domain for Supply Chain Finance.
// It covers invoice lifecycle: creation, submission to TReDS, status tracking,
// and discount request handling for MSME suppliers.
package invoice

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ─── Domain Errors ───────────────────────────────────────────────────────────

var (
	ErrInvoiceNotFound    = errors.New("invoice not found")
	ErrInvalidInvoice     = errors.New("invoice validation failed")
	ErrDuplicateInvoice   = errors.New("duplicate invoice number")
	ErrInvalidStatusTrans = errors.New("invalid status transition")
	ErrAlreadyDiscounted  = errors.New("invoice already discounted")
)

// ─── Domain Enums ─────────────────────────────────────────────────────────────

// Status represents the lifecycle state of an invoice within LedgerNexa.
type Status string

const (
	StatusDraft      Status = "DRAFT"
	StatusSubmitted  Status = "SUBMITTED"  // uploaded to TReDS exchange
	StatusAccepted   Status = "ACCEPTED"   // anchor buyer accepted
	StatusDiscounted Status = "DISCOUNTED" // financer has discounted
	StatusPaid       Status = "PAID"       // anchor buyer settled
	StatusRejected   Status = "REJECTED"
)

// validTransitions defines allowed state-machine moves.
var validTransitions = map[Status][]Status{
	StatusDraft:      {StatusSubmitted},
	StatusSubmitted:  {StatusAccepted, StatusRejected},
	StatusAccepted:   {StatusDiscounted},
	StatusDiscounted: {StatusPaid},
}

// Exchange identifies which TReDS platform the invoice is listed on.
type Exchange string

const (
	ExchangeRXIL      Exchange = "RXIL"
	ExchangeM1        Exchange = "M1XCHANGE"
	ExchangeInvoiceMart Exchange = "INVOICEMART"
	ExchangeC2TReDS   Exchange = "C2TREDS"
	ExchangeDTX       Exchange = "DTX"
)

// ─── Domain Model ─────────────────────────────────────────────────────────────

// Invoice represents a trade receivable in the supply chain.
type Invoice struct {
	ID             string
	InvoiceNumber  string
	SupplierGSTIN  string
	BuyerGSTIN     string
	Amount         float64   // INR
	DueDate        time.Time
	IssueDate      time.Time
	Status         Status
	Exchange       Exchange
	DiscountRate   float64 // annualised %, set when discounted
	FinancerID     string
	GSTValidated   bool
	UdyamNumber    string // MSME supplier registration
}

// Validate checks mandatory fields and business rules.
func (inv *Invoice) Validate() error {
	if inv.InvoiceNumber == "" {
		return fmt.Errorf("%w: invoice number required", ErrInvalidInvoice)
	}
	if len(inv.SupplierGSTIN) != 15 {
		return fmt.Errorf("%w: invalid supplier GSTIN length", ErrInvalidInvoice)
	}
	if len(inv.BuyerGSTIN) != 15 {
		return fmt.Errorf("%w: invalid buyer GSTIN length", ErrInvalidInvoice)
	}
	if inv.Amount <= 0 {
		return fmt.Errorf("%w: amount must be positive", ErrInvalidInvoice)
	}
	if inv.DueDate.Before(inv.IssueDate) {
		return fmt.Errorf("%w: due date before issue date", ErrInvalidInvoice)
	}
	return nil
}

// CanTransitionTo checks if a status move is allowed.
func (inv *Invoice) CanTransitionTo(next Status) bool {
	allowed, ok := validTransitions[inv.Status]
	if !ok {
		return false
	}
	for _, s := range allowed {
		if s == next {
			return true
		}
	}
	return false
}

// DaysToMaturity returns the number of days until the invoice due date.
func (inv *Invoice) DaysToMaturity(now time.Time) int {
	d := inv.DueDate.Sub(now)
	if d < 0 {
		return 0
	}
	return int(d.Hours() / 24)
}

// DiscountedValue calculates the present value at a given annual rate.
// Uses simple discount: PV = FV / (1 + r * t/365)
func (inv *Invoice) DiscountedValue(annualRate float64, now time.Time) float64 {
	days := float64(inv.DaysToMaturity(now))
	return inv.Amount / (1 + annualRate/100*days/365)
}

// ─── Repository Interface ────────────────────────────────────────────────────

// Repository abstracts persistence — implemented by DB adapters or TReDS stubs.
type Repository interface {
	Save(ctx context.Context, inv *Invoice) error
	FindByID(ctx context.Context, id string) (*Invoice, error)
	FindByInvoiceNumber(ctx context.Context, invoiceNumber string) (*Invoice, error)
	FindBySupplier(ctx context.Context, supplierGSTIN string) ([]*Invoice, error)
	UpdateStatus(ctx context.Context, id string, status Status) error
	Delete(ctx context.Context, id string) error
}

// ─── GSTValidator Interface ──────────────────────────────────────────────────

// GSTValidator validates GSTIN numbers against the GSTN API.
type GSTValidator interface {
	Validate(ctx context.Context, gstin string) (bool, error)
}

// ─── Service ──────────────────────────────────────────────────────────────────

// Service contains the core invoice use-cases.
type Service struct {
	repo      Repository
	validator GSTValidator
}

// NewService constructs an InvoiceService.
func NewService(repo Repository, validator GSTValidator) *Service {
	return &Service{repo: repo, validator: validator}
}

// CreateInvoice validates and persists a new invoice.
func (s *Service) CreateInvoice(ctx context.Context, inv *Invoice) error {
	if err := inv.Validate(); err != nil {
		return err
	}

	// Check for duplicate
	existing, err := s.repo.FindByInvoiceNumber(ctx, inv.InvoiceNumber)
	if err == nil && existing != nil {
		return fmt.Errorf("%w: %s", ErrDuplicateInvoice, inv.InvoiceNumber)
	}

	// GST cross-validation
	valid, err := s.validator.Validate(ctx, inv.SupplierGSTIN)
	if err != nil {
		return fmt.Errorf("GSTN validation error: %w", err)
	}
	inv.GSTValidated = valid

	inv.Status = StatusDraft
	if inv.IssueDate.IsZero() {
		inv.IssueDate = time.Now().UTC()
	}

	return s.repo.Save(ctx, inv)
}

// SubmitToExchange transitions invoice from Draft → Submitted and assigns exchange.
func (s *Service) SubmitToExchange(ctx context.Context, id string, exchange Exchange) error {
	inv, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if !inv.CanTransitionTo(StatusSubmitted) {
		return fmt.Errorf("%w: %s → %s", ErrInvalidStatusTrans, inv.Status, StatusSubmitted)
	}
	inv.Exchange = exchange
	return s.repo.UpdateStatus(ctx, id, StatusSubmitted)
}

// ApplyDiscount records a discount offer from a financer.
func (s *Service) ApplyDiscount(ctx context.Context, id, financerID string, rate float64) error {
	inv, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if inv.Status == StatusDiscounted {
		return ErrAlreadyDiscounted
	}
	if !inv.CanTransitionTo(StatusDiscounted) {
		return fmt.Errorf("%w: %s → DISCOUNTED", ErrInvalidStatusTrans, inv.Status)
	}
	inv.FinancerID = financerID
	inv.DiscountRate = rate
	return s.repo.UpdateStatus(ctx, id, StatusDiscounted)
}

// GetInvoice fetches a single invoice by ID.
func (s *Service) GetInvoice(ctx context.Context, id string) (*Invoice, error) {
	return s.repo.FindByID(ctx, id)
}

// GetSupplierInvoices returns all invoices for a supplier GSTIN.
func (s *Service) GetSupplierInvoices(ctx context.Context, supplierGSTIN string) ([]*Invoice, error) {
	return s.repo.FindBySupplier(ctx, supplierGSTIN)
}
