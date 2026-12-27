package agreementdocs

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"time"

	"kredit/internal/credit"
	"kredit/internal/ledger"
	"kredit/internal/schedules"
	"kredit/internal/tradelines"
)

// DocumentData is the complete, non-authoritative printable projection of an
// activated agreement. The canonical agreement JSON and its stored digest
// remain the source of truth.
type DocumentData struct {
	FeeDisclosure string
	View          credit.View
	Schedule      schedules.Schedule
	Items         []schedules.Item
}

// SupplierName and BuyerName are display names only. When either is empty the
// document falls back to the party's identifier, which the hash does cover.
type DrawdownDocumentData struct {
	FeeDisclosure string
	SupplierName  string
	BuyerName     string
	Line          tradelines.TradeLine
	Drawdown      tradelines.Drawdown
}

func RenderDrawdownHTML(data DrawdownDocumentData) ([]byte, error) {
	if !tradelines.VerifyAgreementHash(data.Drawdown, data.Line) {
		return nil, errors.New("drawdown agreement hash does not match its immutable terms")
	}
	data.FeeDisclosure = tradelines.DrawdownFeeDisclosure(data.Drawdown, data.Line)
	var output bytes.Buffer
	if err := drawdownDocumentTemplate.Execute(&output, data); err != nil {
		return nil, fmt.Errorf("render drawdown agreement document: %w", err)
	}
	return output.Bytes(), nil
}

func RenderHTML(data DocumentData) ([]byte, error) {
	if data.View.Obligation == nil || data.View.Acceptance == nil || data.View.Release == nil || data.View.Mandate == nil {
		return nil, errors.New("agreement document is available only after activation evidence exists")
	}
	if len(data.View.Agreement.CanonicalJSON) == 0 || data.View.Agreement.DocumentHash == "" {
		return nil, errors.New("canonical agreement evidence is incomplete")
	}
	digest := sha256.Sum256(data.View.Agreement.CanonicalJSON)
	if hex.EncodeToString(digest[:]) != data.View.Agreement.DocumentHash {
		return nil, errors.New("canonical agreement hash does not match stored evidence")
	}
	// Print accepted terms from the bytes whose hash was verified, rather than
	// from the mutable request projection beside those bytes.
	var terms struct {
		credit.CreditRequest
		TermsVersion      string `json:"terms_version"`
		PrivacyVersion    string `json:"privacy_version"`
		BaseFeeDisclosure string `json:"base_fee_disclosure"`
	}
	if err := json.Unmarshal(data.View.Agreement.CanonicalJSON, &terms); err != nil {
		return nil, errors.New("canonical agreement terms cannot be read")
	}
	if terms.PrincipalKobo <= 0 || terms.Currency != "NGN" || terms.SupplierLegalName == "" || terms.BuyerLegalName == "" || terms.DueDate == "" || terms.TermsVersion == "" || terms.PrivacyVersion == "" {
		return nil, errors.New("canonical agreement terms are incomplete")
	}
	terms.ID = data.View.Request.ID
	data.View.Request = terms.CreditRequest
	data.View.Agreement.TermsVersion = terms.TermsVersion
	data.View.Agreement.PrivacyVersion = terms.PrivacyVersion
	data.FeeDisclosure = terms.BaseFeeDisclosure
	var output bytes.Buffer
	if err := documentTemplate.Execute(&output, data); err != nil {
		return nil, fmt.Errorf("render agreement document: %w", err)
	}
	return output.Bytes(), nil
}

// The printable agreements are served from the API origin, whose default
// Content-Security-Policy forbids inline styles and scripts. Each document
// therefore carries its own policy that allows exactly these three blocks by
// hash, so the page is styled and its print button works without loosening
// the policy for anything else.
const (
	documentStyle = `body{font:15px/1.6 -apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;color:#14161b;background:#fffefb;max-width:850px;margin:40px auto;padding:0 24px;-webkit-font-smoothing:antialiased}h1{font-family:Georgia,'Times New Roman',serif;font-size:2.1rem;font-weight:500;letter-spacing:-.02em;line-height:1.15;margin:0 0 1.4rem;padding-top:1.3rem;border-top:3px solid #cc4a22}h2{margin:2.4rem 0 .9rem;padding-bottom:.5rem;border-bottom:1px solid #dad6cc;font-size:.76rem;font-weight:600;letter-spacing:.14em;text-transform:uppercase;color:#56544f}dl{display:grid;grid-template-columns:minmax(150px,1fr) 2fr;gap:.55rem 1.25rem}dt{font-weight:600;color:#56544f}dd{margin:0;color:#14161b}table{width:100%;border-collapse:collapse}th,td{text-align:left;border-bottom:1px solid #dad6cc;padding:.6rem .5rem}th{font-size:.72rem;font-weight:600;letter-spacing:.12em;text-transform:uppercase;color:#56544f}.hash{overflow-wrap:anywhere;font-family:ui-monospace,monospace;font-size:.84rem;color:#56544f}.notice{background:#f1ede4;border-left:2px solid #cc4a22;padding:1rem 1.15rem;color:#56544f}.no-print{font:inherit;font-size:.86rem;font-weight:600;padding:.7rem 1.1rem;border:1px solid #14161b;background:transparent;color:#14161b;cursor:pointer;margin-bottom:1.5rem}a{color:#1f3473}@media print{body{margin:0;background:#fff}.no-print{display:none}h1{-webkit-print-color-adjust:exact;print-color-adjust:exact}}`
	drawdownStyle = `body{font:15px/1.6 -apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;color:#14161b;background:#fffefb;max-width:850px;margin:40px auto;padding:0 24px;-webkit-font-smoothing:antialiased}h1{font-family:Georgia,'Times New Roman',serif;font-size:2.1rem;font-weight:500;letter-spacing:-.02em;line-height:1.15;margin:0 0 1.4rem;padding-top:1.3rem;border-top:3px solid #cc4a22}h2{margin:2.4rem 0 .9rem;padding-bottom:.5rem;border-bottom:1px solid #dad6cc;font-size:.76rem;font-weight:600;letter-spacing:.14em;text-transform:uppercase;color:#56544f}dl{display:grid;grid-template-columns:minmax(170px,1fr) 2fr;gap:.55rem 1.25rem}dt{font-weight:600;color:#56544f}dd{margin:0;color:#14161b}.hash{overflow-wrap:anywhere;font-family:ui-monospace,monospace;font-size:.84rem;color:#56544f}.notice{background:#f1ede4;border-left:2px solid #cc4a22;padding:1rem 1.15rem;color:#56544f}.no-print{font:inherit;font-size:.86rem;font-weight:600;padding:.7rem 1.1rem;border:1px solid #14161b;background:transparent;color:#14161b;cursor:pointer;margin-bottom:1.5rem}a{color:#1f3473}@media print{body{margin:0;background:#fff}.no-print{display:none}h1{-webkit-print-color-adjust:exact;print-color-adjust:exact}}`
	printScript   = `document.querySelector('.no-print').addEventListener('click',function(){window.print()})`
)

// ContentSecurityPolicy is the policy an agreement document response must be
// sent with. It permits nothing beyond the document's own style and script.
var ContentSecurityPolicy = "default-src 'none'; style-src " + cspHash(documentStyle) + " " + cspHash(drawdownStyle) + "; script-src " + cspHash(printScript) + "; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

func cspHash(content string) string {
	digest := sha256.Sum256([]byte(content))
	return "'sha256-" + base64.StdEncoding.EncodeToString(digest[:]) + "'"
}

var documentTemplate = template.Must(template.New("agreement").Funcs(template.FuncMap{
	"money": func(value any) string {
		var kobo int64
		switch typed := value.(type) {
		case int64:
			kobo = typed
		case ledger.Money:
			kobo = int64(typed)
		default:
			return "Amount unavailable"
		}
		sign := ""
		if kobo < 0 {
			sign = "-"
			kobo = -kobo
		}
		return fmt.Sprintf("%sNGN %d.%02d", sign, uint64(kobo)/100, uint64(kobo)%100)
	},
	"dateTime": func(value time.Time) string {
		if value.IsZero() {
			return "Not recorded"
		}
		return value.In(lagosLocation()).Format("02 Jan 2006, 15:04 MST")
	},
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Kredit agreement {{.View.Request.ID}}</title>
<style>` + documentStyle + `</style></head><body>
<button class="no-print" type="button">Print or save as PDF</button>
<h1>Kredit trade-credit agreement</h1><p class="notice">This document is a printable representation. The immutable canonical agreement identified by the cryptographic hash below remains authoritative.</p>
<h2>Parties and terms</h2><dl>
<dt>Transaction reference</dt><dd>{{.View.Request.ID}}</dd><dt>Supplier</dt><dd>{{.View.Request.SupplierLegalName}}</dd><dt>Buyer</dt><dd>{{.View.Request.BuyerLegalName}}</dd>
<dt>Principal</dt><dd>{{money .View.Request.PrincipalKobo}}</dd><dt>Goods or services</dt><dd>{{.View.Request.GoodsDescription}}</dd><dt>Invoice reference</dt><dd>{{if .View.Request.InvoiceReference}}{{.View.Request.InvoiceReference}}{{else}}Not supplied{{end}}</dd>
<dt>Due date</dt><dd>{{.View.Request.DueDate}}</dd><dt>Collection time</dt><dd>{{dateTime .View.Request.CollectionAt}}</dd><dt>Grace period</dt><dd>{{.View.Request.GraceHours}} hours</dd></dl>
{{if .FeeDisclosure}}<p>{{.FeeDisclosure}}</p>{{end}}
<h2>Acceptance and mandate</h2><dl><dt>Accepted</dt><dd>{{dateTime .View.Acceptance.AcceptedAt}}</dd><dt>Method</dt><dd>{{.View.Acceptance.AcceptanceMethod}}</dd><dt>Authentication level</dt><dd>{{.View.Acceptance.AuthenticationLevel}}</dd><dt>Mandate provider</dt><dd>{{.View.Mandate.Provider}}</dd><dt>Current mandate status</dt><dd>{{.View.Mandate.Status}}</dd><dt>Mandate ceiling</dt><dd>{{money .View.Mandate.AmountCeiling}}</dd></dl>
<h2>Goods evidence</h2><dl><dt>Released</dt><dd>{{dateTime .View.Release.ReleasedAt}}</dd><dt>Delivery method</dt><dd>{{.View.Release.DeliveryMethod}}</dd><dt>Release notes</dt><dd>{{if .View.Release.Notes}}{{.View.Release.Notes}}{{else}}None{{end}}</dd><dt>Invoice document hash</dt><dd class="hash">{{if .View.Request.InvoiceDocumentHash}}{{.View.Request.InvoiceDocumentHash}}{{else}}No invoice document attached{{end}}</dd></dl>
<h2>Current payment schedule</h2><p>This schedule reflects subsequent recorded changes. The accepted terms above remain the original agreement.</p><table><thead><tr><th>Instalment</th><th>Amount</th><th>Due</th><th>Collection</th></tr></thead><tbody>{{range .Items}}<tr><td>{{.Sequence}}</td><td>{{money .PrincipalDueKobo}}</td><td>{{dateTime .DueAt}}</td><td>{{dateTime .CollectionAt}}</td></tr>{{else}}<tr><td colspan="4">No schedule items recorded.</td></tr>{{end}}</tbody></table>
<h2>Support and disputes</h2><p>Raise a structured issue from the buyer portal or contact Kredit support. A valid dispute blocks collection only for the contested amount while the evidence and decision history remain attached to the obligation.</p>
<h2>Integrity</h2><dl><dt>Agreement version</dt><dd>{{.View.Agreement.Version}}</dd><dt>Terms version</dt><dd><a href="/legal/terms?version={{.View.Agreement.TermsVersion | urlquery}}">{{.View.Agreement.TermsVersion}}</a></dd><dt>Privacy version</dt><dd><a href="/legal/privacy?version={{.View.Agreement.PrivacyVersion | urlquery}}">{{.View.Agreement.PrivacyVersion}}</a></dd><dt>Cryptographic document hash</dt><dd class="hash">{{.View.Agreement.DocumentHash}}</dd></dl>
<script>` + printScript + `</script></body></html>`))

var drawdownDocumentTemplate = template.Must(template.New("drawdown-agreement").Funcs(template.FuncMap{
	"money":    func(value ledger.Money) string { return fmt.Sprintf("NGN %d.%02d", value/100, value%100) },
	"dateTime": func(value time.Time) string { return value.In(lagosLocation()).Format("02 Jan 2006, 15:04 MST") },
}).Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Kredit drawdown agreement {{.Drawdown.ID}}</title><style>` + drawdownStyle + `</style></head><body><button class="no-print" type="button">Print or save as PDF</button><h1>Kredit trade-line drawdown agreement</h1><p class="notice">The terms below were verified against the cryptographic hash before this printable representation was generated.</p><h2>Parties and purchase</h2><dl><dt>Drawdown reference</dt><dd>{{.Drawdown.ID}}</dd><dt>Trade-line reference</dt><dd>{{.Line.ID}}</dd><dt>Supplier</dt><dd>{{if .SupplierName}}{{.SupplierName}}{{else}}{{.Line.SupplierOrganizationID}}{{end}}</dd><dt>Buyer</dt><dd>{{if .BuyerName}}{{.BuyerName}}{{else}}{{.Line.BuyerBusinessID}}{{end}}</dd><dt>Principal</dt><dd>{{money .Drawdown.PrincipalKobo}}</dd><dt>Goods or services</dt><dd>{{.Drawdown.GoodsDescription}}</dd><dt>Invoice reference</dt><dd>{{if .Drawdown.InvoiceReference}}{{.Drawdown.InvoiceReference}}{{else}}Not supplied{{end}}</dd><dt>Invoice document hash</dt><dd class="hash">{{if .Drawdown.InvoiceDocumentHash}}{{.Drawdown.InvoiceDocumentHash}}{{else}}Not supplied{{end}}</dd></dl><h2>Repayment terms</h2><dl><dt>Due date</dt><dd>{{.Drawdown.DueDate}}</dd><dt>Collection time</dt><dd>{{dateTime .Drawdown.CollectionAt}}</dd><dt>Grace period</dt><dd>{{.Drawdown.GraceHours}} hours</dd><dt>Cadence</dt><dd>{{.Line.Cadence}}</dd><dt>Mandate reference</dt><dd>{{.Line.MandateID}}</dd><dt>Fee effect</dt><dd>{{.FeeDisclosure}}</dd></dl><h2>Evidence and integrity</h2><dl><dt>Trade-line terms version</dt><dd>{{.Drawdown.TermsVersion}}</dd>{{with .Drawdown.LegalVersions}}<dt>Terms version</dt><dd><a href="/legal/terms?version={{.Terms | urlquery}}">{{.Terms}}</a></dd><dt>Privacy version</dt><dd><a href="/legal/privacy?version={{.Privacy | urlquery}}">{{.Privacy}}</a></dd>{{end}}<dt>Buyer confirmation</dt><dd>{{if .Drawdown.BuyerConfirmedAt.IsZero}}Not yet confirmed{{else}}{{dateTime .Drawdown.BuyerConfirmedAt}}{{end}}</dd><dt>Goods release</dt><dd>{{if .Drawdown.ReleasedAt.IsZero}}Not yet released{{else}}{{dateTime .Drawdown.ReleasedAt}} · {{.Drawdown.DeliveryMethod}}{{end}}</dd><dt>Buyer receipt</dt><dd>{{if .Drawdown.ReceiptAt.IsZero}}Not yet recorded{{else}}{{dateTime .Drawdown.ReceiptAt}} · {{.Drawdown.ReceiptState}}{{end}}</dd><dt>Agreement hash</dt><dd class="hash">{{.Drawdown.AgreementHash}}</dd></dl><script>` + printScript + `</script></body></html>`))

func lagosLocation() *time.Location {
	location, err := time.LoadLocation("Africa/Lagos")
	if err != nil {
		return time.FixedZone("WAT", 60*60)
	}
	return location
}
