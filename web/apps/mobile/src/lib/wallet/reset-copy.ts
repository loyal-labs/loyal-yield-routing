import type { Signer } from "./signer";

export type ResetWalletCopy = {
  cellTitle: string;
  alertTitle: string;
  alertMessage: string;
  confirmLabel: string;
};

export type ForgotPasscodeCopy = {
  buttonLabel: string;
  alertTitle: string;
  alertMessage: string;
  confirmLabel: string;
};

export function getResetWalletCopy(
  kind: Signer["kind"] | null | undefined,
): ResetWalletCopy {
  switch (kind) {
    case "local":
      return {
        cellTitle: "Reset Wallet",
        alertTitle: "Reset Wallet",
        alertMessage:
          "This will permanently delete your wallet from this device. Make sure you have backed up your secret key. This action cannot be undone.",
        confirmLabel: "Reset",
      };
    case "privy":
      return {
        cellTitle: "Sign Out",
        alertTitle: "Sign Out",
        alertMessage:
          "You'll be signed out on this device. Your wallet stays linked to your account and you can sign back in anytime.",
        confirmLabel: "Sign Out",
      };
    case "mwa":
    case "deeplink":
    case "seed-vault":
      return {
        cellTitle: "Disconnect Wallet",
        alertTitle: "Disconnect Wallet",
        alertMessage:
          "This disconnects your wallet from Loyal on this device. Your keys stay safely in your wallet app, and you can reconnect anytime.",
        confirmLabel: "Disconnect",
      };
    default:
      return {
        cellTitle: "Reset Wallet",
        alertTitle: "Reset Wallet",
        alertMessage: "This will remove your wallet session from this device.",
        confirmLabel: "Reset",
      };
  }
}

export function getForgotPasscodeCopy(
  kind: Exclude<Signer["kind"], "local">,
): ForgotPasscodeCopy {
  if (kind === "privy") {
    return {
      buttonLabel: "Forgot PIN? Sign out",
      alertTitle: "Sign Out",
      alertMessage:
        "Signing out removes your app PIN on this device. Your wallet stays linked to your account and you can sign back in anytime.",
      confirmLabel: "Sign Out",
    };
  }
  return {
    buttonLabel: "Forgot PIN? Disconnect wallet",
    alertTitle: "Disconnect Wallet",
    alertMessage:
      "Disconnecting removes your app PIN on this device. Your keys stay safely in your wallet app, and you can reconnect anytime.",
    confirmLabel: "Disconnect",
  };
}
