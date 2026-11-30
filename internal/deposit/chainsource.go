package deposit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Blocks carry every transaction of a 3-second TRON block, so the response cap
// is deliberately larger than the order-query adapters' 1 MiB.
const maxNodeResponseSize = 8 << 20

// ChainTx is one transaction exactly as the node reports it, before decoding.
// ContractRet must be inspected by the caller: a REVERT must never be credited.
type ChainTx struct {
	TxID            string
	ContractRet     string
	Type            string
	ContractAddress string
	OwnerAddress    string
	Data            string
}

// ChainBlock is one block's identity plus its transactions. ParentHash is
// mandatory: reorg detection compares it against the stored cursor hash.
type ChainBlock struct {
	Number     int64
	Hash       string
	ParentHash string
	Txs        []ChainTx
}

// ChainSource reads blocks from a TRON node. The scanner depends only on this
// interface, so a self-hosted java-tron, a rented RPC and a sandbox are
// interchangeable.
type ChainSource interface {
	SolidHead(ctx context.Context) (int64, error)
	BlockByNumber(ctx context.Context, number int64) (ChainBlock, error)
	// ReceiptSuccess reports whether the transaction's internal execution
	// succeeded. A SUCCESS contractRet alone is not enough: a TRC20 transfer can
	// revert inside the contract while the transaction still reports SUCCESS.
	ReceiptSuccess(ctx context.Context, txID string) (bool, error)
}

// NodeSourceConfig configures a java-tron HTTP endpoint. APIKey is optional for
// a self-hosted node and required by hosted providers; it is never logged.
type NodeSourceConfig struct {
	BaseURL string
	APIKey  string
	Timeout time.Duration
}

// NodeSource talks to java-tron's HTTP API: POST /wallet/getblockbynum and
// GET /walletsolidity/getnowblock. Only solidified blocks are read.
type NodeSource struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

// NewNodeSource validates the endpoint before any request is sent.
func NewNodeSource(cfg NodeSourceConfig) (*NodeSource, error) {
	base := strings.TrimSpace(cfg.BaseURL)
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("deposit: invalid TRON node base URL %q", cfg.BaseURL)
	}
	if cfg.Timeout < 0 {
		return nil, errors.New("deposit: TRON node timeout must not be negative")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Second
	}
	return &NodeSource{
		baseURL: strings.TrimRight(base, "/"),
		apiKey:  strings.TrimSpace(cfg.APIKey),
		client: &http.Client{
			Timeout: cfg.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// SolidHead returns the latest solidified block number.
func (s *NodeSource) SolidHead(ctx context.Context) (int64, error) {
	body, err := s.do(ctx, http.MethodGet, "/walletsolidity/getnowblock", nil)
	if err != nil {
		return 0, err
	}
	var wire nodeBlockWire
	if err := decodeNodeResponse(body, &wire); err != nil {
		return 0, err
	}
	if wire.BlockHeader.RawData.Number <= 0 {
		return 0, errors.New("deposit: TRON node returned no solid block number")
	}
	return wire.BlockHeader.RawData.Number, nil
}

// BlockByNumber fetches one block. A response without blockID or parentHash is
// rejected rather than returned: crediting without reorg protection is worse
// than not crediting at all.
func (s *NodeSource) BlockByNumber(ctx context.Context, number int64) (ChainBlock, error) {
	if number <= 0 {
		return ChainBlock{}, errors.New("deposit: block number must be positive")
	}
	payload, err := json.Marshal(map[string]int64{"num": number})
	if err != nil {
		return ChainBlock{}, fmt.Errorf("deposit: encode block request: %w", err)
	}
	body, err := s.do(ctx, http.MethodPost, "/wallet/getblockbynum", payload)
	if err != nil {
		return ChainBlock{}, err
	}
	var wire nodeBlockWire
	if err := decodeNodeResponse(body, &wire); err != nil {
		return ChainBlock{}, err
	}
	if wire.BlockID == "" || wire.BlockHeader.RawData.ParentHash == "" || wire.BlockHeader.RawData.Number <= 0 {
		return ChainBlock{}, errors.New("deposit: TRON node block is missing blockID, number or parentHash")
	}
	block := ChainBlock{
		Number:     wire.BlockHeader.RawData.Number,
		Hash:       wire.BlockID,
		ParentHash: wire.BlockHeader.RawData.ParentHash,
		Txs:        make([]ChainTx, 0, len(wire.Transactions)),
	}
	for _, tx := range wire.Transactions {
		chainTx := ChainTx{TxID: tx.TxID}
		if len(tx.Ret) > 0 {
			chainTx.ContractRet = tx.Ret[0].ContractRet
		}
		if len(tx.RawData.Contract) > 0 {
			contract := tx.RawData.Contract[0]
			chainTx.Type = contract.Type
			chainTx.ContractAddress = contract.Parameter.Value.ContractAddress
			chainTx.OwnerAddress = contract.Parameter.Value.OwnerAddress
			chainTx.Data = contract.Parameter.Value.Data
		}
		block.Txs = append(block.Txs, chainTx)
	}
	return block, nil
}

// ReceiptSuccess reads the transaction receipt. A missing receipt is reported as
// not-success rather than an error, so the scanner skips the transfer instead of
// crediting it; transport failures are returned as errors.
func (s *NodeSource) ReceiptSuccess(ctx context.Context, txID string) (bool, error) {
	if strings.TrimSpace(txID) == "" {
		return false, errors.New("deposit: transaction id is required")
	}
	payload, err := json.Marshal(map[string]string{"value": txID})
	if err != nil {
		return false, fmt.Errorf("deposit: encode receipt request: %w", err)
	}
	body, err := s.do(ctx, http.MethodPost, "/wallet/gettransactioninfobyid", payload)
	if err != nil {
		return false, err
	}
	var wire struct {
		Receipt struct {
			Result string `json:"result"`
		} `json:"receipt"`
	}
	if err := decodeNodeResponse(body, &wire); err != nil {
		return false, err
	}
	return strings.EqualFold(strings.TrimSpace(wire.Receipt.Result), "SUCCESS"), nil
}

func (s *NodeSource) do(ctx context.Context, method, path string, payload []byte) ([]byte, error) {
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.baseURL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("deposit: build TRON node request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.apiKey != "" {
		req.Header.Set("TRON-PRO-API-KEY", s.apiKey)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("deposit: query TRON node: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("deposit: TRON node returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxNodeResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("deposit: read TRON node response: %w", err)
	}
	if len(body) > maxNodeResponseSize {
		return nil, errors.New("deposit: TRON node response exceeds 8 MiB")
	}
	return body, nil
}

type nodeBlockWire struct {
	BlockID     string `json:"blockID"`
	BlockHeader struct {
		RawData struct {
			Number     int64  `json:"number"`
			ParentHash string `json:"parentHash"`
		} `json:"raw_data"`
	} `json:"block_header"`
	Transactions []struct {
		TxID string `json:"txID"`
		Ret  []struct {
			ContractRet string `json:"contractRet"`
		} `json:"ret"`
		RawData struct {
			Contract []struct {
				Type      string `json:"type"`
				Parameter struct {
					Value struct {
						ContractAddress string `json:"contract_address"`
						OwnerAddress    string `json:"owner_address"`
						Data            string `json:"data"`
					} `json:"value"`
				} `json:"parameter"`
			} `json:"contract"`
		} `json:"raw_data"`
	} `json:"transactions"`
}

func decodeNodeResponse(body []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("deposit: decode TRON node response: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("deposit: TRON node response contains multiple JSON values")
	}
	return nil
}
