package invoice_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/ycchiranjeevi/scf/invoice"
	mockinvoice "github.com/ycchiranjeevi/scf/mocks/invoice"
)

// ─── Helpers ──────────────────────────────────────────────────────────────────

func validInvoice() *invoice.Invoice {
	now := time.Now().UTC()
	return &invoice.Invoice{
		ID:            "INV-001",
		InvoiceNumber: "GST/2024-25/001",
		SupplierGSTIN: "36AAAPL1234F1Z5", // 15-char sample
		BuyerGSTIN:    "27AABCU9603R1ZX",
		Amount:        1_000_000.00,
		IssueDate:     now,
		DueDate:       now.AddDate(0, 0, 90),
	}
}

// ─── Table-Driven: Invoice.Validate ──────────────────────────────────────────

func TestInvoice_Validate(t *testing.T) {
	now := time.Now().UTC()

	tests := []struct {
		name    string
		mutate  func(*invoice.Invoice)
		wantErr bool
		errIs   error
	}{
		{
			name:    "valid invoice passes",
			mutate:  func(_ *invoice.Invoice) {},
			wantErr: false,
		},
		{
			name:    "missing invoice number",
			mutate:  func(i *invoice.Invoice) { i.InvoiceNumber = "" },
			wantErr: true,
			errIs:   invoice.ErrInvalidInvoice,
		},
		{
			name:    "short supplier GSTIN",
			mutate:  func(i *invoice.Invoice) { i.SupplierGSTIN = "SHORT" },
			wantErr: true,
			errIs:   invoice.ErrInvalidInvoice,
		},
		{
			name:    "zero amount",
			mutate:  func(i *invoice.Invoice) { i.Amount = 0 },
			wantErr: true,
			errIs:   invoice.ErrInvalidInvoice,
		},
		{
			name:    "negative amount",
			mutate:  func(i *invoice.Invoice) { i.Amount = -500 },
			wantErr: true,
			errIs:   invoice.ErrInvalidInvoice,
		},
		{
			name:    "due date before issue date",
			mutate:  func(i *invoice.Invoice) { i.DueDate = now.AddDate(0, 0, -1) },
			wantErr: true,
			errIs:   invoice.ErrInvalidInvoice,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			inv := validInvoice()
			tc.mutate(inv)
			err := inv.Validate()
			if tc.wantErr {
				require.Error(t, err)
				if tc.errIs != nil {
					assert.ErrorIs(t, err, tc.errIs)
				}
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// ─── Table-Driven: Invoice.CanTransitionTo ────────────────────────────────────

func TestInvoice_CanTransitionTo(t *testing.T) {
	tests := []struct {
		from    invoice.Status
		to      invoice.Status
		allowed bool
	}{
		{invoice.StatusDraft, invoice.StatusSubmitted, true},
		{invoice.StatusDraft, invoice.StatusAccepted, false},
		{invoice.StatusSubmitted, invoice.StatusAccepted, true},
		{invoice.StatusSubmitted, invoice.StatusRejected, true},
		{invoice.StatusAccepted, invoice.StatusDiscounted, true},
		{invoice.StatusDiscounted, invoice.StatusPaid, true},
		{invoice.StatusPaid, invoice.StatusDraft, false},
	}
	for _, tc := range tests {
		t.Run(string(tc.from)+"→"+string(tc.to), func(t *testing.T) {
			inv := &invoice.Invoice{Status: tc.from}
			assert.Equal(t, tc.allowed, inv.CanTransitionTo(tc.to))
		})
	}
}

// ─── Table-Driven: Invoice.DiscountedValue ───────────────────────────────────

func TestInvoice_DiscountedValue(t *testing.T) {
	now := time.Now().UTC()
	inv := &invoice.Invoice{
		Amount:  1_000_000,
		DueDate: now.AddDate(0, 0, 90),
	}

	tests := []struct {
		name       string
		rate       float64
		daysOffset int
		minPV      float64
		maxPV      float64
	}{
		// At 8% pa, 90 days: PV = 1M / (1 + 0.08*90/365) ≈ 980,873
		{"8pct_90days", 8.0, 0, 975_000, 985_000},
		// At 12% pa, 90 days: PV ≈ 971,817
		{"12pct_90days", 12.0, 0, 965_000, 978_000},
		// Already matured → no discount
		{"matured", 8.0, 91, 999_999, 1_000_001},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			asOf := now.AddDate(0, 0, tc.daysOffset)
			pv := inv.DiscountedValue(tc.rate, asOf)
			assert.GreaterOrEqual(t, pv, tc.minPV, "PV too low")
			assert.LessOrEqual(t, pv, tc.maxPV, "PV too high")
		})
	}
}

// ─── Test Suite: InvoiceService ──────────────────────────────────────────────

// InvoiceServiceSuite groups all service-level tests with shared mock setup.
type InvoiceServiceSuite struct {
	suite.Suite
	ctx       context.Context
	mockRepo  *mockinvoice.MockRepository
	mockGST   *mockinvoice.MockGSTValidator
	svc       *invoice.Service
}

func (s *InvoiceServiceSuite) SetupTest() {
	s.ctx = context.Background()
	s.mockRepo = mockinvoice.NewMockRepository(s.T())
	s.mockGST = mockinvoice.NewMockGSTValidator(s.T())
	s.svc = invoice.NewService(s.mockRepo, s.mockGST)
}

func TestInvoiceServiceSuite(t *testing.T) {
	suite.Run(t, new(InvoiceServiceSuite))
}

// ── CreateInvoice ─────────────────────────────────────────────────────────────

func (s *InvoiceServiceSuite) TestCreateInvoice_HappyPath() {
	inv := validInvoice()

	// No existing invoice with same number
	s.mockRepo.On("FindByInvoiceNumber", s.ctx, inv.InvoiceNumber).
		Return(nil, invoice.ErrInvoiceNotFound).Once()

	// GSTN validation passes
	s.mockGST.On("Validate", s.ctx, inv.SupplierGSTIN).
		Return(true, nil).Once()

	// Repo accepts the save
	s.mockRepo.On("Save", s.ctx, inv).Return(nil).Once()

	err := s.svc.CreateInvoice(s.ctx, inv)

	s.Require().NoError(err)
	s.Equal(invoice.StatusDraft, inv.Status)
	s.True(inv.GSTValidated)
}

func (s *InvoiceServiceSuite) TestCreateInvoice_DuplicateRejected() {
	inv := validInvoice()
	existing := validInvoice()
	existing.ID = "ALREADY-EXISTS"

	s.mockRepo.On("FindByInvoiceNumber", s.ctx, inv.InvoiceNumber).
		Return(existing, nil).Once()

	err := s.svc.CreateInvoice(s.ctx, inv)

	s.Require().Error(err)
	s.ErrorIs(err, invoice.ErrDuplicateInvoice)
}

func (s *InvoiceServiceSuite) TestCreateInvoice_InvalidDataRejected() {
	inv := validInvoice()
	inv.Amount = -1 // bad

	err := s.svc.CreateInvoice(s.ctx, inv)

	s.Require().Error(err)
	s.ErrorIs(err, invoice.ErrInvalidInvoice)
	// no repo calls should have been made
	s.mockRepo.AssertNotCalled(s.T(), "Save")
}

func (s *InvoiceServiceSuite) TestCreateInvoice_GSTNValidationError_StillSaves() {
	inv := validInvoice()

	s.mockRepo.On("FindByInvoiceNumber", s.ctx, inv.InvoiceNumber).
		Return(nil, invoice.ErrInvoiceNotFound).Once()

	s.mockGST.On("Validate", s.ctx, inv.SupplierGSTIN).
		Return(false, errors.New("GSTN API timeout")).Once()

	err := s.svc.CreateInvoice(s.ctx, inv)

	// GST error should bubble up — no silent swallow
	s.Require().Error(err)
	s.Contains(err.Error(), "GSTN validation error")
}

// ── SubmitToExchange ──────────────────────────────────────────────────────────

func (s *InvoiceServiceSuite) TestSubmitToExchange_HappyPath() {
	inv := validInvoice()
	inv.Status = invoice.StatusDraft

	s.mockRepo.On("FindByID", s.ctx, inv.ID).Return(inv, nil).Once()
	s.mockRepo.On("UpdateStatus", s.ctx, inv.ID, invoice.StatusSubmitted).Return(nil).Once()

	err := s.svc.SubmitToExchange(s.ctx, inv.ID, invoice.ExchangeRXIL)

	s.Require().NoError(err)
}

func (s *InvoiceServiceSuite) TestSubmitToExchange_AlreadySubmitted_Fails() {
	inv := validInvoice()
	inv.Status = invoice.StatusSubmitted // already past Draft

	s.mockRepo.On("FindByID", s.ctx, inv.ID).Return(inv, nil).Once()

	err := s.svc.SubmitToExchange(s.ctx, inv.ID, invoice.ExchangeRXIL)

	s.Require().Error(err)
	s.ErrorIs(err, invoice.ErrInvalidStatusTrans)
}

// ── ApplyDiscount ─────────────────────────────────────────────────────────────

func (s *InvoiceServiceSuite) TestApplyDiscount_HappyPath() {
	inv := validInvoice()
	inv.Status = invoice.StatusAccepted

	s.mockRepo.On("FindByID", s.ctx, inv.ID).Return(inv, nil).Once()
	s.mockRepo.On("UpdateStatus", s.ctx, inv.ID, invoice.StatusDiscounted).Return(nil).Once()

	err := s.svc.ApplyDiscount(s.ctx, inv.ID, "FINANCER-001", 8.5)

	s.Require().NoError(err)
}

func (s *InvoiceServiceSuite) TestApplyDiscount_AlreadyDiscounted() {
	inv := validInvoice()
	inv.Status = invoice.StatusDiscounted

	s.mockRepo.On("FindByID", s.ctx, inv.ID).Return(inv, nil).Once()

	err := s.svc.ApplyDiscount(s.ctx, inv.ID, "FINANCER-001", 8.5)

	s.Require().Error(err)
	s.ErrorIs(err, invoice.ErrAlreadyDiscounted)
}
