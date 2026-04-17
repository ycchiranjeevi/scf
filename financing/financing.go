// Package financing implements the Financing domain for Supply Chain Finance.
// It manages limit allocation, drawdown requests, repayment schedules,
// and the Intelligent Financing Router that selects optimal finance products.
package financing

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
)

// ─── Domain Errors ───────────────────────────────────────────────────────────

var (
	ErrLimitExceeded       = errors.New("financing limit exceeded")
	ErrFacilityNotFound    = errors.New("facility not found")
	ErrInsufficientBalance = errors.New("insufficient available balance")
	ErrInvalidDrawdown     = errors.New("invalid drawdown request")
	ErrAlreadyRepaid       = errors.New("drawdown already repaid")
)

// ─── Domain Enums ─────────────────────────────────────────────────────────────

// ProductType enumerates the SCF finance products LedgerNexa routes across.
type ProductType string

const (
	ProductTReDS        ProductType = "TREDS"         // bill discounting via TReDS
	ProductOCEN         ProductType = "OCEN"          // OCEN loan via CredAll
	ProductFactoring    ProductType = "FACTORING"     // direct factoring
	ProductReverseFactoring ProductType = "REVERSE_FACTORING"
)

// DrawdownStatus tracks the state of each finance drawdown.
type DrawdownStatus string

const (
	DrawdownPending  DrawdownStatus = "PENDING"
	DrawdownApproved DrawdownStatus = "APPROVED"
	DrawdownDisbursed DrawdownStatus = "DISBURSED"
	DrawdownRepaid   DrawdownStatus = "REPAID"
	DrawdownDefaulted DrawdownStatus = "DEFAULTED"
)

// RiskBand represents a Bayesian posterior risk classification.
type RiskBand string

const (
	RiskP10 RiskBand = "P10" // high risk  — top 10th percentile loss
	RiskP50 RiskBand = "P50" // base case
	RiskP90 RiskBand = "P90" // low risk   — 90th percentile performance
)

// ─── Domain Models ────────────────────────────────────────────────────────────

// Facility represents a credit facility granted to a supplier.
type Facility struct {
	ID              string
	SupplierGSTIN   string
	AnchorBuyerGST  string
	TotalLimit      float64 // INR
	UtilisedAmount  float64 // INR
	ProductType     ProductType
	RiskBand        RiskBand
	AnnualRateBps   int       // basis points
	ValidFrom       time.Time
	ValidTo         time.Time
	Active          bool
}

// AvailableBalance returns unused credit headroom.
func (f *Facility) AvailableBalance() float64 {
	return math.Max(0, f.TotalLimit-f.UtilisedAmount)
}

// UtilisationPct returns percentage utilisation rounded to 2dp.
func (f *Facility) UtilisationPct() float64 {
	if f.TotalLimit == 0 {
		return 0
	}
	return math.Round(f.UtilisedAmount/f.TotalLimit*10000) / 100
}

// IsExpired checks if the facility validity window has passed.
func (f *Facility) IsExpired(now time.Time) bool {
	return now.After(f.ValidTo)
}

// EffectiveRatePct converts basis points to percentage.
func (f *Facility) EffectiveRatePct() float64 {
	return float64(f.AnnualRateBps) / 100
}

// Drawdown represents a single financing event against a facility.
type Drawdown struct {
	ID           string
	FacilityID   string
	InvoiceID    string
	Amount       float64
	DisbursedOn  time.Time
	RepaymentDue time.Time
	RepaidOn     *time.Time // nil until repaid
	Status       DrawdownStatus
	InterestAccrued float64
}

// AccrueInterest calculates simple interest accrued up to `asOf`.
func (d *Drawdown) AccrueInterest(annualRatePct float64, asOf time.Time) float64 {
	end := asOf
	if d.RepaidOn != nil {
		end = *d.RepaidOn
	}
	days := end.Sub(d.DisbursedOn).Hours() / 24
	if days < 0 {
		days = 0
	}
	return d.Amount * annualRatePct / 100 * days / 365
}

// ─── Intelligent Financing Router ────────────────────────────────────────────

// RouterInput carries the context the router needs to pick the best product.
type RouterInput struct {
	SupplierGSTIN  string
	AnchorGSTIN    string
	InvoiceAmount  float64
	DaysToMaturity int
	RiskBand       RiskBand
	ExchangesListed []string // which TReDS exchanges the anchor is live on
	OCENEligible   bool
}

// RouterOutput is the ranked financing recommendation.
type RouterOutput struct {
	RecommendedProduct ProductType
	EstimatedRateBps   int
	Rationale          string
	Alternatives       []ProductType
}

// ─── Repository Interfaces ────────────────────────────────────────────────────

// FacilityRepository abstracts persistence for Facility.
type FacilityRepository interface {
	Save(ctx context.Context, f *Facility) error
	FindByID(ctx context.Context, id string) (*Facility, error)
	FindBySupplier(ctx context.Context, supplierGSTIN string) ([]*Facility, error)
	UpdateUtilisation(ctx context.Context, id string, newUtilised float64) error
}

// DrawdownRepository abstracts persistence for Drawdown.
type DrawdownRepository interface {
	Save(ctx context.Context, d *Drawdown) error
	FindByID(ctx context.Context, id string) (*Drawdown, error)
	FindByFacility(ctx context.Context, facilityID string) ([]*Drawdown, error)
	MarkRepaid(ctx context.Context, id string, repaidOn time.Time) error
}

// RiskEvaluator computes Bayesian risk scores for a supplier.
type RiskEvaluator interface {
	EvaluateRisk(ctx context.Context, supplierGSTIN string) (RiskBand, int, error) // band, rateBps
}

// ─── Service ──────────────────────────────────────────────────────────────────

// Service handles the financing use-cases.
type Service struct {
	facilities FacilityRepository
	drawdowns  DrawdownRepository
	risk       RiskEvaluator
}

// NewService constructs a FinancingService.
func NewService(
	facilities FacilityRepository,
	drawdowns DrawdownRepository,
	risk RiskEvaluator,
) *Service {
	return &Service{
		facilities: facilities,
		drawdowns:  drawdowns,
		risk:       risk,
	}
}

// AllocateFacility creates a new credit facility after risk evaluation.
func (s *Service) AllocateFacility(
	ctx context.Context,
	f *Facility,
) error {
	if f.TotalLimit <= 0 {
		return fmt.Errorf("%w: limit must be positive", ErrInvalidDrawdown)
	}
	band, rateBps, err := s.risk.EvaluateRisk(ctx, f.SupplierGSTIN)
	if err != nil {
		return fmt.Errorf("risk evaluation failed: %w", err)
	}
	f.RiskBand = band
	f.AnnualRateBps = rateBps
	f.Active = true
	if f.ValidFrom.IsZero() {
		f.ValidFrom = time.Now().UTC()
	}
	return s.facilities.Save(ctx, f)
}

// RequestDrawdown draws from an existing facility for a specific invoice.
func (s *Service) RequestDrawdown(
	ctx context.Context,
	facilityID, invoiceID string,
	amount float64,
	repaymentDue time.Time,
) (*Drawdown, error) {
	fac, err := s.facilities.FindByID(ctx, facilityID)
	if err != nil {
		return nil, err
	}
	if !fac.Active || fac.IsExpired(time.Now().UTC()) {
		return nil, fmt.Errorf("%w: facility inactive or expired", ErrInvalidDrawdown)
	}
	if amount > fac.AvailableBalance() {
		return nil, fmt.Errorf(
			"%w: requested %.2f, available %.2f",
			ErrInsufficientBalance, amount, fac.AvailableBalance(),
		)
	}

	d := &Drawdown{
		FacilityID:   facilityID,
		InvoiceID:    invoiceID,
		Amount:       amount,
		DisbursedOn:  time.Now().UTC(),
		RepaymentDue: repaymentDue,
		Status:       DrawdownPending,
	}
	if err := s.drawdowns.Save(ctx, d); err != nil {
		return nil, err
	}

	newUtilised := fac.UtilisedAmount + amount
	if err := s.facilities.UpdateUtilisation(ctx, facilityID, newUtilised); err != nil {
		return nil, fmt.Errorf("utilisation update failed: %w", err)
	}
	return d, nil
}

// RecordRepayment marks a drawdown as repaid and releases utilisation.
func (s *Service) RecordRepayment(
	ctx context.Context,
	drawdownID string,
	repaidOn time.Time,
) error {
	d, err := s.drawdowns.FindByID(ctx, drawdownID)
	if err != nil {
		return err
	}
	if d.Status == DrawdownRepaid {
		return ErrAlreadyRepaid
	}
	fac, err := s.facilities.FindByID(ctx, d.FacilityID)
	if err != nil {
		return err
	}
	if err := s.drawdowns.MarkRepaid(ctx, drawdownID, repaidOn); err != nil {
		return err
	}
	newUtilised := math.Max(0, fac.UtilisedAmount-d.Amount)
	return s.facilities.UpdateUtilisation(ctx, fac.ID, newUtilised)
}

// RouteFinancing runs the Intelligent Financing Router heuristic.
// Real implementation would apply Bayesian priors; here we encode the decision tree.
func (s *Service) RouteFinancing(_ context.Context, in RouterInput) RouterOutput {
	// TReDS preferred when anchor is on exchange and invoice is large
	if len(in.ExchangesListed) > 0 && in.InvoiceAmount >= 500_000 {
		rate := baseTReDSRate(in.RiskBand)
		return RouterOutput{
			RecommendedProduct: ProductTReDS,
			EstimatedRateBps:   rate,
			Rationale:          fmt.Sprintf("Anchor listed on %v; TReDS optimal for ≥₹5L invoices", in.ExchangesListed),
			Alternatives:       []ProductType{ProductReverseFactoring},
		}
	}
	// OCEN for smaller MSME suppliers with Udyam linkage
	if in.OCENEligible && in.InvoiceAmount < 500_000 {
		return RouterOutput{
			RecommendedProduct: ProductOCEN,
			EstimatedRateBps:   baseOCENRate(in.RiskBand),
			Rationale:          "Invoice <₹5L, OCEN-eligible supplier; CredAll OCEN route preferred",
			Alternatives:       []ProductType{ProductFactoring},
		}
	}
	// Default: reverse factoring
	return RouterOutput{
		RecommendedProduct: ProductReverseFactoring,
		EstimatedRateBps:   900,
		Rationale:          "Fallback: reverse factoring with anchor buyer programme",
		Alternatives:       []ProductType{ProductFactoring},
	}
}

func baseTReDSRate(band RiskBand) int {
	switch band {
	case RiskP90:
		return 650
	case RiskP50:
		return 800
	default:
		return 1050
	}
}

func baseOCENRate(band RiskBand) int {
	switch band {
	case RiskP90:
		return 750
	case RiskP50:
		return 950
	default:
		return 1200
	}
}
