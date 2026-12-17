package agentmcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

const DefaultJupiterBaseURL = "https://lite-api.jup.ag"

type JupiterQuote struct {
	InputMint            string          `json:"inputMint"`
	InAmount             string          `json:"inAmount"`
	OutputMint           string          `json:"outputMint"`
	OutAmount            string          `json:"outAmount"`
	OtherAmountThreshold string          `json:"otherAmountThreshold"`
	SwapMode             string          `json:"swapMode"`
	SlippageBps          int             `json:"slippageBps"`
	PriceImpactPct       string          `json:"priceImpactPct"`
	Raw                  json.RawMessage `json:"raw"`
}

type JupiterSwapPlan struct {
	Instructions []squads.Instruction
	LookupTables []string
}

type JupiterRouter interface {
	Quote(ctx context.Context, inputMint, outputMint string, amountRaw uint64, slippageBps int) (JupiterQuote, error)
	SwapInstructions(ctx context.Context, quote JupiterQuote, userVault0 solana.PublicKey) (JupiterSwapPlan, error)
}

type JupiterClient struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

func NewJupiterClient(baseURL, apiKey string) *JupiterClient {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = DefaultJupiterBaseURL
	}
	return &JupiterClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  strings.TrimSpace(apiKey),
		HTTP:    &http.Client{Timeout: 12 * time.Second},
	}
}

func (c *JupiterClient) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 12 * time.Second}
}

func (c *JupiterClient) Quote(ctx context.Context, inputMint, outputMint string, amountRaw uint64, slippageBps int) (JupiterQuote, error) {
	if slippageBps <= 0 || slippageBps > 500 {
		slippageBps = 50
	}
	q := url.Values{
		"inputMint":   {inputMint},
		"outputMint":  {outputMint},
		"amount":      {strconv.FormatUint(amountRaw, 10)},
		"slippageBps": {strconv.Itoa(slippageBps)},
		"swapMode":    {"ExactIn"},
	}
	endpoint := c.BaseURL + "/swap/v1/quote?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return JupiterQuote{}, err
	}
	req.Header.Set("Accept", "application/json")
	if c.APIKey != "" {
		req.Header.Set("x-api-key", c.APIKey)
	}
	res, err := c.httpClient().Do(req)
	if err != nil {
		return JupiterQuote{}, fmt.Errorf("jupiter quote: %w", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 512<<10))
	if err != nil {
		return JupiterQuote{}, fmt.Errorf("jupiter quote read: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		return JupiterQuote{}, fmt.Errorf("jupiter quote failed (%d): %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed JupiterQuote
	if err := json.Unmarshal(body, &parsed); err != nil {
		return JupiterQuote{}, fmt.Errorf("jupiter quote parse: %w", err)
	}
	if parsed.InputMint != inputMint || parsed.OutputMint != outputMint || parsed.OutAmount == "" || parsed.OutAmount == "0" {
		return JupiterQuote{}, fmt.Errorf("jupiter quote returned mismatched mints or zero output")
	}
	parsed.Raw = body
	return parsed, nil
}

type jupiterInstructionJSON struct {
	ProgramID string `json:"programId"`
	Accounts  []struct {
		Pubkey     string `json:"pubkey"`
		IsSigner   bool   `json:"isSigner"`
		IsWritable bool   `json:"isWritable"`
	} `json:"accounts"`
	Data string `json:"data"`
}

func decodeJupiterInstruction(in jupiterInstructionJSON) (squads.Instruction, error) {
	pid, err := solana.PublicKeyFromBase58(in.ProgramID)
	if err != nil {
		return squads.Instruction{}, fmt.Errorf("invalid jupiter programId: %w", err)
	}
	data, err := base64.StdEncoding.DecodeString(in.Data)
	if err != nil {
		return squads.Instruction{}, fmt.Errorf("invalid jupiter instruction data: %w", err)
	}
	accs := make([]solana.AccountMeta, 0, len(in.Accounts))
	for _, a := range in.Accounts {
		pk, err := solana.PublicKeyFromBase58(a.Pubkey)
		if err != nil {
			return squads.Instruction{}, fmt.Errorf("invalid jupiter account pubkey: %w", err)
		}
		accs = append(accs, solana.AccountMeta{
			PublicKey:  pk,
			IsSigner:   a.IsSigner,
			IsWritable: a.IsWritable,
		})
	}
	return squads.Instruction{ProgramID: pid, Accounts: accs, Data: data}, nil
}

func (c *JupiterClient) SwapInstructions(ctx context.Context, quote JupiterQuote, userVault0 solana.PublicKey) (JupiterSwapPlan, error) {
	rawQuote := quote.Raw
	if len(rawQuote) == 0 {
		rawQuote, _ = json.Marshal(quote)
	}
	reqBody, err := json.Marshal(map[string]any{
		"quoteResponse":             json.RawMessage(rawQuote),
		"userPublicKey":             userVault0.String(),
		"wrapAndUnwrapSol":          true,
		"dynamicComputeUnitLimit":   true,
		"useSharedAccounts":         true,
	})
	if err != nil {
		return JupiterSwapPlan{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/swap/v1/swap-instructions", bytes.NewReader(reqBody))
	if err != nil {
		return JupiterSwapPlan{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.APIKey != "" {
		req.Header.Set("x-api-key", c.APIKey)
	}
	res, err := c.httpClient().Do(req)
	if err != nil {
		return JupiterSwapPlan{}, fmt.Errorf("jupiter swap-instructions: %w", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return JupiterSwapPlan{}, fmt.Errorf("jupiter swap-instructions read: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		return JupiterSwapPlan{}, fmt.Errorf("jupiter swap-instructions failed (%d): %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		SetupInstructions           []jupiterInstructionJSON `json:"setupInstructions"`
		SwapInstruction             *jupiterInstructionJSON  `json:"swapInstruction"`
		CleanupInstruction          *jupiterInstructionJSON  `json:"cleanupInstruction"`
		AddressLookupTableAddresses []string                 `json:"addressLookupTableAddresses"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return JupiterSwapPlan{}, fmt.Errorf("jupiter swap-instructions parse: %w", err)
	}
	if parsed.SwapInstruction == nil {
		return JupiterSwapPlan{}, fmt.Errorf("jupiter swap-instructions missing swapInstruction")
	}

	var ixs []squads.Instruction
	for _, s := range parsed.SetupInstructions {
		ix, err := decodeJupiterInstruction(s)
		if err != nil {
			return JupiterSwapPlan{}, err
		}
		ixs = append(ixs, ix)
	}
	swapIx, err := decodeJupiterInstruction(*parsed.SwapInstruction)
	if err != nil {
		return JupiterSwapPlan{}, err
	}
	ixs = append(ixs, swapIx)
	if parsed.CleanupInstruction != nil {
		ix, err := decodeJupiterInstruction(*parsed.CleanupInstruction)
		if err != nil {
			return JupiterSwapPlan{}, err
		}
		ixs = append(ixs, ix)
	}
	return JupiterSwapPlan{
		Instructions: ixs,
		LookupTables: parsed.AddressLookupTableAddresses,
	}, nil
}
