package deposit

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const nodeBlockFixture = `{
  "blockID": "0000000000000064a1b2c3",
  "block_header": {
    "raw_data": {
      "number": 100,
      "parentHash": "0000000000000063d4e5f6",
      "timestamp": 1700000000000
    }
  },
  "transactions": [
    {
      "txID": "tx-success",
      "ret": [{"contractRet": "SUCCESS"}],
      "raw_data": {
        "contract": [{
          "type": "TriggerSmartContract",
          "parameter": {"value": {
            "contract_address": "41a614f803b6fd780986a42c78ec9c7f77e6ded13c",
            "owner_address": "410000000000000000000000000000000000000001",
            "data": "a9059cbb0000000000000000000000000000000000000000000000000000000000000002"
          }}
        }]
      }
    },
    {
      "txID": "tx-revert",
      "ret": [{"contractRet": "REVERT"}],
      "raw_data": {
        "contract": [{
          "type": "TriggerSmartContract",
          "parameter": {"value": {
            "contract_address": "41a614f803b6fd780986a42c78ec9c7f77e6ded13c",
            "owner_address": "410000000000000000000000000000000000000001",
            "data": "a9059cbb"
          }}
        }]
      }
    }
  ]
}`

func newNodeSourceForTest(t *testing.T, handler http.HandlerFunc) *NodeSource {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	source, err := NewNodeSource(NodeSourceConfig{BaseURL: server.URL, APIKey: "test-key", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("NewNodeSource: %v", err)
	}
	return source
}

func TestNodeSourceReadsBlockIdentityAndTransactions(t *testing.T) {
	var gotPath, gotBody, gotKey string
	source := newNodeSourceForTest(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("TRON-PRO-API-KEY")
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		_, _ = w.Write([]byte(nodeBlockFixture))
	})

	block, err := source.BlockByNumber(context.Background(), 100)
	if err != nil {
		t.Fatalf("BlockByNumber: %v", err)
	}
	if block.Number != 100 || block.Hash != "0000000000000064a1b2c3" || block.ParentHash != "0000000000000063d4e5f6" {
		t.Fatalf("block identity = %d/%s/%s", block.Number, block.Hash, block.ParentHash)
	}
	if len(block.Txs) != 2 {
		t.Fatalf("txs = %d, want 2", len(block.Txs))
	}
	first := block.Txs[0]
	if first.TxID != "tx-success" || first.ContractRet != "SUCCESS" || first.Type != "TriggerSmartContract" {
		t.Fatalf("first tx = %+v", first)
	}
	if first.ContractAddress != "41a614f803b6fd780986a42c78ec9c7f77e6ded13c" || !strings.HasPrefix(first.Data, "a9059cbb") {
		t.Fatalf("first tx contract/data = %q/%q", first.ContractAddress, first.Data)
	}
	if block.Txs[1].ContractRet != "REVERT" {
		t.Fatalf("revert status lost: %+v", block.Txs[1])
	}
	if gotPath != "/walletsolidity/getblockbynum" {
		t.Fatalf("path = %q, want /walletsolidity/getblockbynum", gotPath)
	}
	var request struct {
		Num int64 `json:"num"`
	}
	if err := json.Unmarshal([]byte(gotBody), &request); err != nil || request.Num != 100 {
		t.Fatalf("request body = %q (err %v), want num=100", gotBody, err)
	}
	if gotKey != "test-key" {
		t.Fatalf("api key header = %q, want test-key", gotKey)
	}
}

func TestNodeSourceReadsSolidHead(t *testing.T) {
	source := newNodeSourceForTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/walletsolidity/getnowblock" {
			t.Errorf("solid head path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"block_header":{"raw_data":{"number":555}}}`))
	})

	head, err := source.SolidHead(context.Background())
	if err != nil {
		t.Fatalf("SolidHead: %v", err)
	}
	if head != 555 {
		t.Fatalf("head = %d, want 555", head)
	}
}

func TestNodeSourceRejectsHTTPError(t *testing.T) {
	source := newNodeSourceForTest(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "node unavailable", http.StatusInternalServerError)
	})

	if _, err := source.BlockByNumber(context.Background(), 100); err == nil {
		t.Fatal("HTTP 500 must not produce a block")
	}
}

func TestNodeSourceRejectsMalformedJSON(t *testing.T) {
	source := newNodeSourceForTest(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"blockID":`))
	})

	if _, err := source.BlockByNumber(context.Background(), 100); err == nil {
		t.Fatal("malformed JSON must not produce a block")
	}
}

func TestNodeSourceRejectsBlockWithIncompleteTransaction(t *testing.T) {
	source := newNodeSourceForTest(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"blockID":"abc","block_header":{"raw_data":{"number":100,"parentHash":"def"}},"transactions":[{"txID":"tx-missing-type"}]}`))
	})
	if _, err := source.BlockByNumber(context.Background(), 100); err == nil {
		t.Fatal("missing transaction type must not be silently skipped")
	}
}

func TestNodeSourceRejectsBlockWithoutParentHash(t *testing.T) {
	source := newNodeSourceForTest(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"blockID":"abc","block_header":{"raw_data":{"number":100}}}`))
	})

	if _, err := source.BlockByNumber(context.Background(), 100); err == nil {
		t.Fatal("missing parentHash must fail closed: reorg detection depends on it")
	}
}

func TestNodeSourceTimesOut(t *testing.T) {
	source := newNodeSourceForTest(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(nodeBlockFixture))
	})
	source.client.Timeout = 50 * time.Millisecond

	if _, err := source.BlockByNumber(context.Background(), 100); err == nil {
		t.Fatal("timeout must not produce a block")
	}
}

func TestNodeSourceDoesNotFollowRedirects(t *testing.T) {
	var targetHit bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHit = true
		_, _ = w.Write([]byte(nodeBlockFixture))
	}))
	t.Cleanup(target.Close)
	source := newNodeSourceForTest(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/wallet/getblockbynum", http.StatusFound)
	})

	if _, err := source.BlockByNumber(context.Background(), 100); err == nil {
		t.Fatal("a redirect must not be followed into a block result")
	}
	if targetHit {
		t.Fatal("redirect target was contacted")
	}
}

func TestNodeSourceReadsReceiptSuccess(t *testing.T) {
	var gotPath string
	source := newNodeSourceForTest(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{"id":"tx-1","receipt":{"result":"SUCCESS"},"blockNumber":101}`))
	})

	receipt, err := source.Receipt(context.Background(), "tx-1", 101)
	if err != nil || !receipt.Success {
		t.Fatalf("Receipt = %+v, %v; want success", receipt, err)
	}
	if gotPath != "/walletsolidity/gettransactioninfobyid" {
		t.Fatalf("path = %q", gotPath)
	}
}

func TestNodeSourceClassifiesSolidReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantErr    bool
	}{
		{"explicit revert", `{"id":"tx-1","blockNumber":101,"result":"FAILED","receipt":{"result":"REVERT"}}`, false},
		{"explicit out of energy", `{"id":"tx-1","blockNumber":101,"receipt":{"result":"OUT_OF_ENERGY"}}`, false},
		{"missing", `{}`, true},
		{"missing status", `{"id":"tx-1","blockNumber":101}`, true},
		{"unknown status", `{"id":"tx-1","blockNumber":101,"receipt":{"result":"NEW_STATUS"}}`, true},
		{"mismatched id", `{"id":"tx-2","blockNumber":101,"receipt":{"result":"SUCCESS"}}`, true},
		{"mismatched block", `{"id":"tx-1","blockNumber":102,"receipt":{"result":"REVERT"}}`, true},
		{"inconsistent status", `{"id":"tx-1","blockNumber":101,"result":"FAILED","receipt":{"result":"SUCCESS"}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := newNodeSourceForTest(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			})
			receipt, err := source.Receipt(context.Background(), "tx-1", 101)
			if (err != nil) != tc.wantErr || receipt.Success || len(receipt.Logs) != 0 {
				t.Fatalf("Receipt = %+v, %v; want unsuccessful, error=%v", receipt, err, tc.wantErr)
			}
		})
	}
}

func TestNodeSourceReceiptHTTPErrorIsReported(t *testing.T) {
	source := newNodeSourceForTest(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	})

	if _, err := source.Receipt(context.Background(), "tx-1", 101); err == nil {
		t.Fatal("HTTP error must be reported, not turned into a successful receipt")
	}
}

func TestNewNodeSourceRejectsInvalidConfig(t *testing.T) {
	for _, cfg := range []NodeSourceConfig{
		{BaseURL: "", Timeout: time.Second},
		{BaseURL: "ftp://node.invalid", Timeout: time.Second},
		{BaseURL: "https://node.invalid", Timeout: -time.Second},
	} {
		if _, err := NewNodeSource(cfg); err == nil {
			t.Fatalf("config %+v must be rejected", cfg)
		}
	}
}
