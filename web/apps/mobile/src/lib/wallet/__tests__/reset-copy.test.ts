import { getForgotPasscodeCopy, getResetWalletCopy } from "../reset-copy";

describe("getResetWalletCopy", () => {
  it("warns about backing up the secret key only for local keypair wallets", () => {
    const copy = getResetWalletCopy("local");
    expect(copy.cellTitle).toBe("Reset Wallet");
    expect(copy.alertTitle).toBe("Reset Wallet");
    expect(copy.confirmLabel).toBe("Reset");
    expect(copy.alertMessage).toMatch(/secret key/i);
  });

  it("uses Sign Out copy without a secret-key warning for Privy wallets", () => {
    const copy = getResetWalletCopy("privy");
    expect(copy.cellTitle).toBe("Sign Out");
    expect(copy.alertTitle).toBe("Sign Out");
    expect(copy.confirmLabel).toBe("Sign Out");
    expect(copy.alertMessage).not.toMatch(/secret key/i);
    expect(copy.alertMessage).toMatch(/sign back in/i);
  });

  it.each(["mwa", "deeplink", "seed-vault"] as const)(
    "uses Disconnect Wallet copy without a secret-key warning for %s wallets",
    (kind) => {
      const copy = getResetWalletCopy(kind);
      expect(copy.cellTitle).toBe("Disconnect Wallet");
      expect(copy.alertTitle).toBe("Disconnect Wallet");
      expect(copy.confirmLabel).toBe("Disconnect");
      expect(copy.alertMessage).not.toMatch(/secret key/i);
      expect(copy.alertMessage).toMatch(/wallet app/i);
    },
  );

  it("returns a safe neutral fallback when wallet kind is unknown", () => {
    const copy = getResetWalletCopy(undefined);
    expect(copy.alertMessage).not.toMatch(/secret key/i);
  });
});

describe("getForgotPasscodeCopy", () => {
  it("offers Sign Out recovery for locked Privy wallets", () => {
    const copy = getForgotPasscodeCopy("privy");
    expect(copy.buttonLabel).toMatch(/sign out/i);
    expect(copy.confirmLabel).toBe("Sign Out");
    expect(copy.alertMessage).not.toMatch(/secret key/i);
  });

  it.each(["mwa", "deeplink", "seed-vault"] as const)(
    "offers Disconnect Wallet recovery for locked %s wallets",
    (kind) => {
      const copy = getForgotPasscodeCopy(kind);
      expect(copy.buttonLabel).toMatch(/disconnect/i);
      expect(copy.confirmLabel).toBe("Disconnect");
      expect(copy.alertMessage).not.toMatch(/secret key/i);
    },
  );
});
