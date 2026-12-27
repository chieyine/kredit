package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kredit/internal/credit"
	"kredit/internal/documents"
)

func TestOnlyAScannedInvoiceGoesForward(t *testing.T) {
	store := documents.NewStore(documents.NewMemoryObjectStore())
	s := &Server{runtime: &Runtime{Documents: store}}
	body := "%PDF-1.4\nsynthetic invoice\n%%EOF"
	add := func() documents.Document {
		t.Helper()
		doc, err := store.Add(context.Background(), "org", "seller", "credit_invoice", "invoice.pdf", "application/pdf", "financial", int64(len(body)), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	check := func(sale credit.CreditRequest, code string) {
		t.Helper()
		w := httptest.NewRecorder()
		ok := s.requireScannedInvoice(w, httptest.NewRequest(http.MethodPost, "/", nil), sale, "seller")
		if ok != (code == "") || !strings.Contains(w.Body.String(), code) {
			t.Fatalf("want %q, got ok=%v body=%s", code, ok, w.Body)
		}
	}
	sale := func(doc documents.Document) credit.CreditRequest {
		return credit.CreditRequest{SupplierOrganizationID: "org", InvoiceDocumentID: doc.ID, InvoiceDocumentHash: doc.SHA256}
	}

	check(credit.CreditRequest{SupplierOrganizationID: "org"}, "")
	doc := add()
	check(sale(doc), "invoice_scan_pending")
	if _, err := store.CompleteScan(doc.ID, documents.ScanClean); err != nil {
		t.Fatal(err)
	}
	check(sale(doc), "")
	changed := sale(doc)
	changed.InvoiceDocumentHash = "another file"
	check(changed, "invoice_rejected")
	bad := add()
	if _, err := store.CompleteScan(bad.ID, documents.ScanRejected); err != nil {
		t.Fatal(err)
	}
	check(sale(bad), "invoice_rejected")
	check(credit.CreditRequest{SupplierOrganizationID: "org", InvoiceDocumentID: "missing"}, "invoice_unavailable")
}
