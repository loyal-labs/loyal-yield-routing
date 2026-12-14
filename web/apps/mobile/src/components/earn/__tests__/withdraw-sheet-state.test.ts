import { resolveMobileWithdrawState } from "../withdraw-sheet-state";

function source(usd: number) {
  return { amountRaw: String(Math.round(usd * 1_000_000)) };
}

describe("resolveMobileWithdrawState", () => {
  test("MAX stays valid and live-updates when Earn MAX NAV ticks down", () => {
    const before = resolveMobileWithdrawState({
      amount: "",
      availableUsdc: 100.006,
      earnMax: true,
      maxSelected: true,
      selectedSource: null,
      sources: [],
    });
    expect(before.amountInput).toBe("100.01");
    expect(before.isSourceMax).toBe(true);
    expect(before.mode).toBe("full");
    expect(before.insufficientFunds).toBe(false);
    expect(before.disabled).toBe(false);

    const afterTickDown = resolveMobileWithdrawState({
      amount: "",
      availableUsdc: 99.999,
      earnMax: true,
      maxSelected: true,
      selectedSource: null,
      sources: [],
    });
    expect(afterTickDown.amountInput).toBe("100.00");
    expect(afterTickDown.isSourceMax).toBe(true);
    expect(afterTickDown.mode).toBe("full");
    expect(afterTickDown.insufficientFunds).toBe(false);
    expect(afterTickDown.disabled).toBe(false);
  });

  test("sub-cent dust remains visible and withdrawable on MAX", () => {
    const dust = source(0.001585);
    const state = resolveMobileWithdrawState({
      amount: "",
      availableUsdc: 0.001585,
      earnMax: false,
      maxSelected: true,
      selectedSource: dust,
      sources: [dust],
    });
    expect(state.amountInput).toBe("0.001585");
    expect(state.isSourceMax).toBe(true);
    expect(state.mode).toBe("full");
    expect(state.disabled).toBe(false);
  });

  test("typing the rounded displayed balance works on Earn and Earn MAX", () => {
    const earnMax = resolveMobileWithdrawState({
      amount: "1.00",
      availableUsdc: 0.9998,
      earnMax: true,
      maxSelected: false,
      selectedSource: null,
      sources: [],
    });
    expect(earnMax.isSourceMax).toBe(true);
    expect(earnMax.mode).toBe("full");
    expect(earnMax.insufficientFunds).toBe(false);
    expect(earnMax.disabled).toBe(false);

    const earnSource = source(51.028);
    const earn = resolveMobileWithdrawState({
      amount: "51.03",
      availableUsdc: 51.028,
      earnMax: false,
      maxSelected: false,
      selectedSource: earnSource,
      sources: [earnSource],
    });
    expect(earn.isSourceMax).toBe(true);
    expect(earn.mode).toBe("full");
    expect(earn.disabled).toBe(false);

    const earnHalfCent = resolveMobileWithdrawState({
      amount: "1.01",
      availableUsdc: 1.005,
      earnMax: true,
      maxSelected: false,
      selectedSource: null,
      sources: [],
    });
    expect(earnHalfCent.isSourceMax).toBe(true);
    expect(earnHalfCent.disabled).toBe(false);

    const over = resolveMobileWithdrawState({
      amount: "51.04",
      availableUsdc: 51.028,
      earnMax: false,
      maxSelected: false,
      selectedSource: earnSource,
      sources: [earnSource],
    });
    expect(over.isSourceMax).toBe(false);
    expect(over.insufficientFunds).toBe(true);
    expect(over.disabled).toBe(true);
  });

  test("multi-coin Earn MAX caps to selected source and keeps mode partial while preserving isSourceMax", () => {
    const usdc = source(50);
    const usds = source(100);
    // Even if optimistic/cached total is higher than sum(sources) by > $0.01,
    // available stays capped to the picked coin rather than jumping to all coins.
    const state = resolveMobileWithdrawState({
      amount: "",
      availableUsdc: 180,
      earnMax: false,
      maxSelected: true,
      selectedSource: usdc,
      sources: [usdc, usds],
    });
    expect(state.available).toBe(50);
    expect(state.amountInput).toBe("50.00");
    expect(state.amountToWithdraw).toBe(50);
    expect(state.isSourceMax).toBe(true);
    expect(state.mode).toBe("partial");
    expect(state.disabled).toBe(false);
  });

  test("blocks Earn withdrawal cleanly when live sources have not loaded", () => {
    const loading = resolveMobileWithdrawState({
      amount: "",
      availableUsdc: 50,
      earnMax: false,
      maxSelected: true,
      selectedSource: null,
      sources: [],
      sourcesLoading: true,
    });
    expect(loading.disabled).toBe(true);
    expect(loading.ctaLabel).toBe("Loading position…");

    const unavailable = resolveMobileWithdrawState({
      amount: "",
      availableUsdc: 50,
      earnMax: false,
      maxSelected: true,
      selectedSource: null,
      sources: [],
      sourcesLoading: false,
    });
    expect(unavailable.disabled).toBe(true);
    expect(unavailable.ctaLabel).toBe("Position unavailable");
  });
});
