import {
  NATIVE_SOL_MINT,
  SOLANA_USDC_MINT_MAINNET,
  SOLANA_USDT_MINT_MAINNET,
} from "@/lib/solana/constants";
import type { TokenHolding } from "@/lib/solana/token-holdings/types";

import {
  filterHoldingsByCategory,
  selectTopAssetHoldings,
  sumHoldingsUsd,
} from "../model/categorize";
import { buildPromoSlides } from "../model/promo-slides";
import { buildAssetsHref } from "../routes";

function makeHolding(overrides: Partial<TokenHolding>): TokenHolding {
  return {
    mint: "MintDefault111111111111111111111111111111111",
    symbol: "TOK",
    name: "Token",
    balance: 1,
    decimals: 6,
    priceUsd: 1,
    valueUsd: 1,
    imageUrl: null,
    ...overrides,
  };
}

describe("wallet-categories unified assets model", () => {
  const usdc = makeHolding({
    mint: SOLANA_USDC_MINT_MAINNET,
    symbol: "USDC",
    name: "USD Coin",
    balance: 5000,
    priceUsd: 1,
    valueUsd: 5000,
  });
  const usdt = makeHolding({
    mint: SOLANA_USDT_MINT_MAINNET,
    symbol: "USDT",
    name: "Tether",
    balance: 2000,
    priceUsd: 1,
    valueUsd: 2000,
  });
  const sol = makeHolding({
    mint: NATIVE_SOL_MINT,
    symbol: "SOL",
    name: "Solana",
    balance: 10,
    decimals: 9,
    priceUsd: 100,
    valueUsd: 1000,
  });
  const dust = makeHolding({
    mint: "DustMint11111111111111111111111111111111111",
    symbol: "DUST",
    balance: 5,
    priceUsd: 0.1,
    valueUsd: 0.5,
  });
  const zero = makeHolding({
    mint: "ZeroMint11111111111111111111111111111111111",
    symbol: "ZERO",
    balance: 0,
    priceUsd: 50,
    valueUsd: 0,
  });

  it("includes both stablecoins and crypto in the assets category", () => {
    const all = [usdc, sol, usdt];
    expect(filterHoldingsByCategory(all, "assets")).toEqual(all);
    expect(sumHoldingsUsd(filterHoldingsByCategory(all, "assets"))).toBe(8000);
  });

  it("picks up to 3 positive unique-mint holdings ordered by USD value", () => {
    const duplicateUsdc = makeHolding({
      ...usdc,
      balance: 250,
      valueUsd: 250,
    });
    const top = selectTopAssetHoldings(
      [dust, zero, sol, usdc, duplicateUsdc, usdt],
      3,
    );
    expect(top.map((h) => h.symbol)).toEqual(["USDC", "USDT", "SOL"]);
  });

  it("returns an empty list when all holdings have zero balance", () => {
    expect(selectTopAssetHoldings([zero], 3)).toEqual([]);
  });

  it("builds /wallet/assets href with optional source rect", () => {
    expect(buildAssetsHref()).toBe("/wallet/assets");
    expect(
      buildAssetsHref({ x: 16, y: 400, width: 360, height: 96, usd: 8000 }),
    ).toBe("/wallet/assets?sx=16.000&sy=400.000&sw=360.000&sh=96.000&su=8000.00");
  });

  it("orders promo carousel slides for zero vs funded wallets", () => {
    const emptySlides = buildPromoSlides(false);
    expect(emptySlides).toHaveLength(4);
    expect(emptySlides[0]?.id).toBe("first-deposit");

    const fundedSlides = buildPromoSlides(true);
    expect(fundedSlides).toHaveLength(4);
    expect(fundedSlides[0]?.id).toBe("referrals");
  });
});
