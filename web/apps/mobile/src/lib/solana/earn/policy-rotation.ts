import type { DepositWirePreparedOperation } from "@loyal-labs/api";
import {
  normalizeLoyalCluster,
  resolveLoyalClusterForSolanaEnv,
} from "@loyal-labs/actions";
import {
  hydratePreparedOperation,
  type WirePreparedLoyalSmartAccountsOperation,
} from "@loyal-labs/smart-account-vaults";

import { getConnection, getSolanaEnv } from "@/lib/solana/rpc/connection";
import type { Signer } from "@/lib/wallet/signer";

import { withConnectionRetry } from "./connection-retry";
import { type EarnIdleUsdcChoice, prepareEarnPolicyRotation } from "./earn-api";
import { signAndSendPreparedOperations } from "./send-prepared";

const ROTATION_NETWORK_MESSAGE =
  "We couldn't reach the network to prepare the security update. Nothing changed — check your connection and try again.";

export type EarnPolicyRotationResult = {
  // Empty when the server found nothing left to rotate.
  signatures: string[];
};

function hydrate(wire: DepositWirePreparedOperation) {
  return hydratePreparedOperation(
    wire as unknown as WirePreparedLoyalSmartAccountsOperation,
  );
}

// Moves the wallet's Earn policies off a retired router key: the server builds
// the rotation (remove the retired policies, install a pair for the current
// key) and the owner signs it. Transactions land strictly in order, so a
// failure part-way leaves a state the next prepare resumes from. Shared by the
// explicit "Required security update" flow and the deposit fallback.
export async function executeEarnPolicyRotation(
  signer: Signer,
  idleUsdc?: EarnIdleUsdcChoice,
): Promise<EarnPolicyRotationResult> {
  const walletAddress = signer.publicKey.toBase58();
  const rotation = await withConnectionRetry(
    "policy rotation prepare",
    ROTATION_NETWORK_MESSAGE,
    () => prepareEarnPolicyRotation(walletAddress, idleUsdc),
  );
  const transactions = rotation?.transactions ?? [];
  if (!rotation || transactions.length === 0) {
    return { signatures: [] };
  }

  const preparedCluster = rotation.persistence?.cluster;
  if (
    preparedCluster &&
    normalizeLoyalCluster(preparedCluster) !==
      resolveLoyalClusterForSolanaEnv(getSolanaEnv())
  ) {
    throw new Error(
      "This security update was prepared for another network. Switch networks and try again.",
    );
  }
  for (const transaction of transactions) {
    if (transaction.operation.payer !== walletAddress) {
      throw new Error(
        "The security update names another fee payer. Nothing was signed.",
      );
    }
  }

  const sent = await signAndSendPreparedOperations({
    connection: getConnection(),
    signer,
    operations: transactions.map((transaction) =>
      hydrate(transaction.operation),
    ),
  });
  return { signatures: sent.map((landed) => landed.signature) };
}
