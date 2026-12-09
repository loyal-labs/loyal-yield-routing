import fs from "node:fs";
import path from "node:path";

// eslint-disable-next-line @typescript-eslint/no-require-imports
const plugin = require("../../../../plugins/with-mwa-wallet-chooser");

describe("with-mwa-wallet-chooser Expo config plugin", () => {
  it("adds a solana-wallet intent query to AndroidManifest idempotently", () => {
    const manifest: { queries?: unknown[] } = {};

    plugin.addSolanaWalletQuery(manifest);
    plugin.addSolanaWalletQuery(manifest);

    expect(manifest.queries).toHaveLength(1);
    const firstQuery = manifest.queries![0] as {
      intent: {
        action: { $: { "android:name": string } }[];
        category: { $: { "android:name": string } }[];
        data: { $: { "android:scheme": string } }[];
      }[];
    };
    expect(firstQuery.intent).toHaveLength(1);
    expect(firstQuery.intent[0].action[0].$["android:name"]).toBe(
      "android.intent.action.VIEW",
    );
    expect(firstQuery.intent[0].category[0].$["android:name"]).toBe(
      "android.intent.category.BROWSABLE",
    );
    expect(firstQuery.intent[0].data[0].$["android:scheme"]).toBe(
      "solana-wallet",
    );
  });

  it("preserves existing manifest queries while appending solana-wallet", () => {
    const manifest = {
      queries: [
        {
          intent: [
            {
              action: [{ $: { "android:name": "android.intent.action.VIEW" } }],
              data: [{ $: { "android:scheme": "https" } }],
            },
          ],
        },
      ],
    };

    plugin.addSolanaWalletQuery(manifest);

    expect(manifest.queries[0].intent).toHaveLength(2);
  });

  it("patches the installed SolanaMobileWalletAdapterModule.kt cleanly and idempotently", () => {
    const projectRoot = path.resolve(__dirname, "../../../..");
    const modulePath = plugin.resolveMwaModulePath(projectRoot);
    const original = fs.readFileSync(modulePath, "utf8");

    const patchedOnce = plugin.patchSolanaMobileWalletAdapterKotlin(original);
    const patchedTwice = plugin.patchSolanaMobileWalletAdapterKotlin(patchedOnce);

    expect(patchedOnce).toContain("// LOYAL_MWA_WALLET_CHOOSER_PATCH");
    expect(patchedOnce).toContain("import android.app.AlertDialog");
    expect(patchedOnce).toContain("import android.content.pm.PackageManager");
    expect(patchedOnce).toContain("import kotlin.coroutines.resume");
    expect(patchedOnce).toContain("resolveWalletLaunchIntent(");
    expect(patchedOnce).toContain("intent.setPackage(selectedPackage)");
    expect(patchedOnce).not.toContain("Intent.createChooser(");
    expect(patchedTwice).toBe(patchedOnce);
  });
});
