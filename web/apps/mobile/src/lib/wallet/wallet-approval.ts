import { AppState } from "react-native";

import type { Signer } from "./signer";
import { WalletSessionError } from "./wallet-session-error";

// The longest a wallet may keep a sign-in waiting. A backstop: MWA has shorter
// limits of its own, direct Seed Vault has none. It has to stay below the five
// minutes for which the server accepts a signed Earn sign-in.
export const APPROVAL_TIMEOUT_MS = 120_000;
// How long the answer may take once the owner is back from the wallet app.
// Closing an MWA session alone can take ten seconds.
export const RETURN_GRACE_MS = 15_000;

// Waits for a wallet's answer without letting a silent wallet app hold a sign-in
// open forever. The request itself cannot be cancelled; an answer that arrives
// after this gave up is dropped here.
export function awaitWalletApproval<T>(
  signer: Signer,
  approval: Promise<T>,
): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    let graceTimer: ReturnType<typeof setTimeout> | undefined;
    const finish = (settle: () => void) => {
      clearTimeout(deadline);
      clearTimeout(graceTimer);
      subscription?.remove();
      settle();
    };
    const expire = () =>
      finish(() => reject(new WalletSessionError("timeout")));
    const deadline = setTimeout(expire, APPROVAL_TIMEOUT_MS);
    // In-app signers never leave the app, so coming back to it says nothing
    // about them.
    const subscription =
      signer.kind === "mwa" || signer.kind === "seed-vault"
        ? AppState.addEventListener("change", (state) => {
            clearTimeout(graceTimer);
            if (state === "active") {
              graceTimer = setTimeout(expire, RETURN_GRACE_MS);
            }
          })
        : null;
    approval.then(
      (value) => finish(() => resolve(value)),
      (error) => finish(() => reject(error)),
    );
  });
}
