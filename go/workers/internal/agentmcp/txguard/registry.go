package txguard

import (
	"fmt"
	"strings"

	"github.com/solana-foundation/solana-go/v2"
)

var (
	SystemProgramID          = solana.SystemProgramID
	SPLTokenProgramID        = solana.TokenProgramID
	SPLToken2022ProgramID    = solana.MustPublicKeyFromBase58("TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb")
	AssociatedTokenProgramID = solana.SPLAssociatedTokenAccountProgramID
	ComputeBudgetProgramID   = solana.ComputeBudget
	MemoV1ProgramID          = solana.MustPublicKeyFromBase58("Memo1UhkJRfHyvLMcVucJwxXeuD728EqVDDwQDxFMNo")
	MemoV2ProgramID          = solana.MustPublicKeyFromBase58("MemoSq4gqABAXKb96qnH8TysNcWxMyWCqXgDLGmfcHr")
	JupiterV6ProgramID       = solana.MustPublicKeyFromBase58("JUP6LkbZbjS1jKKwapdHNy74zcZ3tLUZoi5QNyVTaV4")
	RelayDepositoryProgramID = solana.MustPublicKeyFromBase58("99vQwtBwYtrqqD9YSXbdum3KBdxPAVxYTaQ3cfnJSrN2")

	USDCMint = solana.MustPublicKeyFromBase58("EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v")
	USDTMint = solana.MustPublicKeyFromBase58("Es9vMFrzaCERmJfrF4H2FYD4KCoNkY11McCe8BenwNYB")
	WSOLMint = solana.MustPublicKeyFromBase58("So11111111111111111111111111111111111111112")
)

type ProgramVerdict struct {
	ProgramID string `json:"programId"`
	Name      string `json:"name"`
	Verified  bool   `json:"verified"`
}

var verifiedPrograms = map[solana.PublicKey]string{
	SystemProgramID:          "System Program",
	SPLTokenProgramID:        "SPL Token",
	SPLToken2022ProgramID:    "SPL Token-2022",
	AssociatedTokenProgramID: "Associated Token Program",
	ComputeBudgetProgramID:   "Compute Budget",
	MemoV1ProgramID:          "SPL Memo",
	MemoV2ProgramID:          "SPL Memo",
	JupiterV6ProgramID:       "Jupiter v6",
	RelayDepositoryProgramID: "Loyal Bridge (Relay)",
}

func ClassifyProgram(programID solana.PublicKey) ProgramVerdict {
	if name, ok := verifiedPrograms[programID]; ok {
		return ProgramVerdict{
			ProgramID: programID.String(),
			Name:      name,
			Verified:  true,
		}
	}
	return ProgramVerdict{
		ProgramID: programID.String(),
		Name:      "Unverified Program",
		Verified:  false,
	}
}

type TokenMeta struct {
	Symbol        string
	Name          string
	Mint          solana.PublicKey
	Decimals      uint8
	TokenProgram  solana.PublicKey
	Verified      bool
	Category      string // stable | crypto | xstock | unverified
	Aliases       []string
}

var curatedTokens = []TokenMeta{
	{Symbol: "USDC", Name: "USD Coin", Mint: USDCMint, Decimals: 6, TokenProgram: SPLTokenProgramID, Verified: true, Category: "stable"},
	{Symbol: "USDT", Name: "Tether USD", Mint: USDTMint, Decimals: 6, TokenProgram: SPLTokenProgramID, Verified: true, Category: "stable"},
	{Symbol: "PYUSD", Name: "PayPal USD", Mint: solana.MustPublicKeyFromBase58("2b1kV6DkPAnxd5ixfnxCpjxmKwqjjaYmCZfHsFu24GXo"), Decimals: 6, TokenProgram: SPLToken2022ProgramID, Verified: true, Category: "stable"},
	{Symbol: "USDG", Name: "Global Dollar", Mint: solana.MustPublicKeyFromBase58("2u1tszSeqZ3qBWF3uNGPFc8TzMk2tdiwknnRMWGWjGWH"), Decimals: 6, TokenProgram: SPLToken2022ProgramID, Verified: true, Category: "stable"},
	{Symbol: "SOL", Name: "Solana", Mint: WSOLMint, Decimals: 9, TokenProgram: SPLTokenProgramID, Verified: true, Category: "crypto", Aliases: []string{"WSOL"}},
	{Symbol: "JitoSOL", Name: "Jito Staked SOL", Mint: solana.MustPublicKeyFromBase58("J1toso1uCk3RLmjorhTtrVwY9HJ7X8V9yYac6Y7kGCPn"), Decimals: 9, TokenProgram: SPLTokenProgramID, Verified: true, Category: "crypto"},
	{Symbol: "WBTC", Name: "Wrapped BTC", Mint: solana.MustPublicKeyFromBase58("3NZ9JMVBmGAqocybic2c7LQCJScmgsAZ6vQqTDzcqmJh"), Decimals: 8, TokenProgram: SPLTokenProgramID, Verified: true, Category: "crypto"},
	{Symbol: "cbBTC", Name: "Coinbase Wrapped BTC", Mint: solana.MustPublicKeyFromBase58("cbbtcf3aa214zXHbiAZQwf4122FBYbraNdFqgw4iMij"), Decimals: 8, TokenProgram: SPLTokenProgramID, Verified: true, Category: "crypto", Aliases: []string{"BTC"}},
	{Symbol: "WETH", Name: "Wrapped Ether", Mint: solana.MustPublicKeyFromBase58("7vfCXTUXx5WJV5JADk17DUJ4ksgau7utNKj4b963voxs"), Decimals: 8, TokenProgram: SPLTokenProgramID, Verified: true, Category: "crypto", Aliases: []string{"ETH"}},
	{Symbol: "LOYAL", Name: "Loyal", Mint: solana.MustPublicKeyFromBase58("LYLikzBQtpa9ZgVrJsqYGQpR3cC1WMJrBHaXGrQmeta"), Decimals: 6, TokenProgram: SPLTokenProgramID, Verified: true, Category: "crypto"},
	// Curated Backed Finance xStocks (Token-2022, 8 decimals)
	{Symbol: "NVDAx", Name: "NVIDIA xStock", Mint: solana.MustPublicKeyFromBase58("Xsc9qvGR1efVDFGLrVsmkzv3qi45LTBjeUKSPmx9qEh"), Decimals: 8, TokenProgram: SPLToken2022ProgramID, Verified: true, Category: "xstock", Aliases: []string{"NVDA", "NVIDIA"}},
	{Symbol: "AAPLx", Name: "Apple xStock", Mint: solana.MustPublicKeyFromBase58("XsbEhLAtcf6HdfpFZ5xEMdqW8nfAvcsP5bdudRLJzJp"), Decimals: 8, TokenProgram: SPLToken2022ProgramID, Verified: true, Category: "xstock", Aliases: []string{"AAPL", "APPLE"}},
	{Symbol: "TSLAx", Name: "Tesla xStock", Mint: solana.MustPublicKeyFromBase58("XsDoVfqeBukxuZHWhdvWHBhgEHjGNst4MLodqsJHzoB"), Decimals: 8, TokenProgram: SPLToken2022ProgramID, Verified: true, Category: "xstock", Aliases: []string{"TSLA", "TESLA"}},
	{Symbol: "SPYx", Name: "S&P 500 xStock", Mint: solana.MustPublicKeyFromBase58("XsoCS1TfEyfFhfvj8EtZ528L3CaKBDBRqRapnBbDF2W"), Decimals: 8, TokenProgram: SPLToken2022ProgramID, Verified: true, Category: "xstock", Aliases: []string{"SPY", "SP500"}},
	{Symbol: "QQQx", Name: "Nasdaq 100 xStock", Mint: solana.MustPublicKeyFromBase58("Xs8S1uUs1zvS2p7iwtsG3b6fkhpvmwz4GYU3gWAmWHZ"), Decimals: 8, TokenProgram: SPLToken2022ProgramID, Verified: true, Category: "xstock", Aliases: []string{"QQQ", "NASDAQ"}},
	{Symbol: "MSTRx", Name: "Strategy xStock", Mint: solana.MustPublicKeyFromBase58("XsP7xzNPvEHS1m6qfanPUGjNmdnmsLKEoNAnHjdxxyZ"), Decimals: 8, TokenProgram: SPLToken2022ProgramID, Verified: true, Category: "xstock", Aliases: []string{"MSTR"}},
	{Symbol: "CRCLx", Name: "Circle xStock", Mint: solana.MustPublicKeyFromBase58("XsueG8BtpquVJX9LVLLEGuViXUungE6WmK5YZ3p3bd1"), Decimals: 8, TokenProgram: SPLToken2022ProgramID, Verified: true, Category: "xstock", Aliases: []string{"CRCL", "CIRCLE"}},
}

var (
	tokensByMint   = map[solana.PublicKey]TokenMeta{}
	tokensBySymbol = map[string]TokenMeta{}
)

func init() {
	for _, tok := range curatedTokens {
		tokensByMint[tok.Mint] = tok
		tokensBySymbol[strings.ToUpper(tok.Symbol)] = tok
		for _, alias := range tok.Aliases {
			tokensBySymbol[strings.ToUpper(alias)] = tok
		}
	}
}

func LookupMint(mint solana.PublicKey) (TokenMeta, bool) {
	tok, ok := tokensByMint[mint]
	return tok, ok
}

// ResolveToken resolves a curated symbol/alias (including xStocks) or verified
// mint. Unknown symbols are rejected to prevent spoofed lookalike tokens;
// unverified mints require an explicit base58 mint plus allowUnverified=true.
func ResolveToken(symbolOrMint string, allowUnverified bool) (TokenMeta, error) {
	raw := strings.TrimSpace(symbolOrMint)
	if raw == "" {
		return TokenMeta{}, fmt.Errorf("missing token symbol or mint")
	}
	if tok, ok := tokensBySymbol[strings.ToUpper(raw)]; ok {
		return tok, nil
	}
	if pk, err := solana.PublicKeyFromBase58(raw); err == nil {
		if tok, ok := tokensByMint[pk]; ok {
			return tok, nil
		}
		if !allowUnverified {
			return TokenMeta{}, fmt.Errorf("unverified mint %s requires explicit allow_unverified=true", pk.String())
		}
		return TokenMeta{
			Symbol:       shortKey(pk),
			Name:         "Unverified Token",
			Mint:         pk,
			Decimals:     6,
			TokenProgram: SPLTokenProgramID,
			Verified:     false,
			Category:     "unverified",
		}, nil
	}
	return TokenMeta{}, fmt.Errorf("token %q is not on Loyal's verified or xStocks allowlist; pass an explicit base58 mint with allow_unverified=true if intentional", raw)
}

func shortKey(pk solana.PublicKey) string {
	s := pk.String()
	if len(s) <= 10 {
		return s
	}
	return s[:4] + "…" + s[len(s)-4:]
}

func CuratedTokenCatalog() []TokenMeta {
	out := make([]TokenMeta, len(curatedTokens))
	copy(out, curatedTokens)
	return out
}
