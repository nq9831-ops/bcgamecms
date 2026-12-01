package deposit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
)

const (
	tronAddressPrefix = "41"
	base58Alphabet    = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

	selectorTransfer     = "a9059cbb" // transfer(address,uint256)
	selectorTransferFrom = "23b872dd" // transferFrom(address,address,uint256)
)

const transferEventTopic = "ddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"

// USDSTransfer is a decoded TRC20 transfer. To/From are base58 so they can be
// matched against the address pool directly.
type USDSTransfer struct {
	TxID        string
	LogIndex    int
	To          string
	From        string
	AmountMinor int64
}

// decodeTransferLog verifies the actual emitter and event signature before
// interpreting ABI data. Zero-value Transfer events do not create deposit facts.
func decodeTransferLog(log ChainLog, contractHex, txID string, index int) (USDSTransfer, bool, error) {
	emitter := strings.ToLower(log.Address)
	if len(emitter) == 40 {
		emitter = tronAddressPrefix + emitter
	}
	if len(emitter) != 42 || !strings.HasPrefix(emitter, tronAddressPrefix) {
		return USDSTransfer{}, false, fmt.Errorf("deposit: invalid log emitter")
	}
	if _, err := hex.DecodeString(emitter); err != nil {
		return USDSTransfer{}, false, fmt.Errorf("deposit: decode log emitter: %w", err)
	}
	if emitter != contractHex || len(log.Topics) == 0 || !strings.EqualFold(log.Topics[0], transferEventTopic) {
		return USDSTransfer{}, false, nil
	}
	if len(log.Topics) != 3 {
		return USDSTransfer{}, false, fmt.Errorf("deposit: Transfer event has %d topics", len(log.Topics))
	}
	from, err := addressWordToBase58(strings.ToLower(log.Topics[1]))
	if err != nil {
		return USDSTransfer{}, false, err
	}
	to, err := addressWordToBase58(strings.ToLower(log.Topics[2]))
	if err != nil {
		return USDSTransfer{}, false, err
	}
	if log.Data == strings.Repeat("0", 64) {
		return USDSTransfer{}, false, nil
	}
	amount, err := amountWordToMinor(log.Data)
	if err != nil {
		return USDSTransfer{}, false, err
	}
	return USDSTransfer{TxID: txID, LogIndex: index, To: to, From: from, AmountMinor: amount}, true, nil
}

// TronHexToBase58 converts a 41-prefixed 21-byte hex address to base58check.
// Only public address encoding is implemented here — no key material is involved.
func TronHexToBase58(address string) (string, error) {
	address = strings.ToLower(strings.TrimSpace(address))
	if len(address) != 42 || !strings.HasPrefix(address, tronAddressPrefix) {
		return "", fmt.Errorf("deposit: invalid TRON hex address %q", address)
	}
	payload, err := hex.DecodeString(address)
	if err != nil {
		return "", fmt.Errorf("deposit: decode TRON hex address: %w", err)
	}
	first := sha256.Sum256(payload)
	second := sha256.Sum256(first[:])
	checksummed := make([]byte, 0, len(payload)+4)
	checksummed = append(checksummed, payload...)
	checksummed = append(checksummed, second[:4]...)
	return base58Encode(checksummed), nil
}

func base58Encode(input []byte) string {
	value := new(big.Int).SetBytes(input)
	radix := big.NewInt(58)
	remainder := new(big.Int)
	var out []byte
	for value.Sign() > 0 {
		value.DivMod(value, radix, remainder)
		out = append(out, base58Alphabet[remainder.Int64()])
	}
	for _, b := range input {
		if b != 0 {
			break
		}
		out = append(out, base58Alphabet[0])
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return string(out)
}

// DecodeUSDSTransfer decodes a node transaction into a USDT transfer.
//
// ok=false with a nil error means "not a successful USDT contract call" and is
// skipped silently. ok=false with an error means the call looks like a USDT
// transfer but its calldata is malformed or its amount overflows — the scanner
// surfaces that instead of dropping it quietly.
//
// A SUCCESS contractRet alone is NOT proof the inner transfer succeeded; the
// scanner must additionally verify the transaction receipt before crediting.
func DecodeUSDSTransfer(tx ChainTx, usdtContractHex string) (USDSTransfer, bool, error) {
	if tx.Type != "TriggerSmartContract" || tx.ContractRet != "SUCCESS" {
		return USDSTransfer{}, false, nil
	}
	if !strings.EqualFold(strings.TrimSpace(tx.ContractAddress), strings.TrimSpace(usdtContractHex)) {
		return USDSTransfer{}, false, nil
	}
	data := strings.ToLower(strings.TrimSpace(tx.Data))
	if len(data) < 8 {
		return USDSTransfer{}, false, nil
	}

	var toWord, amountWord string
	switch data[:8] {
	case selectorTransfer:
		if len(data) != 8+128 {
			return USDSTransfer{}, false, fmt.Errorf("deposit: transfer calldata length %d", len(data))
		}
		toWord, amountWord = data[8:72], data[72:136]
	case selectorTransferFrom:
		if len(data) != 8+192 {
			return USDSTransfer{}, false, fmt.Errorf("deposit: transferFrom calldata length %d", len(data))
		}
		toWord, amountWord = data[72:136], data[136:200]
	default:
		return USDSTransfer{}, false, nil
	}

	to, err := addressWordToBase58(toWord)
	if err != nil {
		return USDSTransfer{}, false, err
	}
	amount, err := amountWordToMinor(amountWord)
	if err != nil {
		return USDSTransfer{}, false, err
	}
	from := ""
	if strings.TrimSpace(tx.OwnerAddress) != "" {
		from, err = TronHexToBase58(tx.OwnerAddress)
		if err != nil {
			return USDSTransfer{}, false, err
		}
	}
	return USDSTransfer{TxID: tx.TxID, To: to, From: from, AmountMinor: amount}, true, nil
}

// addressWordToBase58 accepts both ABI layouts seen on TRON: a 20-byte body in
// the low bytes of the word, and a 21-byte 41-prefixed address right-aligned.
func addressWordToBase58(word string) (string, error) {
	if len(word) != 64 {
		return "", fmt.Errorf("deposit: address word length %d", len(word))
	}
	prefix, body := word[:24], word[24:]
	switch prefix {
	case strings.Repeat("0", 24), strings.Repeat("0", 22) + tronAddressPrefix:
		return TronHexToBase58(tronAddressPrefix + body)
	default:
		return "", fmt.Errorf("deposit: address word has unexpected padding %q", prefix)
	}
}

func amountWordToMinor(word string) (int64, error) {
	if len(word) != 64 {
		return 0, fmt.Errorf("deposit: amount word length %d", len(word))
	}
	raw, err := hex.DecodeString(word)
	if err != nil {
		return 0, fmt.Errorf("deposit: decode amount word: %w", err)
	}
	value := new(big.Int).SetBytes(raw)
	if !value.IsInt64() || value.Sign() <= 0 {
		return 0, fmt.Errorf("deposit: amount word out of range")
	}
	return value.Int64(), nil
}
