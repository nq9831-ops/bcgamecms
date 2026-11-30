package deposit

import (
	"strings"
	"testing"
)

func TestValidateCollectionAddressAcceptsBase58Check(t *testing.T) {
	for _, body := range []string{strings.Repeat("11", 20), strings.Repeat("ab", 20), strings.Repeat("00", 20)} {
		address, err := TronHexToBase58(tronAddressPrefix + body)
		if err != nil {
			t.Fatalf("encode address: %v", err)
		}
		if err := ValidateCollectionAddress(ChainTRC20, address); err != nil {
			t.Fatalf("ValidateCollectionAddress(%q) = %v, want nil", address, err)
		}
	}
	// The mainnet USDT contract is itself a valid TRON address.
	if err := ValidateCollectionAddress(ChainTRC20, "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"); err != nil {
		t.Fatalf("mainnet contract address rejected: %v", err)
	}
}

func TestValidateCollectionAddressRejectsMalformedAddresses(t *testing.T) {
	valid, err := TronHexToBase58(tronAddressPrefix + strings.Repeat("11", 20))
	if err != nil {
		t.Fatalf("encode address: %v", err)
	}
	// A checksum typo must be rejected: such an address can never match a
	// decoded transfer, so importing it would silently lose a player's funds.
	corrupted := valid[:len(valid)-1] + string(nextBase58Char(valid[len(valid)-1]))
	tests := []struct {
		name    string
		chain   string
		address string
	}{
		{name: "blank chain", chain: "  ", address: valid},
		{name: "unsupported chain", chain: "erc20", address: valid},
		{name: "blank address", chain: ChainTRC20, address: "   "},
		{name: "short address", chain: ChainTRC20, address: "TAddr1"},
		{name: "hex form", chain: ChainTRC20, address: tronAddressPrefix + strings.Repeat("11", 20)},
		{name: "wrong prefix", chain: ChainTRC20, address: "A" + valid[1:]},
		{name: "bad checksum", chain: ChainTRC20, address: corrupted},
		{name: "non base58 alphabet", chain: ChainTRC20, address: "T0OIl" + valid[5:]},
		{name: "too long", chain: ChainTRC20, address: valid + "1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := ValidateCollectionAddress(tt.chain, tt.address); err == nil {
				t.Fatalf("ValidateCollectionAddress(%q, %q) = nil, want rejection", tt.chain, tt.address)
			}
		})
	}
}

// nextBase58Char returns a different alphabet character so the checksum breaks.
func nextBase58Char(c byte) byte {
	index := strings.IndexByte(base58Alphabet, c)
	return base58Alphabet[(index+1)%len(base58Alphabet)]
}
