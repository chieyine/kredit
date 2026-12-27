package settlement

import "testing"

func TestUnusableBanksDoNotHideTheRest(t *testing.T) {
	banks, err := UsableBanks([]Bank{{Code: "058", Name: " GTBank "}, {Code: "", Name: "Wallet"}, {Code: "FNG1", Name: "Fintech"}, {Code: "058", Name: "Duplicate"}, {Code: "000013", Name: ""}, {Code: "044", Name: "Access"}})
	if err != nil || len(banks) != 2 || banks[0] != (Bank{Code: "058", Name: "GTBank"}) || banks[1].Code != "044" {
		t.Fatalf("%+v %v", banks, err)
	}
	if _, err := UsableBanks([]Bank{{Name: "Wallet"}}); err == nil {
		t.Fatal("a list with no usable bank was accepted")
	}
}
