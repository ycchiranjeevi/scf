package integration

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/ycchiranjeevi/scf/financing"
	"github.com/ycchiranjeevi/scf/invoice"
)

// ─── Cross-Domain Integration: Invoice ↔ Financing ───────────────────────────
//
// These specs simulate the real LedgerNexa workflow where an invoice
// progresses through TReDS and triggers financing drawdowns.
// Both services operate on separate in-memory stores, wired together
// by the test, mirroring how they'd be connected via application layer events.

var _ = Describe("Cross-Domain — Invoice ↔ Financing Integration", func() {

	var (
		ctx      context.Context
		invRepo  *inMemInvoiceRepo
		facRepo  *inMemFacilityRepo
		ddRepo   *inMemDrawdownRepo
		gst      *stubGSTValidator
		risk     *stubRiskEvaluator
		invSvc   *invoice.Service
		finSvc   *financing.Service
	)

	BeforeEach(func() {
		ctx = context.Background()

		invRepo = newInMemInvoiceRepo()
		facRepo = newInMemFacilityRepo()
		ddRepo = newInMemDrawdownRepo()
		gst = &stubGSTValidator{}
		risk = &stubRiskEvaluator{band: financing.RiskP50, rateBps: 800}

		invSvc = invoice.NewService(invRepo, gst)
		finSvc = financing.NewService(facRepo, ddRepo, risk)
	})

	// ═══════════════════════════════════════════════════════════════════════
	Describe("TReDS Workflow: Invoice Listed → Accepted → Discounted → Drawdown", func() {

		It("links a discounted invoice to a financing drawdown correctly", func() {
			now := time.Now().UTC()

			By("Supplier uploads three invoices to LedgerNexa")
			invoices := []*invoice.Invoice{}
			for i := 1; i <= 3; i++ {
				inv := &invoice.Invoice{
					ID:            fmt.Sprintf("INV-T%d", i),
					InvoiceNumber: fmt.Sprintf("GST/TReDS/%03d", i),
					SupplierGSTIN: "36AAAPL1234F1Z5",
					BuyerGSTIN:    "27AABCU9603R1ZX",
					Amount:        float64(i) * 1_000_000,
					IssueDate:     now,
					DueDate:       now.AddDate(0, 0, 90),
				}
				Expect(invSvc.CreateInvoice(ctx, inv)).To(Succeed())
				invoices = append(invoices, inv)
			}

			By("All three invoices are submitted to RXIL")
			for _, inv := range invoices {
				Expect(invSvc.SubmitToExchange(ctx, inv.ID, invoice.ExchangeRXIL)).To(Succeed())
			}

			By("Verifying all invoices are now SUBMITTED")
			supplierInvs, err := invSvc.GetSupplierInvoices(ctx, "36AAAPL1234F1Z5")
			Expect(err).NotTo(HaveOccurred())
			for _, inv := range supplierInvs {
				Expect(inv.Status).To(Equal(invoice.StatusSubmitted))
			}

			By("Anchor buyer accepts the second invoice (₹20L)")
			Expect(invRepo.UpdateStatus(ctx, "INV-T2", invoice.StatusAccepted)).To(Succeed())

			By("Financing facility is allocated for the supplier (₹50L limit)")
			fac := &financing.Facility{
				ID:             "FAC-TREDS",
				SupplierGSTIN:  "36AAAPL1234F1Z5",
				AnchorBuyerGST: "27AABCU9603R1ZX",
				TotalLimit:     5_000_000,
				ValidFrom:      now.AddDate(-1, 0, 0),
				ValidTo:        now.AddDate(1, 0, 0),
			}
			Expect(finSvc.AllocateFacility(ctx, fac)).To(Succeed())

			By("Router confirms TReDS is the right product for ₹20L invoice")
			route := finSvc.RouteFinancing(ctx, financing.RouterInput{
				SupplierGSTIN:   "36AAAPL1234F1Z5",
				InvoiceAmount:   2_000_000,
				ExchangesListed: []string{"RXIL"},
				RiskBand:        financing.RiskP50,
			})
			Expect(route.RecommendedProduct).To(Equal(financing.ProductTReDS))

			By("Financer discounts the accepted invoice at 8% pa")
			Expect(invSvc.ApplyDiscount(ctx, "INV-T2", "KOTAK-SCF-01", 8.0)).To(Succeed())

			By("Application layer triggers drawdown for the discounted invoice")
			acceptedInv, _ := invSvc.GetInvoice(ctx, "INV-T2")
			pv := acceptedInv.DiscountedValue(8.0, now)
			// PV of ₹20L at 8% for 90 days ≈ ₹19.62L
			Expect(pv).To(BeNumerically("~", 1_961_748, 500))

			repayDue := acceptedInv.DueDate
			dd, err := finSvc.RequestDrawdown(ctx, fac.ID, "INV-T2", pv, repayDue)
			Expect(err).NotTo(HaveOccurred())
			Expect(dd.Amount).To(BeNumerically("~", pv, 1))

			By("Utilisation reflects the drawdown")
			storedFac, _ := facRepo.FindByID(ctx, fac.ID)
			Expect(storedFac.UtilisedAmount).To(BeNumerically("~", pv, 1))

			By("On due date, anchor settles. Invoice marked PAID")
			Expect(invRepo.UpdateStatus(ctx, "INV-T2", invoice.StatusPaid)).To(Succeed())

			By("Repayment is recorded, releasing the credit line")
			Expect(finSvc.RecordRepayment(ctx, dd.ID, repayDue)).To(Succeed())
			storedFac, _ = facRepo.FindByID(ctx, fac.ID)
			Expect(storedFac.UtilisedAmount).To(BeNumerically("~", 0, 0.01))

			By("Final verification: all states are consistent")
			finalInv, _ := invSvc.GetInvoice(ctx, "INV-T2")
			Expect(finalInv.Status).To(Equal(invoice.StatusPaid))
			Expect(finalInv.FinancerID).To(Equal("KOTAK-SCF-01"))
		})
	})

	// ═══════════════════════════════════════════════════════════════════════
	Describe("OCEN Workflow: Small Supplier with Udyam Registration", func() {

		It("routes a small invoice through OCEN and completes the cycle", func() {
			now := time.Now().UTC()

			By("Small supplier (Udyam-registered) uploads ₹3L invoice")
			inv := &invoice.Invoice{
				ID:            "INV-OCEN-1",
				InvoiceNumber: "GST/OCEN/001",
				SupplierGSTIN: "36BBBPL5678G2H6",
				BuyerGSTIN:    "27AABCU9603R1ZX",
				Amount:        300_000,
				IssueDate:     now,
				DueDate:       now.AddDate(0, 0, 60),
				UdyamNumber:   "UDYAM-TS-12-0001234",
			}
			Expect(invSvc.CreateInvoice(ctx, inv)).To(Succeed())

			By("Router picks OCEN for small Udyam-linked supplier")
			route := finSvc.RouteFinancing(ctx, financing.RouterInput{
				SupplierGSTIN: inv.SupplierGSTIN,
				InvoiceAmount: inv.Amount,
				OCENEligible:  true,
				RiskBand:      financing.RiskP90,
			})
			Expect(route.RecommendedProduct).To(Equal(financing.ProductOCEN))
			Expect(route.EstimatedRateBps).To(BeNumerically("<=", 800))

			By("OCEN facility allocated for the small supplier")
			risk.band = financing.RiskP90
			risk.rateBps = 750
			fac := &financing.Facility{
				ID:             "FAC-OCEN",
				SupplierGSTIN:  inv.SupplierGSTIN,
				AnchorBuyerGST: inv.BuyerGSTIN,
				TotalLimit:     1_000_000,
				ProductType:    financing.ProductOCEN,
				ValidFrom:      now.AddDate(-1, 0, 0),
				ValidTo:        now.AddDate(1, 0, 0),
			}
			Expect(finSvc.AllocateFacility(ctx, fac)).To(Succeed())
			Expect(fac.AnnualRateBps).To(Equal(750))

			By("Drawdown issued for 95% of invoice value")
			drawdownAmt := inv.Amount * 0.95
			dd, err := finSvc.RequestDrawdown(ctx, fac.ID, inv.ID, drawdownAmt, inv.DueDate)
			Expect(err).NotTo(HaveOccurred())

			By("Accrued interest after 60 days should be ~₹3,514")
			interest := dd.AccrueInterest(fac.EffectiveRatePct(), dd.DisbursedOn.AddDate(0, 0, 60))
			// 285,000 * 7.5% * 60/365 ≈ 3,513.70
			Expect(interest).To(BeNumerically("~", 3514, 20))

			By("Supplier repays; facility fully restored")
			Expect(finSvc.RecordRepayment(ctx, dd.ID, inv.DueDate)).To(Succeed())
			storedFac, _ := facRepo.FindByID(ctx, fac.ID)
			Expect(storedFac.AvailableBalance()).To(Equal(float64(1_000_000)))
		})
	})

	// ═══════════════════════════════════════════════════════════════════════
	Describe("Concurrent Drawdowns — Utilisation Integrity", func() {

		It("correctly tracks utilisation across multiple sequential drawdowns", func() {
			now := time.Now().UTC()
			fac := &financing.Facility{
				ID:            "FAC-MULTI",
				SupplierGSTIN: "36AAAPL1234F1Z5",
				TotalLimit:    10_000_000,
				ValidFrom:     now.AddDate(-1, 0, 0),
				ValidTo:       now.AddDate(1, 0, 0),
			}
			Expect(finSvc.AllocateFacility(ctx, fac)).To(Succeed())

			repayDue := now.AddDate(0, 0, 90)
			drawdownAmounts := []float64{1_000_000, 2_500_000, 1_750_000}
			expectedUtilisation := 0.0
			drawdownIDs := []string{}

			for i, amt := range drawdownAmounts {
				dd, err := finSvc.RequestDrawdown(ctx, fac.ID,
					fmt.Sprintf("INV-MULTI-%d", i+1), amt, repayDue)
				Expect(err).NotTo(HaveOccurred())
				expectedUtilisation += amt
				drawdownIDs = append(drawdownIDs, dd.ID)

				storedFac, _ := facRepo.FindByID(ctx, fac.ID)
				Expect(storedFac.UtilisedAmount).To(Equal(expectedUtilisation),
					"Utilisation mismatch after drawdown %d", i+1)
			}

			By("Total utilised = ₹52.5L, available = ₹47.5L")
			storedFac, _ := facRepo.FindByID(ctx, fac.ID)
			Expect(storedFac.UtilisedAmount).To(Equal(float64(5_250_000)))
			Expect(storedFac.AvailableBalance()).To(Equal(float64(4_750_000)))
			Expect(storedFac.UtilisationPct()).To(Equal(52.5))

			By("Repaying all drawdowns restores the full limit")
			for _, id := range drawdownIDs {
				Expect(finSvc.RecordRepayment(ctx, id, repayDue)).To(Succeed())
			}
			storedFac, _ = facRepo.FindByID(ctx, fac.ID)
			Expect(storedFac.UtilisedAmount).To(BeNumerically("~", 0, 0.01))
		})
	})
})
