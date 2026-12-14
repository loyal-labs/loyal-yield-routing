import { describe, expect, test } from "bun:test";

import {
  computeMaxSpendableAmount,
  computeSolSwapMaxReserveSol,
  floorToDecimals,
  formatFlooredCents,
  formatFlooredDecimals,
  formatMaxWithdrawLabel,
  isNativeSolAsset,
  NATIVE_SOL_MINT_ADDRESS,
  SOL_RENT_EXEMPT_MINIMUM_LAMPORTS,
  SOL_SEND_MAX_RESERVE_LAMPORTS,
  SOL_SEND_MAX_RESERVE_SOL,
  SOL_WALLET_MIN_KEEP_LAMPORTS,
} from "./max-amount";

describe("max-amount flooring helpers", () => {
  test("preserves exact decimals affected by IEEE-754 multiplication noise", () => {
    expect(formatFlooredCents(1.13)).toBe("1.13");
    expect(formatFlooredCents(1.15)).toBe("1.15");
    expect(formatFlooredCents(2.3)).toBe("2.30");
    expect(formatFlooredCents(4.14)).toBe("4.14");
    expect(formatFlooredCents(19.99)).toBe("19.99");
    expect(formatFlooredDecimals(1.000005, 6, { trimTrailingZeros: true })).toBe(
      "1.000005"
    );
  });

  test("never rounds up past the real balance", () => {
    expect(formatFlooredCents(10.009999)).toBe("10.00");
    expect(formatFlooredCents(10.0099999)).toBe("10.00");
    expect(formatFlooredCents(10.009999999999998)).toBe("10.00");
    expect(formatFlooredCents(0.9998)).toBe("0.99");
    expect(formatFlooredDecimals(1.2345678, 6, { trimTrailingZeros: true })).toBe(
      "1.234567"
    );
    expect(floorToDecimals(0.0000005, 6)).toBe(0);
    expect(formatFlooredDecimals(0.0000005, 9, { trimTrailingZeros: true })).toBe(
      "0.0000005"
    );
  });

  test("formats MAX withdraw labels for rounded cents and sub-cent dust", () => {
    expect(formatMaxWithdrawLabel(0.9998)).toBe("1.00");
    expect(formatMaxWithdrawLabel(51.028)).toBe("51.03");
    expect(formatMaxWithdrawLabel(0.001585)).toBe("0.001585");
    expect(formatMaxWithdrawLabel(0)).toBe("0");
  });
});

describe("SOL MAX reserves and spendable computation", () => {
  test("Send MAX reserve stays above Solana rent exemption and Earn fee floor", () => {
    const remainingAfterBaseFee = SOL_SEND_MAX_RESERVE_LAMPORTS - 5_000;
    expect(remainingAfterBaseFee).toBeGreaterThan(SOL_RENT_EXEMPT_MINIMUM_LAMPORTS);
    expect(remainingAfterBaseFee).toBeGreaterThanOrEqual(
      SOL_WALLET_MIN_KEEP_LAMPORTS
    );
  });

  test("Swap MAX reserve covers wallet floor plus estimate or fallback ATA rent", () => {
    expect(computeSolSwapMaxReserveSol({ destinationAtaExists: false })).toBe(
      0.005
    );
    expect(computeSolSwapMaxReserveSol({ destinationAtaExists: true })).toBe(
      0.003
    );
    expect(
      computeSolSwapMaxReserveSol({
        destinationAtaExists: false,
        estimatedTotalLamports: 2_089_280,
      })
    ).toBeCloseTo(3_139_280 / 1e9, 9);
  });

  test("isNativeSolAsset checks mint when available and ignores spoofed SOL symbols", () => {
    expect(
      isNativeSolAsset({ mint: NATIVE_SOL_MINT_ADDRESS, symbol: "SOL" })
    ).toBe(true);
    expect(
      isNativeSolAsset({
        mint: "FakeSo1111111111111111111111111111111111111",
        symbol: "SOL",
      })
    ).toBe(false);
    expect(isNativeSolAsset({ symbol: "SOL" })).toBe(true);
    expect(isNativeSolAsset({ symbol: "USDC" })).toBe(false);
  });

  test("computeMaxSpendableAmount never exceeds spendable balance in token or USD mode", () => {
    // 9-decimal token that previously rounded UP with .toFixed(6)
    const tokenMax = computeMaxSpendableAmount({
      balance: 1.2345678,
      decimals: 6,
      inUsd: false,
      isNativeSol: false,
    });
    expect(tokenMax.inputValue).toBe("1.234567");
    expect(tokenMax.tokenAmount).toBeLessThanOrEqual(1.2345678);

    // USD mode that previously rounded UP with .toFixed(2)
    const usdMax = computeMaxSpendableAmount({
      balance: 10.006,
      decimals: 6,
      inUsd: true,
      isNativeSol: false,
      usdPrice: 1,
    });
    expect(usdMax.inputValue).toBe("10.00");
    expect(usdMax.tokenAmount).toBeLessThanOrEqual(10.006);

    // SOL send MAX with non-zero 7th-9th decimal places keeps rent-exempt floor
    const solBalance = 0.1000005;
    const solSendMax = computeMaxSpendableAmount({
      balance: solBalance,
      decimals: 6,
      inUsd: false,
      isNativeSol: true,
      solReserveSol: SOL_SEND_MAX_RESERVE_SOL,
    });
    expect(solSendMax.inputValue).toBe("0.09895");
    const leftoverLamports = Math.round(
      (solBalance - solSendMax.tokenAmount) * 1e9 - 5_000
    );
    expect(leftoverLamports).toBeGreaterThanOrEqual(SOL_WALLET_MIN_KEEP_LAMPORTS);

    // SOL send MAX in USD mode never breaches reserve either
    const solUsdMax = computeMaxSpendableAmount({
      balance: 0.1000005,
      decimals: 6,
      inUsd: true,
      isNativeSol: true,
      solReserveSol: SOL_SEND_MAX_RESERVE_SOL,
      usdPrice: 150,
    });
    expect(solUsdMax.tokenAmount).toBeLessThanOrEqual(
      0.1000005 - SOL_SEND_MAX_RESERVE_SOL
    );

    // Tiny SOL balance below reserve returns empty instead of invalid send
    expect(
      computeMaxSpendableAmount({
        balance: 0.001,
        decimals: 6,
        inUsd: false,
        isNativeSol: true,
        solReserveSol: SOL_SEND_MAX_RESERVE_SOL,
      })
    ).toEqual({ inputValue: "", tokenAmount: 0 });
  });
});
