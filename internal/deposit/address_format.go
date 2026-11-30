package deposit

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// tronAddressBytes is the length of a decoded TRON address: 1 prefix byte plus
// 20 address bytes. base58check appends a 4-byte checksum.
const (
	tronAddressBytes  = 21
	tronChecksumBytes = 4
)

// ValidateCollectionAddress checks the public form of an offline-generated
// collection address before it enters the pool. Only the address format is
// validated — no key material is involved.
//
// A malformed address can never match a decoded transfer, so importing one would
// silently lose every payment sent to it. The checksum is therefore verified,
// not just the length and alphabet.
func ValidateCollectionAddress(chain, address string) error {
	chain = strings.TrimSpace(chain)
	address = strings.TrimSpace(address)
	if chain == "" {
		return errors.New("deposit: chain is required")
	}
	if chain != ChainTRC20 {
		return fmt.Errorf("deposit: unsupported chain %q", chain)
	}
	if address == "" {
		return errors.New("deposit: address must not be blank")
	}
	if len(address) != 34 || address[0] != 'T' {
		return fmt.Errorf("deposit: invalid TRC20 address %q", address)
	}
	payload, err := base58Decode(address)
	if err != nil {
		return fmt.Errorf("deposit: invalid TRC20 address %q: %w", address, err)
	}
	if len(payload) != tronAddressBytes+tronChecksumBytes || payload[0] != 0x41 {
		return fmt.Errorf("deposit: invalid TRC20 address %q", address)
	}
	body := payload[:tronAddressBytes]
	first := sha256.Sum256(body)
	second := sha256.Sum256(first[:])
	if !bytes.Equal(payload[tronAddressBytes:], second[:tronChecksumBytes]) {
		return fmt.Errorf("deposit: TRC20 address %q failed its checksum", address)
	}
	return nil
}

// base58Decode is the inverse of base58Encode. Leading '1' characters carry
// leading zero bytes, which big.Int would otherwise drop.
func base58Decode(input string) ([]byte, error) {
	value := new(big.Int)
	radix := big.NewInt(58)
	for i := 0; i < len(input); i++ {
		index := strings.IndexByte(base58Alphabet, input[i])
		if index < 0 {
			return nil, fmt.Errorf("deposit: character %q is not base58", input[i])
		}
		value.Mul(value, radix)
		value.Add(value, big.NewInt(int64(index)))
	}
	leadingZeros := 0
	for leadingZeros < len(input) && input[leadingZeros] == base58Alphabet[0] {
		leadingZeros++
	}
	decoded := value.Bytes()
	out := make([]byte, leadingZeros+len(decoded))
	copy(out[leadingZeros:], decoded)
	return out, nil
}
