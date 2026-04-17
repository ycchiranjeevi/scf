// Package integration — in-memory repository stubs used exclusively
// for integration tests. They are NOT mocks; they have real state.
package integration

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/ycchiranjeevi/scf/financing"
	"github.com/ycchiranjeevi/scf/invoice"
)

// ─── In-Memory Invoice Repository ────────────────────────────────────────────

type inMemInvoiceRepo struct {
	mu      sync.RWMutex
	store   map[string]*invoice.Invoice
	byNum   map[string]string // invoiceNumber → ID
}

func newInMemInvoiceRepo() *inMemInvoiceRepo {
	return &inMemInvoiceRepo{
		store: make(map[string]*invoice.Invoice),
		byNum: make(map[string]string),
	}
}

func (r *inMemInvoiceRepo) Save(_ context.Context, inv *invoice.Invoice) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.store[inv.ID] = inv
	r.byNum[inv.InvoiceNumber] = inv.ID
	return nil
}

func (r *inMemInvoiceRepo) FindByID(_ context.Context, id string) (*invoice.Invoice, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	inv, ok := r.store[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", invoice.ErrInvoiceNotFound, id)
	}
	return inv, nil
}

func (r *inMemInvoiceRepo) FindByInvoiceNumber(_ context.Context, n string) (*invoice.Invoice, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok := r.byNum[n]
	if !ok {
		return nil, invoice.ErrInvoiceNotFound
	}
	return r.store[id], nil
}

func (r *inMemInvoiceRepo) FindBySupplier(_ context.Context, gstin string) ([]*invoice.Invoice, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var result []*invoice.Invoice
	for _, inv := range r.store {
		if inv.SupplierGSTIN == gstin {
			result = append(result, inv)
		}
	}
	return result, nil
}

func (r *inMemInvoiceRepo) UpdateStatus(_ context.Context, id string, status invoice.Status) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	inv, ok := r.store[id]
	if !ok {
		return fmt.Errorf("%w: %s", invoice.ErrInvoiceNotFound, id)
	}
	inv.Status = status
	return nil
}

func (r *inMemInvoiceRepo) Delete(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	inv, ok := r.store[id]
	if !ok {
		return fmt.Errorf("%w: %s", invoice.ErrInvoiceNotFound, id)
	}
	delete(r.byNum, inv.InvoiceNumber)
	delete(r.store, id)
	return nil
}

// ─── Stub GST Validator ───────────────────────────────────────────────────────

// stubGSTValidator always returns valid=true — simulates GSTN API success.
type stubGSTValidator struct{}

func (s *stubGSTValidator) Validate(_ context.Context, gstin string) (bool, error) {
	return len(gstin) == 15, nil
}

// ─── In-Memory Facility Repository ───────────────────────────────────────────

type inMemFacilityRepo struct {
	mu    sync.RWMutex
	store map[string]*financing.Facility
}

func newInMemFacilityRepo() *inMemFacilityRepo {
	return &inMemFacilityRepo{store: make(map[string]*financing.Facility)}
}

func (r *inMemFacilityRepo) Save(_ context.Context, f *financing.Facility) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.store[f.ID] = f
	return nil
}

func (r *inMemFacilityRepo) FindByID(_ context.Context, id string) (*financing.Facility, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	f, ok := r.store[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", financing.ErrFacilityNotFound, id)
	}
	return f, nil
}

func (r *inMemFacilityRepo) FindBySupplier(_ context.Context, gstin string) ([]*financing.Facility, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var result []*financing.Facility
	for _, f := range r.store {
		if f.SupplierGSTIN == gstin {
			result = append(result, f)
		}
	}
	return result, nil
}

func (r *inMemFacilityRepo) UpdateUtilisation(_ context.Context, id string, newUtilised float64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, ok := r.store[id]
	if !ok {
		return fmt.Errorf("%w: %s", financing.ErrFacilityNotFound, id)
	}
	f.UtilisedAmount = newUtilised
	return nil
}

// ─── In-Memory Drawdown Repository ───────────────────────────────────────────

type inMemDrawdownRepo struct {
	mu    sync.RWMutex
	store map[string]*financing.Drawdown
}

func newInMemDrawdownRepo() *inMemDrawdownRepo {
	return &inMemDrawdownRepo{store: make(map[string]*financing.Drawdown)}
}

func (r *inMemDrawdownRepo) Save(_ context.Context, d *financing.Drawdown) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if d.ID == "" {
		d.ID = fmt.Sprintf("DD-%d", len(r.store)+1)
	}
	r.store[d.ID] = d
	return nil
}

func (r *inMemDrawdownRepo) FindByID(_ context.Context, id string) (*financing.Drawdown, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.store[id]
	if !ok {
		return nil, fmt.Errorf("drawdown not found: %s", id)
	}
	return d, nil
}

func (r *inMemDrawdownRepo) FindByFacility(_ context.Context, facilityID string) ([]*financing.Drawdown, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var result []*financing.Drawdown
	for _, d := range r.store {
		if d.FacilityID == facilityID {
			result = append(result, d)
		}
	}
	return result, nil
}

func (r *inMemDrawdownRepo) MarkRepaid(_ context.Context, id string, repaidOn time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.store[id]
	if !ok {
		return fmt.Errorf("drawdown not found: %s", id)
	}
	d.Status = financing.DrawdownRepaid
	d.RepaidOn = &repaidOn
	return nil
}

// ─── Stub Risk Evaluator ──────────────────────────────────────────────────────

type stubRiskEvaluator struct {
	band    financing.RiskBand
	rateBps int
}

func (s *stubRiskEvaluator) EvaluateRisk(_ context.Context, _ string) (financing.RiskBand, int, error) {
	return s.band, s.rateBps, nil
}
