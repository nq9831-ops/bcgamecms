package deposit

import (
	"strings"
	"testing"
)

// Canonical mainnet USDT contract pair, used as a real-world fixture rather than
// a self-invented byte string.
const (
	usdtContractHex    = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	usdtContractBase58 = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
)

func TestTronHexToBase58MatchesKnownContract(t *testing.T) {
	got, err := TronHexToBase58(usdtContractHex)
	if err != nil {
		t.Fatalf("TronHexToBase58: %v", err)
	}
	if got != usdtContractBase58 {
		t.Fatalf("base58 = %q, want %q", got, usdtContractBase58)
	}
}

func TestTronHexToBase58RejectsInvalidInput(t *testing.T) {
	for _, input := range []string{
		"",
		"zz" + strings.Repeat("0", 40),
		"42" + strings.Repeat("0", 40),
		"41" + strings.Repeat("0", 38),
	} {
		if _, err := TronHexToBase58(input); err == nil {
			t.Fatalf("input %q must be rejected", input)
		}
	}
}

// transfer(address,uint256) calldata: selector + 32-byte address word + 32-byte amount word.
func transferData(toWord, amountWord string) string {
	return "a9059cbb" + toWord + amountWord
}

func word20(body string) string {
	return strings.Repeat("0", 24) + body
}

func TestDecodeTransferReadsRecipientAndAmount(t *testing.T) {
	toBody := "a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	tx := ChainTx{
		TxID:            "tx-1",
		ContractRet:     "SUCCESS",
		Type:            "TriggerSmartContract",
		ContractAddress: usdtContractHex,
		OwnerAddress:    "41" + strings.Repeat("1", 40),
		Data:            transferData(word20(toBody), strings.Repeat("0", 58)+"0f4240"),
	}

	transfer, ok, err := DecodeUSDSTransfer(tx, usdtContractHex)
	if err != nil || !ok {
		t.Fatalf("decode ok=%v err=%v", ok, err)
	}
	if transfer.To != usdtContractBase58 {
		t.Fatalf("to = %q, want %q", transfer.To, usdtContractBase58)
	}
	if transfer.AmountMinor != 1000000 {
		t.Fatalf("amount = %d, want 1000000 (1 USDT)", transfer.AmountMinor)
	}
	if transfer.TxID != "tx-1" {
		t.Fatalf("txid = %q", transfer.TxID)
	}
}

func TestDecodeTransferAcceptsAddressWordWith41Prefix(t *testing.T) {
	tx := ChainTx{
		TxID:            "tx-2",
		ContractRet:     "SUCCESS",
		Type:            "TriggerSmartContract",
		ContractAddress: usdtContractHex,
		Data:            transferData(strings.Repeat("0", 22)+"41a614f803b6fd780986a42c78ec9c7f77e6ded13c", strings.Repeat("0", 62)+"01"),
	}

	transfer, ok, err := DecodeUSDSTransfer(tx, usdtContractHex)
	if err != nil || !ok {
		t.Fatalf("decode ok=%v err=%v", ok, err)
	}
	if transfer.To != usdtContractBase58 || transfer.AmountMinor != 1 {
		t.Fatalf("transfer = %+v", transfer)
	}
}

func TestDecodeTransferFromReadsSecondWord(t *testing.T) {
	toBody := "a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	tx := ChainTx{
		TxID:            "tx-3",
		ContractRet:     "SUCCESS",
		Type:            "TriggerSmartContract",
		ContractAddress: usdtContractHex,
		Data: "23b872dd" + word20(strings.Repeat("2", 40)) + word20(toBody) +
			strings.Repeat("0", 57) + "5f5e100",
	}

	transfer, ok, err := DecodeUSDSTransfer(tx, usdtContractHex)
	if err != nil || !ok {
		t.Fatalf("decode ok=%v err=%v", ok, err)
	}
	if transfer.To != usdtContractBase58 {
		t.Fatalf("transferFrom recipient = %q, want %q", transfer.To, usdtContractBase58)
	}
	if transfer.AmountMinor != 100000000 {
		t.Fatalf("amount = %d, want 100000000", transfer.AmountMinor)
	}
}

func TestDecodeTransferSkipsNonMatchingOrFailedCalls(t *testing.T) {
	valid := transferData(word20("a614f803b6fd780986a42c78ec9c7f77e6ded13c"), strings.Repeat("0", 58)+"0f4240")
	cases := map[string]ChainTx{
		"reverted": {TxID: "r", ContractRet: "REVERT", Type: "TriggerSmartContract", ContractAddress: usdtContractHex, Data: valid},
		"other contract": {TxID: "o", ContractRet: "SUCCESS", Type: "TriggerSmartContract",
			ContractAddress: "41" + strings.Repeat("9", 40), Data: valid},
		"native transfer": {TxID: "n", ContractRet: "SUCCESS", Type: "TransferContract"},
		"unknown selector": {TxID: "u", ContractRet: "SUCCESS", Type: "TriggerSmartContract",
			ContractAddress: usdtContractHex, Data: "095ea7b3" + strings.Repeat("0", 128)},
	}
	for name, tx := range cases {
		_, ok, err := DecodeUSDSTransfer(tx, usdtContractHex)
		if ok || err != nil {
			t.Fatalf("%s: ok=%v err=%v, want skipped without error", name, ok, err)
		}
	}
}

func TestDecodeTransferRejectsMalformedCalldata(t *testing.T) {
	for _, data := range []string{
		"a9059cbb",
		"a9059cbb" + strings.Repeat("0", 126),
		"a9059cbb" + strings.Repeat("z", 128),
		"a9059cbb" + word20("a614f803b6fd780986a42c78ec9c7f77e6ded13c") + strings.Repeat("f", 64),
	} {
		tx := ChainTx{TxID: "m", ContractRet: "SUCCESS", Type: "TriggerSmartContract", ContractAddress: usdtContractHex, Data: data}
		if _, ok, _ := DecodeUSDSTransfer(tx, usdtContractHex); ok {
			t.Fatalf("malformed calldata %q must not decode", data)
		}
	}
}
