import { describe, expect, test } from "bun:test";

import { resolveEarnMaxWithdrawState } from "./earn-max-withdraw-state";

describe("resolveEarnMaxWithdrawState", () => {
  test("handles sub-half-cent dust when MAX is clicked or typed", () => {
    const clicked = resolveEarnMaxWithdrawState({
      amount: "",
      balanceUsd: 0.004,
      hasPendingWithdrawal: false,
      isMaxSelected: true,
    });
    expect(clicked.amountInputValue).toBe("0.004000");
    expect(clicked.amountLabel).toBe("0.004000");
    expect(clicked.useMax).toBe(true);
    expect(clicked.isInsufficient).toBe(false);
    expect(clicked.isValidAmount).toBe(true);

    const typed = resolveEarnMaxWithdrawState({
      amount: "0.004",
      balanceUsd: 0.004,
      hasPendingWithdrawal: false,
      isMaxSelected: false,
    });
    expect(typed.useMax).toBe(true);
    expect(typed.isValidAmount).toBe(true);
  });

  test("stays valid and updates live if NAV ticks down while MAX is selected", () => {
    const beforeRefresh = resolveEarnMaxWithdrawState({
      amount: "",
      balanceUsd: 100.006,
      hasPendingWithdrawal: false,
      isMaxSelected: true,
    });
    expect(beforeRefresh.amountInputValue).toBe("100.01");
    expect(beforeRefresh.useMax).toBe(true);
    expect(beforeRefresh.isInsufficient).toBe(false);

    const afterNavDrop = resolveEarnMaxWithdrawState({
      amount: "",
      balanceUsd: 100.004,
      hasPendingWithdrawal: false,
      isMaxSelected: true,
    });
    expect(afterNavDrop.amountInputValue).toBe("100.00");
    expect(afterNavDrop.useMax).toBe(true);
    expect(afterNavDrop.isInsufficient).toBe(false);
    expect(afterNavDrop.isValidAmount).toBe(true);
  });

  test("treats typing either floored cents or rounded display cents as max without stranding dust", () => {
    const typedFloored = resolveEarnMaxWithdrawState({
      amount: "100.00",
      balanceUsd: 100.006,
      hasPendingWithdrawal: false,
      isMaxSelected: false,
    });
    expect(typedFloored.useMax).toBe(true);
    expect(typedFloored.isValidAmount).toBe(true);

    const typedRounded = resolveEarnMaxWithdrawState({
      amount: "100.01",
      balanceUsd: 100.006,
      hasPendingWithdrawal: false,
      isMaxSelected: false,
    });
    expect(typedRounded.useMax).toBe(true);
    expect(typedRounded.isInsufficient).toBe(false);
    expect(typedRounded.isValidAmount).toBe(true);

    const typedRoundedDollar = resolveEarnMaxWithdrawState({
      amount: "1.00",
      balanceUsd: 0.9998,
      hasPendingWithdrawal: false,
      isMaxSelected: false,
    });
    expect(typedRoundedDollar.useMax).toBe(true);
    expect(typedRoundedDollar.isValidAmount).toBe(true);

    const typedHalfCent = resolveEarnMaxWithdrawState({
      amount: "1.01",
      balanceUsd: 1.005,
      hasPendingWithdrawal: false,
      isMaxSelected: false,
    });
    expect(typedHalfCent.useMax).toBe(true);
    expect(typedHalfCent.isValidAmount).toBe(true);
  });

  test("rejects genuinely over-balance amounts and keeps true partial amounts partial", () => {
    const over = resolveEarnMaxWithdrawState({
      amount: "100.02",
      balanceUsd: 100.006,
      hasPendingWithdrawal: false,
      isMaxSelected: false,
    });
    expect(over.useMax).toBe(false);
    expect(over.isInsufficient).toBe(true);
    expect(over.isValidAmount).toBe(false);

    const partial = resolveEarnMaxWithdrawState({
      amount: "50",
      balanceUsd: 100.006,
      hasPendingWithdrawal: false,
      isMaxSelected: false,
    });
    expect(partial.useMax).toBe(false);
    expect(partial.isInsufficient).toBe(false);
    expect(partial.isValidAmount).toBe(true);
  });

  test("blocks submission when a withdrawal is already pending", () => {
    const pending = resolveEarnMaxWithdrawState({
      amount: "",
      balanceUsd: 100,
      hasPendingWithdrawal: true,
      isMaxSelected: true,
    });
    expect(pending.isValidAmount).toBe(false);
  });
});
