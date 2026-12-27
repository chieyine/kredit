package flutterwave

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"kredit/internal/settlement"
)

func (c *Client) ConnectionIdentity() string {
	m := hmac.New(sha256.New, []byte(c.secret))
	m.Write([]byte("kredit-settlement-account:" + c.endpoint))
	return hex.EncodeToString(m.Sum(nil))
}

// payouts is the same account seen as a payout service. Any Nigerian bank can
// receive a payout; only the shorter list in banks.go supports direct debit.
type payouts struct{ *Client }

func (c *Client) ForSettlement() settlement.Provider { return payouts{c} }

func (p payouts) Banks(ctx context.Context) ([]settlement.Bank, error) {
	var banks []settlement.Bank
	if e := p.call(ctx, "GET", "/banks/NG", nil, &banks); e != nil {
		return nil, e
	}
	return settlement.UsableBanks(banks)
}
func (c *Client) CreateDestination(ctx context.Context, in settlement.Input) (settlement.Destination, error) {
	if e := settlement.ValidateInput(in); e != nil {
		return settlement.Destination{}, e
	}
	if in.BusinessName == "" || in.Phone == "" {
		return settlement.Destination{}, settlement.NotCreated(errors.New("business name and verified contact phone are required"))
	}
	if !settlement.ValidEmail(in.Email) {
		return settlement.Destination{}, settlement.NotCreated(errors.New("a valid business email is required"))
	}
	var holder struct {
		Number string `json:"account_number"`
		Name   string `json:"account_name"`
	}
	e := c.call(ctx, "POST", "/accounts/resolve", map[string]string{"account_bank": in.BankCode, "account_number": in.AccountNumber}, &holder)
	if e == nil && (holder.Number != in.AccountNumber || holder.Name == "") {
		e = errors.New("flutterwave did not confirm the bank account")
	}
	if e != nil {
		return settlement.Destination{}, settlement.NotCreated(e)
	}
	if e := in.CheckName(holder.Name); e != nil {
		return settlement.Destination{}, e
	}
	var out struct {
		Code   string `json:"subaccount_id"`
		Number string `json:"account_number"`
		Bank   string `json:"account_bank"`
	}
	e = c.call(ctx, "POST", "/subaccounts", map[string]any{"account_bank": in.BankCode, "account_number": in.AccountNumber, "business_name": in.BusinessName, "business_email": in.Email, "business_mobile": in.Phone, "country": "NG", "split_type": "flat", "split_value": 0}, &out)
	if e != nil || out.Number != in.AccountNumber || out.Bank != in.BankCode {
		return settlement.Destination{}, settlement.ErrUnknown
	}
	d := settlement.Destination{ProviderReference: out.Code, BankCode: out.Bank, AccountName: holder.Name, AccountLast4: in.AccountNumber[6:]}
	return d, settlement.ValidateDestination(in, d)
}
