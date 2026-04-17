package financing_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"

	"github.com/ycchiranjeevi/scf/financing"
	mockfin "github.com/ycchiranjeevi/scf/mocks/financing"
)

// ─── Helpers ──────────────────────────────────────────────────────────────────

func activeFacility() *financing.Facility {
	now := time.Now().UTC()
	return &financing.Facility{
		ID:             "FAC-001",
		SupplierGSTIN:  "36AAAPL1234F1Z5",
		AnchorBuyerGST: "27AABCU9603R1ZX",
		TotalLimit:     5_000_000,
		UtilisedAmount: 0,
		ProductType:    financing.ProductTReDS,
		RiskBand:       financing.RiskP50,
		AnnualRateBps:  800,
		ValidFrom:      now.AddDate(0, -1, 0),
		ValidTo:        now.AddDate(1, 0, 0),
		Active:         true,
	}
}

// ─── Table-Driven: Facility helpers ──────────────────────────────────────────

func TestFacility_AvailableBalance(t *testing.T) {
	tests := []struct {
		name      string
		total     float64
		utilised  float64
		expected  float64
	}{
		{"fully available", 5_000_000, 0, 5_000_000},
		{"half utilised", 5_000_000, 2_500_000, 2_500_000},
		{"fully utilised", 5_000_000, 5_000_000, 0},
		{"over utilised — clamp at zero", 5_000_000, 6_000_000, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &financing.Facility{TotalLimit: tc.total, UtilisedAmount: tc.utilised}
			assert.Equal(t, tc.expected, f.AvailableBalance())
		})
	}
}

func TestFacility_UtilisationPct(t *testing.T) {
	f := &financing.Facility{TotalLimit: 1_000_000, UtilisedAmount: 375_000}
	assert.Equal(t, 37.5, f.UtilisationPct())
}

func TestFacility_IsExpired(t *testing.T) {
	now := time.Now().UTC()
	f := &financing.Facility{ValidTo: now.AddDate(0, 0, -1)} // expired yesterday
	assert.True(t, f.IsExpired(now))

	f.ValidTo = now.AddDate(0, 0, 1)
	assert.False(t, f.IsExpired(now))
}

// ─── Table-Driven: Drawdown.AccrueInterest ───────────────────────────────────

func TestDrawdown_AccrueInterest(t *testing.T) {
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	d := &financing.Drawdown{
		Amount:      1_000_000,
		DisbursedOn: base,
		Status:      financing.DrawdownDisbursed,
	}

	// 8% pa for 90 days = 1M * 0.08 * 90/365 ≈ 19,726
	interest := d.AccrueInterest(8.0, base.AddDate(0, 0, 90))
	assert.InDelta(t, 19726.0, interest, 5.0, "interest within ₹5 tolerance")
}

// ─── Table-Driven: RouteFinancing ────────────────────────────────────────────

func TestRouteFinancing(t *testing.T) {
	svc := financing.NewService(nil, nil, nil) // router needs no repos

	tests := []struct {
		name            string
		input           financing.RouterInput
		wantProduct     financing.ProductType
		wantRateBpsMax  int
	}{
		{
			name: "large invoice with TReDS-listed anchor → TReDS",
			input: financing.RouterInput{
				InvoiceAmount:   1_000_000,
				ExchangesListed: []string{"RXIL", "M1XCHANGE"},
				RiskBand:        financing.RiskP50,
			},
			wantProduct:    financing.ProductTReDS,
			wantRateBpsMax: 1000,
		},
		{
			name: "small OCEN-eligible supplier → OCEN",
			input: financing.RouterInput{
				InvoiceAmount:  200_000,
				OCENEligible:   true,
				RiskBand:       financing.RiskP90,
			},
			wantProduct:    financing.ProductOCEN,
			wantRateBpsMax: 800,
		},
		{
			name: "no exchange, no OCEN → reverse factoring fallback",
			input: financing.RouterInput{
				InvoiceAmount: 300_000,
				RiskBand:      financing.RiskP10,
			},
			wantProduct:    financing.ProductReverseFactoring,
			wantRateBpsMax: 1000,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := svc.RouteFinancing(context.Background(), tc.input)
			assert.Equal(t, tc.wantProduct, out.RecommendedProduct)
			assert.LessOrEqual(t, out.EstimatedRateBps, tc.wantRateBpsMax)
			assert.NotEmpty(t, out.Rationale)
		})
	}
}

// ─── Test Suite: FinancingService ─────────────────────────────────────────────

type FinancingServiceSuite struct {
	suite.Suite
	ctx         context.Context
	mockFacRepo *mockfin.MockFacilityRepository
	mockDDRepo  *mockfin.MockDrawdownRepository
	mockRisk    *mockfin.MockRiskEvaluator
	svc         *financing.Service
}

func (s *FinancingServiceSuite) SetupTest() {
	s.ctx = context.Background()
	s.mockFacRepo = mockfin.NewMockFacilityRepository(s.T())
	s.mockDDRepo = mockfin.NewMockDrawdownRepository(s.T())
	s.mockRisk = mockfin.NewMockRiskEvaluator(s.T())
	s.svc = financing.NewService(s.mockFacRepo, s.mockDDRepo, s.mockRisk)
}

func TestFinancingServiceSuite(t *testing.T) {
	suite.Run(t, new(FinancingServiceSuite))
}

// ── AllocateFacility ──────────────────────────────────────────────────────────

func (s *FinancingServiceSuite) TestAllocateFacility_HappyPath() {
	fac := activeFacility()
	fac.RiskBand = ""       // unset — should be populated by risk engine
	fac.AnnualRateBps = 0   // unset

	s.mockRisk.On("EvaluateRisk", s.ctx, fac.SupplierGSTIN).
		Return(financing.RiskP50, 800, nil).Once()

	s.mockFacRepo.On("Save", s.ctx, fac).Return(nil).Once()

	err := s.svc.AllocateFacility(s.ctx, fac)

	s.Require().NoError(err)
	s.Equal(financing.RiskP50, fac.RiskBand)
	s.Equal(800, fac.AnnualRateBps)
	s.True(fac.Active)
}

func (s *FinancingServiceSuite) TestAllocateFacility_ZeroLimit_Fails() {
	fac := activeFacility()
	fac.TotalLimit = 0

	err := s.svc.AllocateFacility(s.ctx, fac)

	s.Require().Error(err)
	s.ErrorIs(err, financing.ErrInvalidDrawdown)
	s.mockRisk.AssertNotCalled(s.T(), "EvaluateRisk")
}

// ── RequestDrawdown ───────────────────────────────────────────────────────────

func (s *FinancingServiceSuite) TestRequestDrawdown_HappyPath() {
	fac := activeFacility()
	repayDue := time.Now().UTC().AddDate(0, 0, 90)

	s.mockFacRepo.On("FindByID", s.ctx, fac.ID).Return(fac, nil).Once()
	s.mockDDRepo.On("Save", s.ctx, matchAny()).Return(nil).Once()
	s.mockFacRepo.On("UpdateUtilisation", s.ctx, fac.ID, float64(1_000_000)).Return(nil).Once()

	dd, err := s.svc.RequestDrawdown(s.ctx, fac.ID, "INV-001", 1_000_000, repayDue)

	s.Require().NoError(err)
	s.Equal(financing.DrawdownPending, dd.Status)
	s.Equal(float64(1_000_000), dd.Amount)
}

func (s *FinancingServiceSuite) TestRequestDrawdown_ExceedsLimit() {
	fac := activeFacility()
	fac.TotalLimit = 1_000_000
	fac.UtilisedAmount = 800_000 // only 200k left

	s.mockFacRepo.On("FindByID", s.ctx, fac.ID).Return(fac, nil).Once()

	_, err := s.svc.RequestDrawdown(s.ctx, fac.ID, "INV-002", 500_000, time.Now().Add(24*time.Hour))

	s.Require().Error(err)
	s.ErrorIs(err, financing.ErrInsufficientBalance)
}

func (s *FinancingServiceSuite) TestRequestDrawdown_ExpiredFacility() {
	fac := activeFacility()
	fac.ValidTo = time.Now().UTC().AddDate(0, 0, -5) // expired

	s.mockFacRepo.On("FindByID", s.ctx, fac.ID).Return(fac, nil).Once()

	_, err := s.svc.RequestDrawdown(s.ctx, fac.ID, "INV-003", 100_000, time.Now().Add(24*time.Hour))

	s.Require().Error(err)
	s.ErrorIs(err, financing.ErrInvalidDrawdown)
}

// ── RecordRepayment ───────────────────────────────────────────────────────────

func (s *FinancingServiceSuite) TestRecordRepayment_HappyPath() {
	fac := activeFacility()
	fac.UtilisedAmount = 1_000_000

	dd := &financing.Drawdown{
		ID:         "DD-001",
		FacilityID: fac.ID,
		Amount:     1_000_000,
		Status:     financing.DrawdownDisbursed,
	}
	repaidOn := time.Now().UTC()

	s.mockDDRepo.On("FindByID", s.ctx, dd.ID).Return(dd, nil).Once()
	s.mockFacRepo.On("FindByID", s.ctx, fac.ID).Return(fac, nil).Once()
	s.mockDDRepo.On("MarkRepaid", s.ctx, dd.ID, repaidOn).Return(nil).Once()
	s.mockFacRepo.On("UpdateUtilisation", s.ctx, fac.ID, float64(0)).Return(nil).Once()

	err := s.svc.RecordRepayment(s.ctx, dd.ID, repaidOn)

	s.Require().NoError(err)
}

func (s *FinancingServiceSuite) TestRecordRepayment_AlreadyRepaid() {
	dd := &financing.Drawdown{
		ID:     "DD-002",
		Status: financing.DrawdownRepaid,
	}
	s.mockDDRepo.On("FindByID", s.ctx, dd.ID).Return(dd, nil).Once()

	err := s.svc.RecordRepayment(s.ctx, dd.ID, time.Now())

	s.Require().Error(err)
	s.ErrorIs(err, financing.ErrAlreadyRepaid)
}

// matchAny returns a mock.MatchedBy matcher that accepts any *financing.Drawdown.
func matchAny() interface{} {
	return mock.MatchedBy(func(_ *financing.Drawdown) bool { return true })
}
