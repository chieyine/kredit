package paystack

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"kredit/internal/settlement"
	"net/url"
	"strings"
)

func (c *Client) Banks(ctx context.Context) ([]settlement.Bank, error) {
	var banks []settlement.Bank
	next := ""
	for range 20 {
		var page []settlement.Bank
		var meta struct {
			Next string `json:"next"`
		}
		path := "/bank?country=nigeria&currency=NGN&use_cursor=true&perPage=100"
		if next != "" {
			path += "&next=" + url.QueryEscape(next)
		}
		if e := c.callPage(ctx, "GET", path, nil, &page, &meta); e != nil {
			return nil, e
		}
		banks = append(banks, page...)
		if meta.Next == "" {
			return settlement.UsableBanks(banks)
		}
		if meta.Next == next {
			break
		}
		next = meta.Next
	}
	return nil, errors.New("paystack bank list did not end")
}

// sameName ignores letter case and spacing, which differ between Paystack's
// account lookup and its saved subaccount.
func sameName(a, b string) bool {
	return strings.EqualFold(strings.Join(strings.Fields(a), " "), strings.Join(strings.Fields(b), " "))
}
func (c *Client) ConnectionIdentity() string {
	m := hmac.New(sha256.New, []byte(c.secret))
	m.Write([]byte("kredit-settlement-account:" + c.endpoint))
	return hex.EncodeToString(m.Sum(nil))
}
func (c *Client) CreateDestination(ctx context.Context, in settlement.Input) (settlement.Destination, error) {
	if e := settlement.ValidateInput(in); e != nil {
		return settlement.Destination{}, e
	}
	if in.BusinessName == "" {
		return settlement.Destination{}, settlement.NotCreated(errors.New("business name required"))
	}
	if in.Email != "" && !settlement.ValidEmail(in.Email) {
		return settlement.Destination{}, settlement.NotCreated(errors.New("the business email is not valid"))
	}
	var holder struct {
		Number string `json:"account_number"`
		Name   string `json:"account_name"`
	}
	if e := c.call(ctx, "GET", "/bank/resolve?account_number="+url.QueryEscape(in.AccountNumber)+"&bank_code="+url.QueryEscape(in.BankCode), nil, &holder); e != nil {
		return settlement.Destination{}, settlement.NotCreated(e)
	}
	if holder.Number != in.AccountNumber || holder.Name == "" {
		return settlement.Destination{}, settlement.NotCreated(errors.New("paystack did not confirm the bank account"))
	}
	if e := in.CheckName(holder.Name); e != nil {
		return settlement.Destination{}, e
	}
	var out struct {
		Code     string `json:"subaccount_code"`
		Number   string `json:"account_number"`
		Name     string `json:"account_name"`
		Currency string `json:"currency"`
		Domain   string `json:"domain"`
	}
	body := map[string]any{"business_name": in.BusinessName, "bank_code": in.BankCode, "account_number": in.AccountNumber, "percentage_charge": 0, "description": "Kredit seller " + in.OrganizationID}
	if in.Email != "" {
		body["primary_contact_email"] = in.Email
	}
	e := c.call(ctx, "POST", "/subaccount", body, &out)
	domain := "test"
	if c.live {
		domain = "live"
	}
	if e != nil || out.Number != in.AccountNumber || !sameName(out.Name, holder.Name) || out.Currency != "NGN" || out.Domain != domain {
		return settlement.Destination{}, settlement.ErrUnknown
	}
	d := settlement.Destination{ProviderReference: out.Code, BankCode: in.BankCode, AccountName: out.Name, AccountLast4: in.AccountNumber[6:]}
	return d, settlement.ValidateDestination(in, d)
}
