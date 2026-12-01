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

// ChainTx describes a transaction in a solid block. Its input fields are not
// evidence of an executed transfer; only the solid receipt supplies that.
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
	// Receipt reads solid execution evidence for the requested transaction and
	// block. A nil error with Success=false means a definitive execution failure;
	// missing, unavailable, or inconsistent evidence must return an error.
	Receipt(ctx context.Context, txID string, blockNumber int64) (ChainReceipt, error)
}

// ChainReceipt contains logs in original transaction order, without filtering.
type ChainReceipt struct {
	Success bool
	Logs    []ChainLog
}

// ChainLog is an unfiltered receipt log encoded as hex by java-tron.
type ChainLog struct {
	Address string   `json:"address"`
	Topics  []string `json:"topics"`
	Data    string   `json:"data"`
}

// NodeSourceConfig configures a java-tron HTTP endpoint. APIKey is optional for
// a self-hosted node and required by hosted providers; it is never logged.
type NodeSourceConfig struct {
	BaseURL string
	APIKey  string
	Timeout time.Duration
}

// NodeSource reads only java-tron's /walletsolidity HTTP endpoints.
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
	body, err := s.do(ctx, http.MethodPost, "/walletsolidity/getblockbynum", payload)
	if err != nil {
		return ChainBlock{}, err
	}
	var wire nodeBlockWire
	if err := decodeNodeResponse(body, &wire); err != nil {
		return ChainBlock{}, err
	}
	if strings.TrimSpace(wire.BlockID) == "" || strings.TrimSpace(wire.BlockHeader.RawData.ParentHash) == "" || wire.BlockHeader.RawData.Number != number {
		return ChainBlock{}, fmt.Errorf("deposit: TRON node returned invalid identity for block %d", number)
	}
	block := ChainBlock{
		Number:     wire.BlockHeader.RawData.Number,
		Hash:       wire.BlockID,
		ParentHash: wire.BlockHeader.RawData.ParentHash,
		Txs:        make([]ChainTx, 0, len(wire.Transactions)),
	}
	for _, tx := range wire.Transactions {
		// TRON's raw transaction supports exactly one contract. Without its
		// type we cannot safely decide whether the transaction can emit logs.
		if strings.TrimSpace(tx.TxID) == "" || len(tx.RawData.Contract) != 1 || strings.TrimSpace(tx.RawData.Contract[0].Type) == "" {
			return ChainBlock{}, fmt.Errorf("deposit: incomplete transaction in solid block %d", number)
		}
		contract := tx.RawData.Contract[0]
		chainTx := ChainTx{
			TxID: tx.TxID, Type: contract.Type,
			ContractAddress: contract.Parameter.Value.ContractAddress,
			OwnerAddress:    contract.Parameter.Value.OwnerAddress,
			Data:            contract.Parameter.Value.Data,
		}
		if len(tx.Ret) > 0 {
			chainTx.ContractRet = tx.Ret[0].ContractRet
		}
		block.Txs = append(block.Txs, chainTx)
	}
	return block, nil
}

// Receipt reads execution status and unfiltered logs from solid transaction info.
func (s *NodeSource) Receipt(ctx context.Context, txID string, blockNumber int64) (ChainReceipt, error) {
	if strings.TrimSpace(txID) == "" || blockNumber <= 0 {
		return ChainReceipt{}, errors.New("deposit: receipt requires a transaction ID and positive block number")
	}
	payload, err := json.Marshal(map[string]string{"value": txID})
	if err != nil {
		return ChainReceipt{}, fmt.Errorf("deposit: encode receipt request: %w", err)
	}
	body, err := s.do(ctx, http.MethodPost, "/walletsolidity/gettransactioninfobyid", payload)
	if err != nil {
		return ChainReceipt{}, err
	}
	var wire struct {
		ID          string     `json:"id"`
		BlockNumber int64      `json:"blockNumber"`
		Result      string     `json:"result"`
		Logs        []ChainLog `json:"log"`
		Receipt     struct {
			Result string `json:"result"`
		} `json:"receipt"`
	}
	if err := decodeNodeResponse(body, &wire); err != nil {
		return ChainReceipt{}, err
	}
	if !strings.EqualFold(wire.ID, txID) || wire.BlockNumber != blockNumber {
		return ChainReceipt{}, errors.New("deposit: missing or mismatched solid transaction info")
	}
	switch wire.Receipt.Result {
	case "SUCCESS":
		// TransactionInfo's default success enum is spelled SUCESS in Tron.proto.
		if wire.Result == "" || wire.Result == "SUCESS" {
			return ChainReceipt{Success: true, Logs: wire.Logs}, nil
		}
	case "REVERT", "BAD_JUMP_DESTINATION", "OUT_OF_MEMORY", "PRECOMPILED_CONTRACT",
		"STACK_TOO_SMALL", "STACK_TOO_LARGE", "ILLEGAL_OPERATION", "STACK_OVERFLOW",
		"OUT_OF_ENERGY", "OUT_OF_TIME", "JVM_STACK_OVER_FLOW", "UNKNOWN", "TRANSFER_FAILED", "INVALID_CODE":
		if wire.Result == "" || wire.Result == "FAILED" {
			return ChainReceipt{}, nil
		}
	case "", "DEFAULT":
		if wire.Result == "FAILED" {
			return ChainReceipt{}, nil
		}
	}
	return ChainReceipt{}, errors.New("deposit: missing, unknown or inconsistent solid execution status")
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
