const fs = require("node:fs");
const path = require("node:path");
const { withAndroidManifest, withDangerousMod } = require("expo/config-plugins");

const PATCH_MARKER = "// LOYAL_MWA_WALLET_CHOOSER_PATCH";

const IMPORT_ANCHOR = "import android.content.Intent";
const IMPORT_REPLACEMENT = [
  "import android.app.AlertDialog",
  "import android.content.Intent",
  "import android.content.pm.PackageManager",
  "import kotlin.coroutines.resume",
].join("\n");

const LAUNCH_ANCHOR = `                reactApplicationContext.currentActivity?.apply {
                    startActivityForResult(intent, REQUEST_LOCAL_ASSOCIATION)
                } ?: throw NullPointerException(
                    "Could not find a current activity from which to launch a local association"
                )`;

const LAUNCH_REPLACEMENT = `                ${PATCH_MARKER}
                val currentActivity = reactApplicationContext.currentActivity
                    ?: throw NullPointerException(
                        "Could not find a current activity from which to launch a local association"
                    )
                val launchIntent = resolveWalletLaunchIntent(
                    currentActivity,
                    intent,
                    uriPrefix,
                )
                if (launchIntent == null) {
                    Log.d(TAG, "Local association cancelled by user in wallet chooser")
                    finishHeadlessTask(sessionTaskId)
                    cleanup()
                    promise.reject(
                        "Session not established: Local association cancelled by user",
                        LocalAssociationScenario.ConnectionFailedException(
                            "Local association cancelled by user"
                        )
                    )
                    return@launch
                }
                try {
                    currentActivity.startActivityForResult(launchIntent, REQUEST_LOCAL_ASSOCIATION)
                } catch (e: ActivityNotFoundException) {
                    if (uriPrefix != null) {
                        Log.w(TAG, "baseUri association intent not handled, falling back to scheme chooser", e)
                        val fallbackIntent = LocalAssociationIntentCreator.createAssociationIntent(
                            null,
                            localAssociation.port,
                            localAssociation.session
                        )
                        val resolvedFallback = resolveWalletLaunchIntent(
                            currentActivity,
                            fallbackIntent,
                            null,
                        )
                        if (resolvedFallback == null) {
                            finishHeadlessTask(sessionTaskId)
                            cleanup()
                            promise.reject(
                                "Session not established: Local association cancelled by user",
                                LocalAssociationScenario.ConnectionFailedException(
                                    "Local association cancelled by user"
                                )
                            )
                            return@launch
                        }
                        currentActivity.startActivityForResult(resolvedFallback, REQUEST_LOCAL_ASSOCIATION)
                    } else {
                        throw e
                    }
                }`;

const CLEANUP_ANCHOR = "    private fun cleanup() {";

const HELPER_METHOD = `    // When multiple MWA wallets are installed and no baseUri was supplied,
    // prompt with an AlertDialog and target the chosen app via intent.setPackage().
    // This bypasses Android's sticky "Always open with" default while preserving
    // startActivityForResult/onActivityResult (Intent.createChooser can deliver a
    // spurious RESULT_CANCELED after forwarding, aborting the MWA handshake).
    private suspend fun resolveWalletLaunchIntent(
        activity: Activity,
        intent: Intent,
        uriPrefix: Uri?,
    ): Intent? {
        if (uriPrefix != null) return intent
        val pm = activity.packageManager
        @Suppress("DEPRECATION")
        val candidates = pm.queryIntentActivities(intent, PackageManager.MATCH_DEFAULT_ONLY)
            .distinctBy { it.activityInfo.packageName }
            .sortedBy { info ->
                (info.loadLabel(pm)?.toString()?.takeIf { it.isNotBlank() }
                    ?: info.activityInfo.packageName).lowercase()
            }
        if (candidates.size <= 1) {
            if (candidates.size == 1) {
                intent.setPackage(candidates[0].activityInfo.packageName)
            }
            return intent
        }
        val labels = candidates.map { info ->
            info.loadLabel(pm)?.toString()?.takeIf { it.isNotBlank() }
                ?: info.activityInfo.packageName
        }.toTypedArray()
        val selectedPackage = withContext(Dispatchers.Main) {
            suspendCancellableCoroutine<String?> { cont ->
                if (activity.isFinishing || activity.isDestroyed) {
                    if (cont.isActive) cont.resume(null)
                    return@suspendCancellableCoroutine
                }
                val dialog = AlertDialog.Builder(activity)
                    .setTitle("Connect Wallet")
                    .setItems(labels) { _, which ->
                        if (cont.isActive) {
                            cont.resume(candidates[which].activityInfo.packageName)
                        }
                    }
                    .setNegativeButton(android.R.string.cancel) { _, _ ->
                        if (cont.isActive) cont.resume(null)
                    }
                    .setOnCancelListener {
                        if (cont.isActive) cont.resume(null)
                    }
                    .create()
                cont.invokeOnCancellation {
                    activity.runOnUiThread {
                        if (dialog.isShowing) {
                            dialog.dismiss()
                        }
                    }
                }
                dialog.show()
            }
        } ?: return null
        intent.setPackage(selectedPackage)
        return intent
    }

    private fun cleanup() {`;

function addSolanaWalletQuery(manifest) {
  if (!Array.isArray(manifest.queries) || manifest.queries.length === 0) {
    manifest.queries = [{ intent: [] }];
  }
  const hasSolanaWalletQuery = manifest.queries.some((query) =>
    Array.isArray(query.intent) &&
    query.intent.some(
      (intent) =>
        Array.isArray(intent.data) &&
        intent.data.some((d) => d?.$?.["android:scheme"] === "solana-wallet"),
    ),
  );
  if (!hasSolanaWalletQuery) {
    if (!Array.isArray(manifest.queries[0].intent)) {
      manifest.queries[0].intent = [];
    }
    manifest.queries[0].intent.push({
      action: [{ $: { "android:name": "android.intent.action.VIEW" } }],
      category: [{ $: { "android:name": "android.intent.category.BROWSABLE" } }],
      data: [{ $: { "android:scheme": "solana-wallet" } }],
    });
  }
  return manifest;
}

function patchSolanaMobileWalletAdapterKotlin(source) {
  if (source.includes(PATCH_MARKER)) {
    return source;
  }
  if (!source.includes(IMPORT_ANCHOR)) {
    throw new Error(
      "with-mwa-wallet-chooser: could not find import anchor in SolanaMobileWalletAdapterModule.kt",
    );
  }
  if (!source.includes(LAUNCH_ANCHOR)) {
    throw new Error(
      "with-mwa-wallet-chooser: could not find launch anchor in SolanaMobileWalletAdapterModule.kt",
    );
  }
  if (!source.includes(CLEANUP_ANCHOR)) {
    throw new Error(
      "with-mwa-wallet-chooser: could not find cleanup anchor in SolanaMobileWalletAdapterModule.kt",
    );
  }
  return source
    .replace(IMPORT_ANCHOR, IMPORT_REPLACEMENT)
    .replace(LAUNCH_ANCHOR, LAUNCH_REPLACEMENT)
    .replace(CLEANUP_ANCHOR, HELPER_METHOD);
}

const MWA_KOTLIN_REL_PATH = path.join(
  "android",
  "src",
  "main",
  "java",
  "com",
  "solanamobile",
  "mobilewalletadapter",
  "reactnative",
  "SolanaMobileWalletAdapterModule.kt",
);

function resolveMwaModulePath(projectRoot) {
  let dir = path.resolve(projectRoot);
  while (true) {
    const candidate = path.join(
      dir,
      "node_modules",
      "@solana-mobile",
      "mobile-wallet-adapter-protocol",
      MWA_KOTLIN_REL_PATH,
    );
    if (fs.existsSync(candidate)) {
      return candidate;
    }
    const parent = path.dirname(dir);
    if (parent === dir) break;
    dir = parent;
  }
  throw new Error(
    `with-mwa-wallet-chooser: could not locate ${MWA_KOTLIN_REL_PATH} from ${projectRoot}`,
  );
}

function withMwaWalletChooser(config) {
  config = withAndroidManifest(config, (modConfig) => {
    addSolanaWalletQuery(modConfig.modResults.manifest);
    return modConfig;
  });

  config = withDangerousMod(config, [
    "android",
    async (modConfig) => {
      const modulePath = resolveMwaModulePath(modConfig.modRequest.projectRoot);
      const original = fs.readFileSync(modulePath, "utf8");
      const patched = patchSolanaMobileWalletAdapterKotlin(original);
      if (patched !== original) {
        fs.writeFileSync(modulePath, patched, "utf8");
      }
      return modConfig;
    },
  ]);

  return config;
}

withMwaWalletChooser.addSolanaWalletQuery = addSolanaWalletQuery;
withMwaWalletChooser.patchSolanaMobileWalletAdapterKotlin =
  patchSolanaMobileWalletAdapterKotlin;
withMwaWalletChooser.resolveMwaModulePath = resolveMwaModulePath;

module.exports = withMwaWalletChooser;
