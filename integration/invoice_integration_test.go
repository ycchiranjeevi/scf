package integration

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/ycchiranjeevi/scf/invoice"
)

// ─── Invoice Integration Suite ────────────────────────────────────────────────
//
// These specs exercise the InvoiceService end-to-end using real in-memory
// repositories (no mocks). They verify that state transitions, persistence,
// and cross-aggregate rules all work together correctly.

var _ = Describe("Invoice Domain — Integration", func() {

	var (
		ctx  context.Context
		repo *inMemInvoiceRepo
		gst  *stubGSTValidator
		svc  *invoice.Service
	)

	// ── Shared setup: fresh state before every It ──────────────────────────
	BeforeEach(func() {
		ctx = context.Background()
		repo = newInMemInvoiceRepo()
		gst = &stubGSTValidator{}
		svc = invoice.NewService(repo, gst)
	})

	// ── Helper: build a valid invoice for the Telangana supplier ──────────
	newInv := func(id, num string) *invoice.Invoice {
		now := time.Now().UTC()
		return &invoice.Invoice{
			ID:            id,
			InvoiceNumber: num,
			SupplierGSTIN: "36AAAPL1234F1Z5",
			BuyerGSTIN:    "27AABCU9603R1ZX",
			Amount:        2_500_000,
			IssueDate:     now,
			DueDate:       now.AddDate(0, 0, 90),
		}
	}

	// ═══════════════════════════════════════════════════════════════════════
	Describe("CreateInvoice", func() {

		Context("when all inputs are valid", func() {
			It("persists the invoice in DRAFT status", func() {
				inv := newInv("INV-001", "GST/2024/001")

				Expect(svc.CreateInvoice(ctx, inv)).To(Succeed())

				stored, err := svc.GetInvoice(ctx, "INV-001")
				Expect(err).NotTo(HaveOccurred())
				Expect(stored.Status).To(Equal(invoice.StatusDraft))
				Expect(stored.GSTValidated).To(BeTrue())
			})
		})

		Context("when the same invoice number is submitted twice", func() {
			It("rejects the duplicate with ErrDuplicateInvoice", func() {
				inv := newInv("INV-001", "GST/2024/001")
				Expect(svc.CreateInvoice(ctx, inv)).To(Succeed())

				dup := newInv("INV-002", "GST/2024/001") // same InvoiceNumber
				err := svc.CreateInvoice(ctx, dup)
				Expect(err).To(MatchError(ContainSubstring("duplicate invoice")))
				Expect(err).To(MatchError(invoice.ErrDuplicateInvoice))
			})
		})

		Context("when the invoice amount is negative", func() {
			It("returns ErrInvalidInvoice before touching the repository", func() {
				inv := newInv("INV-BAD", "GST/2024/BAD")
				inv.Amount = -1

				err := svc.CreateInvoice(ctx, inv)
				Expect(err).To(MatchError(invoice.ErrInvalidInvoice))

				// Confirm nothing was persisted
				_, fetchErr := svc.GetInvoice(ctx, "INV-BAD")
				Expect(fetchErr).To(MatchError(invoice.ErrInvoiceNotFound))
			})
		})

		Context("when the supplier GSTIN is malformed", func() {
			It("rejects the invoice", func() {
				inv := newInv("INV-003", "GST/2024/003")
				inv.SupplierGSTIN = "BADGSTIN"

				Expect(svc.CreateInvoice(ctx, inv)).To(MatchError(invoice.ErrInvalidInvoice))
			})
		})
	})

	// ═══════════════════════════════════════════════════════════════════════
	Describe("SubmitToExchange", func() {

		var inv *invoice.Invoice

		BeforeEach(func() {
			inv = newInv("INV-010", "GST/2024/010")
			Expect(svc.CreateInvoice(ctx, inv)).To(Succeed())
		})

		Context("when the invoice is in DRAFT", func() {
			It("transitions to SUBMITTED and records the exchange", func() {
				Expect(svc.SubmitToExchange(ctx, "INV-010", invoice.ExchangeRXIL)).To(Succeed())

				stored, _ := svc.GetInvoice(ctx, "INV-010")
				Expect(stored.Status).To(Equal(invoice.StatusSubmitted))
				Expect(stored.Exchange).To(Equal(invoice.ExchangeRXIL))
			})
		})

		Context("when the invoice has already been submitted", func() {
			It("returns ErrInvalidStatusTrans", func() {
				Expect(svc.SubmitToExchange(ctx, "INV-010", invoice.ExchangeRXIL)).To(Succeed())

				// Second submission must fail
				err := svc.SubmitToExchange(ctx, "INV-010", invoice.ExchangeM1)
				Expect(err).To(MatchError(invoice.ErrInvalidStatusTrans))
			})
		})

		Context("when the invoice ID does not exist", func() {
			It("returns ErrInvoiceNotFound", func() {
				err := svc.SubmitToExchange(ctx, "GHOST-ID", invoice.ExchangeRXIL)
				Expect(err).To(MatchError(invoice.ErrInvoiceNotFound))
			})
		})
	})

	// ═══════════════════════════════════════════════════════════════════════
	Describe("ApplyDiscount", func() {

		var inv *invoice.Invoice

		BeforeEach(func() {
			inv = newInv("INV-020", "GST/2024/020")
			Expect(svc.CreateInvoice(ctx, inv)).To(Succeed())
			Expect(svc.SubmitToExchange(ctx, "INV-020", invoice.ExchangeRXIL)).To(Succeed())
		})

		// Buyer acceptance required before discount — simulate via repo directly
		JustBeforeEach(func() {
			Expect(repo.UpdateStatus(ctx, "INV-020", invoice.StatusAccepted)).To(Succeed())
		})

		Context("when the invoice is ACCEPTED", func() {
			It("transitions to DISCOUNTED and records financer details", func() {
				Expect(svc.ApplyDiscount(ctx, "INV-020", "HDFC-SCF-001", 7.75)).To(Succeed())

				stored, _ := svc.GetInvoice(ctx, "INV-020")
				Expect(stored.Status).To(Equal(invoice.StatusDiscounted))
				Expect(stored.FinancerID).To(Equal("HDFC-SCF-001"))
				Expect(stored.DiscountRate).To(BeNumerically("~", 7.75, 0.001))
			})
		})

		Context("when discount is applied a second time", func() {
			It("returns ErrAlreadyDiscounted", func() {
				Expect(svc.ApplyDiscount(ctx, "INV-020", "HDFC-SCF-001", 7.75)).To(Succeed())

				err := svc.ApplyDiscount(ctx, "INV-020", "ICICI-SCF-002", 8.0)
				Expect(err).To(MatchError(invoice.ErrAlreadyDiscounted))
			})
		})
	})

	// ═══════════════════════════════════════════════════════════════════════
	Describe("Full Invoice Lifecycle", func() {

		It("walks an invoice through every valid status in sequence", func() {
			inv := newInv("INV-LIFE", "GST/2024/LIFECYCLE")

			By("Creating the invoice in DRAFT")
			Expect(svc.CreateInvoice(ctx, inv)).To(Succeed())
			Expect(inv.Status).To(Equal(invoice.StatusDraft))

			By("Submitting to RXIL exchange")
			Expect(svc.SubmitToExchange(ctx, "INV-LIFE", invoice.ExchangeRXIL)).To(Succeed())
			stored, _ := svc.GetInvoice(ctx, "INV-LIFE")
			Expect(stored.Status).To(Equal(invoice.StatusSubmitted))

			By("Anchor buyer accepting (direct repo call simulates buyer API)")
			Expect(repo.UpdateStatus(ctx, "INV-LIFE", invoice.StatusAccepted)).To(Succeed())

			By("Financer discounting at 8.25% pa")
			Expect(svc.ApplyDiscount(ctx, "INV-LIFE", "AXIS-SCF-009", 8.25)).To(Succeed())
			stored, _ = svc.GetInvoice(ctx, "INV-LIFE")
			Expect(stored.Status).To(Equal(invoice.StatusDiscounted))

			By("Anchor buyer marking invoice PAID")
			Expect(repo.UpdateStatus(ctx, "INV-LIFE", invoice.StatusPaid)).To(Succeed())
			stored, _ = svc.GetInvoice(ctx, "INV-LIFE")
			Expect(stored.Status).To(Equal(invoice.StatusPaid))

			By("Verifying final state")
			Expect(stored.FinancerID).To(Equal("AXIS-SCF-009"))
			Expect(stored.Exchange).To(Equal(invoice.ExchangeRXIL))
			Expect(stored.GSTValidated).To(BeTrue())
		})
	})

	// ═══════════════════════════════════════════════════════════════════════
	Describe("GetSupplierInvoices", func() {

		BeforeEach(func() {
			for i, num := range []string{"GST/S/001", "GST/S/002", "GST/S/003"} {
				inv := newInv(
					fmt.Sprintf("INV-S-%d", i),
					num,
				)
				Expect(svc.CreateInvoice(ctx, inv)).To(Succeed())
			}
			// One invoice from a different supplier
			other := newInv("INV-OTHER", "GST/O/001")
			other.SupplierGSTIN = "27ZZZZZ9999A1Z1"
			other.BuyerGSTIN = "36AAAPL1234F1Z5"
			Expect(repo.Save(ctx, other)).To(Succeed()) // bypass GST check
		})

		It("returns only the invoices belonging to the queried supplier", func() {
			invoices, err := svc.GetSupplierInvoices(ctx, "36AAAPL1234F1Z5")
			Expect(err).NotTo(HaveOccurred())
			Expect(invoices).To(HaveLen(3))
			for _, inv := range invoices {
				Expect(inv.SupplierGSTIN).To(Equal("36AAAPL1234F1Z5"))
			}
		})

		It("returns empty slice for an unknown supplier", func() {
			invoices, err := svc.GetSupplierInvoices(ctx, "99ZZZZZ0000Z1ZZ")
			Expect(err).NotTo(HaveOccurred())
			Expect(invoices).To(BeEmpty())
		})
	})
})
