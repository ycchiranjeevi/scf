package integration

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/ycchiranjeevi/scf/financing"
)

// ─── Financing Integration Suite ─────────────────────────────────────────────
//
// Exercises the FinancingService end-to-end: facility allocation, drawdowns,
// utilisation tracking, repayment, and the Intelligent Financing Router.

var _ = Describe("Financing Domain — Integration", func() {

	var (
		ctx      context.Context
		facRepo  *inMemFacilityRepo
		ddRepo   *inMemDrawdownRepo
		riskStub *stubRiskEvaluator
		svc      *financing.Service
	)

	BeforeEach(func() {
		ctx = context.Background()
		facRepo = newInMemFacilityRepo()
		ddRepo = newInMemDrawdownRepo()
		riskStub = &stubRiskEvaluator{band: financing.RiskP50, rateBps: 800}
		svc = financing.NewService(facRepo, ddRepo, riskStub)
	})

	// helper: build and allocate a standard facility
	allocate := func(id string, limit float64) *financing.Facility {
		now := time.Now().UTC()
		fac := &financing.Facility{
			ID:             id,
			SupplierGSTIN:  "36AAAPL1234F1Z5",
			AnchorBuyerGST: "27AABCU9603R1ZX",
			TotalLimit:     limit,
			ValidFrom:      now.AddDate(-1, 0, 0),
			ValidTo:        now.AddDate(1, 0, 0),
		}
		Expect(svc.AllocateFacility(ctx, fac)).To(Succeed())
		return fac
	}

	// ═══════════════════════════════════════════════════════════════════════
	Describe("AllocateFacility", func() {

		Context("with valid inputs and a responsive risk engine", func() {
			It("stores the facility with risk engine outputs applied", func() {
				riskStub.band = financing.RiskP90
				riskStub.rateBps = 650

				fac := &financing.Facility{
					ID:            "FAC-A1",
					SupplierGSTIN: "36AAAPL1234F1Z5",
					TotalLimit:    10_000_000,
					ValidFrom:     time.Now().UTC(),
					ValidTo:       time.Now().UTC().AddDate(1, 0, 0),
				}

				Expect(svc.AllocateFacility(ctx, fac)).To(Succeed())
				Expect(fac.RiskBand).To(Equal(financing.RiskP90))
				Expect(fac.AnnualRateBps).To(Equal(650))
				Expect(fac.Active).To(BeTrue())

				stored, err := facRepo.FindByID(ctx, "FAC-A1")
				Expect(err).NotTo(HaveOccurred())
				Expect(stored.TotalLimit).To(Equal(float64(10_000_000)))
			})
		})

		Context("when the limit is zero", func() {
			It("rejects with ErrInvalidDrawdown before calling the risk engine", func() {
				fac := &financing.Facility{
					ID:         "FAC-ZERO",
					TotalLimit: 0,
				}
				Expect(svc.AllocateFacility(ctx, fac)).To(MatchError(financing.ErrInvalidDrawdown))
			})
		})
	})

	// ═══════════════════════════════════════════════════════════════════════
	Describe("RequestDrawdown", func() {

		var fac *financing.Facility

		BeforeEach(func() {
			fac = allocate("FAC-D1", 5_000_000)
		})

		Context("when the drawdown is within facility limit", func() {
			It("creates a PENDING drawdown and increments utilisation", func() {
				repayDue := time.Now().UTC().AddDate(0, 0, 90)

				dd, err := svc.RequestDrawdown(ctx, "FAC-D1", "INV-001", 1_000_000, repayDue)
				Expect(err).NotTo(HaveOccurred())
				Expect(dd.Status).To(Equal(financing.DrawdownPending))
				Expect(dd.Amount).To(Equal(float64(1_000_000)))
				Expect(dd.FacilityID).To(Equal("FAC-D1"))

				// Facility utilisation must be updated
				stored, _ := facRepo.FindByID(ctx, "FAC-D1")
				Expect(stored.UtilisedAmount).To(Equal(float64(1_000_000)))
				Expect(stored.AvailableBalance()).To(Equal(float64(4_000_000)))
			})
		})

		Context("when multiple drawdowns cumulatively exhaust the limit", func() {
			It("blocks the third drawdown with ErrInsufficientBalance", func() {
				repayDue := time.Now().UTC().AddDate(0, 0, 90)

				_, err := svc.RequestDrawdown(ctx, "FAC-D1", "INV-001", 2_000_000, repayDue)
				Expect(err).NotTo(HaveOccurred())

				_, err = svc.RequestDrawdown(ctx, "FAC-D1", "INV-002", 2_000_000, repayDue)
				Expect(err).NotTo(HaveOccurred())

				// Only 1M left; request 1.5M
				_, err = svc.RequestDrawdown(ctx, "FAC-D1", "INV-003", 1_500_000, repayDue)
				Expect(err).To(MatchError(financing.ErrInsufficientBalance))

				// Utilisation must still show 4M (not corrupted)
				stored, _ := facRepo.FindByID(ctx, "FAC-D1")
				Expect(stored.UtilisedAmount).To(Equal(float64(4_000_000)))
			})
		})

		Context("when the facility is expired", func() {
			It("rejects the drawdown", func() {
				// Manually expire by direct repo write
				fac.ValidTo = time.Now().UTC().AddDate(0, 0, -1)
				Expect(facRepo.Save(ctx, fac)).To(Succeed())

				_, err := svc.RequestDrawdown(ctx, "FAC-D1", "INV-EXP", 500_000,
					time.Now().UTC().AddDate(0, 0, 30))
				Expect(err).To(MatchError(financing.ErrInvalidDrawdown))
			})
		})

		Context("when the facility does not exist", func() {
			It("returns ErrFacilityNotFound", func() {
				_, err := svc.RequestDrawdown(ctx, "GHOST-FAC", "INV-X", 100_000,
					time.Now().UTC().AddDate(0, 0, 30))
				Expect(err).To(MatchError(financing.ErrFacilityNotFound))
			})
		})
	})

	// ═══════════════════════════════════════════════════════════════════════
	Describe("RecordRepayment", func() {

		var (
			// fac *financing.Facility
			dd *financing.Drawdown
		)

		BeforeEach(func() {
			// fac = allocate("FAC-R1", 5_000_000)
			allocate("FAC-R1", 5_000_000)
			repayDue := time.Now().UTC().AddDate(0, 0, 90)

			var err error
			dd, err = svc.RequestDrawdown(ctx, "FAC-R1", "INV-REP", 2_000_000, repayDue)
			Expect(err).NotTo(HaveOccurred())
		})

		Context("when repayment is recorded for the first time", func() {
			It("marks the drawdown REPAID and releases utilisation", func() {
				repaidOn := time.Now().UTC()
				Expect(svc.RecordRepayment(ctx, dd.ID, repaidOn)).To(Succeed())

				storedDD, _ := ddRepo.FindByID(ctx, dd.ID)
				Expect(storedDD.Status).To(Equal(financing.DrawdownRepaid))
				Expect(storedDD.RepaidOn).NotTo(BeNil())

				// Utilisation should be back to zero
				storedFac, _ := facRepo.FindByID(ctx, "FAC-R1")
				Expect(storedFac.UtilisedAmount).To(BeNumerically("~", 0, 0.01))
			})
		})

		Context("when repayment is called a second time", func() {
			It("returns ErrAlreadyRepaid", func() {
				repaidOn := time.Now().UTC()
				Expect(svc.RecordRepayment(ctx, dd.ID, repaidOn)).To(Succeed())

				err := svc.RecordRepayment(ctx, dd.ID, repaidOn)
				Expect(err).To(MatchError(financing.ErrAlreadyRepaid))
			})
		})
	})

	// ═══════════════════════════════════════════════════════════════════════
	Describe("Intelligent Financing Router", func() {

		DescribeTable("product selection",
			func(input financing.RouterInput, wantProduct financing.ProductType, wantMaxBps int) {
				out := svc.RouteFinancing(ctx, input)

				Expect(out.RecommendedProduct).To(Equal(wantProduct))
				Expect(out.EstimatedRateBps).To(BeNumerically("<=", wantMaxBps))
				Expect(out.Rationale).NotTo(BeEmpty())
				Expect(out.Alternatives).NotTo(BeNil())
			},
			Entry(
				"large invoice, TReDS-listed anchor → TReDS P50",
				financing.RouterInput{
					InvoiceAmount:   2_000_000,
					ExchangesListed: []string{"RXIL"},
					RiskBand:        financing.RiskP50,
				},
				financing.ProductTReDS,
				850,
			),
			Entry(
				"large invoice, low-risk P90 anchor → TReDS at best rate",
				financing.RouterInput{
					InvoiceAmount:   1_000_000,
					ExchangesListed: []string{"M1XCHANGE", "RXIL"},
					RiskBand:        financing.RiskP90,
				},
				financing.ProductTReDS,
				700,
			),
			Entry(
				"small OCEN-eligible MSME → OCEN P90",
				financing.RouterInput{
					InvoiceAmount: 150_000,
					OCENEligible:  true,
					RiskBand:      financing.RiskP90,
				},
				financing.ProductOCEN,
				800,
			),
			Entry(
				"small OCEN-eligible P10 risk → OCEN at higher rate",
				financing.RouterInput{
					InvoiceAmount: 300_000,
					OCENEligible:  true,
					RiskBand:      financing.RiskP10,
				},
				financing.ProductOCEN,
				1300,
			),
			Entry(
				"no exchange listing, not OCEN eligible → reverse factoring",
				financing.RouterInput{
					InvoiceAmount: 400_000,
					RiskBand:      financing.RiskP50,
				},
				financing.ProductReverseFactoring,
				1000,
			),
		)
	})

	// ═══════════════════════════════════════════════════════════════════════
	Describe("Full SCF Workflow — Facility → Drawdown → Repayment", func() {

		It("completes the full financing lifecycle for one invoice", func() {
			By("Risk engine classifies supplier as P50, 800 bps")
			riskStub.band = financing.RiskP50
			riskStub.rateBps = 800

			By("Allocating a ₹50L facility for the supplier")
			fac := &financing.Facility{
				ID:             "FAC-FULL",
				SupplierGSTIN:  "36AAAPL1234F1Z5",
				AnchorBuyerGST: "27AABCU9603R1ZX",
				TotalLimit:     5_000_000,
				ValidFrom:      time.Now().UTC().AddDate(-1, 0, 0),
				ValidTo:        time.Now().UTC().AddDate(1, 0, 0),
			}
			Expect(svc.AllocateFacility(ctx, fac)).To(Succeed())
			Expect(fac.EffectiveRatePct()).To(BeNumerically("~", 8.0, 0.01))

			By("Routing the financing product for a ₹25L invoice on RXIL")
			route := svc.RouteFinancing(ctx, financing.RouterInput{
				SupplierGSTIN:   "36AAAPL1234F1Z5",
				AnchorGSTIN:     "27AABCU9603R1ZX",
				InvoiceAmount:   2_500_000,
				DaysToMaturity:  90,
				RiskBand:        financing.RiskP50,
				ExchangesListed: []string{"RXIL"},
			})
			Expect(route.RecommendedProduct).To(Equal(financing.ProductTReDS))

			By("Drawing ₹24L against the facility (96% of invoice)")
			repayDue := time.Now().UTC().AddDate(0, 0, 90)
			dd, err := svc.RequestDrawdown(ctx, "FAC-FULL", "INV-FULL", 2_400_000, repayDue)
			Expect(err).NotTo(HaveOccurred())
			Expect(dd.Status).To(Equal(financing.DrawdownPending))

			By("Verifying utilisation is correctly reflected")
			stored, _ := facRepo.FindByID(ctx, "FAC-FULL")
			Expect(stored.UtilisationPct()).To(BeNumerically("~", 48.0, 0.1))

			By("Computing accrued interest after 45 days")
			interest := dd.AccrueInterest(fac.EffectiveRatePct(), dd.DisbursedOn.AddDate(0, 0, 45))
			// 2.4M * 8% * 45/365 ≈ 23,671
			Expect(interest).To(BeNumerically("~", 23671, 10))

			By("Recording full repayment at maturity")
			Expect(svc.RecordRepayment(ctx, dd.ID, repayDue)).To(Succeed())

			By("Facility utilisation returns to zero after repayment")
			stored, _ = facRepo.FindByID(ctx, "FAC-FULL")
			Expect(stored.UtilisedAmount).To(BeNumerically("~", 0, 0.01))
			Expect(stored.AvailableBalance()).To(Equal(float64(5_000_000)))
		})
	})
})
