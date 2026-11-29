package main

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestGatewayKYCIndexKeyConfig(t *testing.T) {
	key := bytes.Repeat([]byte{0x5a}, 32)
	for _, tc := range []struct {
		name    string
		values  map[string]string
		want    []byte
		wantErr bool
	}{
		{name: "development missing", values: map[string]string{"APP_ENV": "development"}},
		{name: "production missing", values: map[string]string{"APP_ENV": "production"}, wantErr: true},
		{name: "invalid", values: map[string]string{"KYC_INDEX_KEY": "bad-key"}, wantErr: true},
		{name: "valid base64", values: map[string]string{"KYC_INDEX_KEY": base64.StdEncoding.EncodeToString(key)}, want: key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := gatewayKYCIndexKey(func(name string) string { return tc.values[name] })
			if tc.wantErr {
				if err == nil {
					t.Fatal("gatewayKYCIndexKey() error = nil, want configuration error")
				}
				return
			}
			if err != nil {
				t.Fatalf("gatewayKYCIndexKey() error = %v", err)
			}
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("gatewayKYCIndexKey() = %x, want %x", got, tc.want)
			}
		})
	}
}
