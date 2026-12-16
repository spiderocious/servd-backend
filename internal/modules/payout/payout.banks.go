package payout

import "servd/backend/internal/platform/providers"

// StaticBanks is the name-enquiry bank list served at GET /ref/banks (RFC §6h). NGN banks today; a
// later version reads this from the active provider's bank-list endpoint. The codes are the standard
// Nigerian NIP institution codes used by Paystack/Payshiga transfer APIs.
type StaticBanks struct{}

func (StaticBanks) List() []providers.Bank {
	return []providers.Bank{
		{Code: "044", Name: "Access Bank"},
		{Code: "023", Name: "Citibank Nigeria"},
		{Code: "050", Name: "Ecobank Nigeria"},
		{Code: "070", Name: "Fidelity Bank"},
		{Code: "011", Name: "First Bank of Nigeria"},
		{Code: "214", Name: "First City Monument Bank"},
		{Code: "058", Name: "Guaranty Trust Bank"},
		{Code: "030", Name: "Heritage Bank"},
		{Code: "301", Name: "Jaiz Bank"},
		{Code: "082", Name: "Keystone Bank"},
		{Code: "50211", Name: "Kuda Microfinance Bank"},
		{Code: "076", Name: "Polaris Bank"},
		{Code: "101", Name: "Providus Bank"},
		{Code: "221", Name: "Stanbic IBTC Bank"},
		{Code: "068", Name: "Standard Chartered Bank"},
		{Code: "232", Name: "Sterling Bank"},
		{Code: "100", Name: "Suntrust Bank"},
		{Code: "032", Name: "Union Bank of Nigeria"},
		{Code: "033", Name: "United Bank for Africa"},
		{Code: "215", Name: "Unity Bank"},
		{Code: "035", Name: "Wema Bank"},
		{Code: "057", Name: "Zenith Bank"},
		{Code: "999992", Name: "OPay"},
		{Code: "999991", Name: "PalmPay"},
		{Code: "50515", Name: "Moniepoint Microfinance Bank"},
	}
}
