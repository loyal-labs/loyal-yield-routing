import { expect, test } from "bun:test";

import {
  getEarnDepositUserErrorMessage,
  prepareEarnPolicyRotationOnServer,
} from "./use-smart-account-sidebar-data";

const answer = (status: number, body: unknown) =>
  (async () => Response.json(body, { status })) as unknown as typeof fetch;

test("asks the server for what the owner chose", async () => {
  const urls: string[] = [];
  const record = (async (url: string) => {
    urls.push(url);
    return Response.json({ error: { code: "x", message: "x" } }, { status: 409 });
  }) as unknown as typeof fetch;
  await prepareEarnPolicyRotationOnServer("keep", record).catch(() => null);
  expect(urls).toEqual([
    "/api/smart-accounts/earn/policy/rotate/prepare?idleUsdc=keep",
  ]);
});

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
      "return",
      answer(409, { error: { code, message } })
    ).catch((error: unknown) => error);

    expect((refusal as Error).message).toBe(message);
    expect(getEarnDepositUserErrorMessage(refusal)).toBe(message);
  });
}
