import { expect, test } from "bun:test";

import {
  getEarnDepositUserErrorMessage,
  prepareEarnPolicyRotationOnServer,
} from "./use-smart-account-sidebar-data";

const answer = (status: number, body: unknown) =>
  (async () => Response.json(body, { status })) as unknown as typeof fetch;

// The security card shows the message of the thrown error, and a deposit that
// ran into the rotation shows what getEarnDepositUserErrorMessage makes of it.
for (const [code, message] of [
  [
    "insufficient_native_sol",
    "The Earn security update needs about 0.0033 SOL in your wallet for network fees and account rent. Add at least 0.0021 SOL and try again. Nothing was changed.",
  ],
  [
    "autodeposit_not_portable",
    "This security update can't keep your Autodeposit. Delete Autodeposit in Earn, run the update, then set it up again. Nothing was changed.",
  ],
]) {
  test(`shows the server's ${code} refusal as it is, before any signature`, async () => {
    const refusal = await prepareEarnPolicyRotationOnServer(
      answer(409, { error: { code, message } })
    ).catch((error: unknown) => error);

    expect((refusal as Error).message).toBe(message);
    expect(getEarnDepositUserErrorMessage(refusal)).toBe(message);
  });
}
