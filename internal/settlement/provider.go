// Package settlement keeps destination registration separate from evidence that
// a seller has actually received a payment.
package settlement

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strings"
)

var ErrUnknown = errors.New("bank registration is unconfirmed; review the original request before retrying")
var digits = regexp.MustCompile(`^[0-9]{10}$`)
var bankCode = regexp.MustCompile(`^[0-9]{3,6}$`)

type Input struct {
	BusinessName   string `json:"business_name,omitempty"`
	Email          string `json:"email,omitempty"`
	Phone          string `json:"phone,omitempty"`
	Reference      string `json:"reference"`
	OrganizationID string `json:"organization_id"`
	BankCode       string `json:"bank_code"`
	AccountNumber  string `json:"account_number"`
	// AcceptName, when set, decides whether the account's registered holder may
	// receive this seller's money. It is never sent to a provider.
	AcceptName func(string) bool `json:"-"`
}

// ErrNameMismatch means the account belongs to somebody else.
var ErrNameMismatch = errors.New("the bank account is registered in a different name")

// CheckName is called by providers that can read the holder's name before they
// create a destination, so a mismatched account is never registered with them.
func (in Input) CheckName(name string) error {
	if in.AcceptName != nil && !in.AcceptName(name) {
		return ErrNameMismatch
	}
	return nil
}

// ErrNotCreated means the provider was never asked to create anything, so the
// same or a corrected account may be submitted at once.
var ErrNotCreated = errors.New("the bank account was not registered")

// NotCreated marks a failure that happened before the create request was sent.
func NotCreated(cause error) error { return fmt.Errorf("%w: %w", ErrNotCreated, cause) }

func ValidEmail(value string) bool {
	address, err := mail.ParseAddress(value)
	return err == nil && address.Address == value && len(value) <= 254
}

type Destination struct {
	ProviderReference string `json:"provider_reference"`
	BankCode          string `json:"bank_code"`
	AccountName       string `json:"account_name"`
	AccountLast4      string `json:"account_last4"`
}
type Provider interface {
	Name() string
	Banks(context.Context) ([]Bank, error)
	// ConnectionIdentity distinguishes different accounts at the same provider.
	// It is a keyed fingerprint, never an API credential.
	ConnectionIdentity() string
	CreateDestination(context.Context, Input) (Destination, error)
}
type Bank struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

func ValidateBanks(banks []Bank) error {
	if len(banks) == 0 || len(banks) > 2000 {
		return errors.New("bank list is unavailable")
	}
	seen := map[string]bool{}
	for _, bank := range banks {
		if !bankCode.MatchString(bank.Code) || bank.Name == "" || len(bank.Name) > 200 || seen[bank.Code] {
			return errors.New("invalid bank list")
		}
		seen[bank.Code] = true
	}
	return nil
}

// UsableBanks leaves out entries that cannot be selected, such as a wallet
// without a bank code, and keeps the first entry for a repeated code. One bad
// row must not hide every other bank.
func UsableBanks(banks []Bank) ([]Bank, error) {
	usable := []Bank{}
	seen := map[string]bool{}
	for _, bank := range banks {
		bank.Name = strings.TrimSpace(bank.Name)
		if !bankCode.MatchString(bank.Code) || bank.Name == "" || len(bank.Name) > 200 || seen[bank.Code] {
			continue
		}
		seen[bank.Code] = true
		usable = append(usable, bank)
	}
	return usable, ValidateBanks(usable)
}
func ValidateInput(in Input) error {
	if in.Reference == "" || in.OrganizationID == "" || !bankCode.MatchString(in.BankCode) || !digits.MatchString(in.AccountNumber) {
		return errors.New("enter a valid bank code and ten-digit account number")
	}
	return nil
}
func ValidateDestination(in Input, d Destination) error {
	if ValidateInput(in) != nil {
		return ErrUnknown
	}
	if d.ProviderReference == "" || len(d.ProviderReference) > 128 || d.BankCode != in.BankCode || d.AccountLast4 != in.AccountNumber[6:] || d.AccountName == "" || len(d.AccountName) > 200 {
		return ErrUnknown
	}
	return nil
}
