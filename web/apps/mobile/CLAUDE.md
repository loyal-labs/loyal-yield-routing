# Mobile App — CLAUDE.md

## Overview

Expo React Native mobile app for Loyal. Uses Expo SDK 54, React Native 0.81, Expo Router (file-based routing), and NativeWind v5 (Tailwind CSS) for styling.

## Commands

```bash
npx expo start --clear     # Start dev server (requires dev client build)
npx expo lint              # ESLint
npm test                   # Jest unit tests
```

### EAS Build Profiles

```bash
# Dev client for iOS simulator
npx eas build --profile development-simulator --platform ios

# Dev client for physical device (internal distribution)
npx eas build --profile development --platform ios

# Preview APK (Android, internal distribution)
npx eas build --profile preview --platform android

# Standalone dApp Store test APK, installed alongside production as Loyal (Dev)
npx eas build --profile dapp-store-development --platform android

# Production build
npx eas build --profile production --platform all
```

`dapp-store-development` inherits the preview/mainnet configuration and bundles
JavaScript (no Metro connection required). It uses `com.loyal.app.dev`, remote
development signing credentials, and its own update channel; it does not publish
to the dApp Store or update the production channel.

Android 0.6.0 releases use the existing `production` profile for the Play Store
AAB (`com.askloyal.app`) and `dapp-store` for the APK (`com.loyal.app`). Pass
`--auto-submit` with the Play Store build to reuse the existing submission
configuration; the previous release was submitted to the internal testing track.
The dApp Store profile produces an APK file without a store submission.

These profiles and `dapp-store-development` pin Bun 1.3.11. The mobile
`eas-build-pre-install` hook installs the parent `web/` workspace with its frozen
lockfile so shared packages resolve in the monorepo before the mobile install.
The mirror generator removes this monorepo-only hook from the standalone mobile
mirror, where EAS installs the app's dependencies directly. The source hook also
skips the parent install when no parent workspace lockfile exists.
The new PostHog binaries use runtime `0.6.0-posthog-v1` for production and
standalone dev Seeker, and `0.6.0-dev-posthog-v1` for the other development
variants. The bridge-only Seeker build 12 receives updates on `0.6.0`.
Both PostHog runtimes require a new binary with the replay plugin.

## Architecture

### Directory Structure

```
mobile/
  app/                     # Expo Router file-based routes
    _layout.tsx            # Root layout (fonts, splash, navigation)
    index.tsx              # Home screen (chat list)
    +not-found.tsx         # 404 screen
    wallet/                # Wallet category screens
    summaries/             # Summary detail screens
  src/
    components/            # Reusable UI components
      summaries/           # Summaries feature components
    config/
      env.ts               # Environment config (API base URL)
    hooks/                 # Custom hooks
    services/
      api.ts               # API client (fetch from the loyal-web apiBaseUrl)
      notifications.ts     # Push notification setup
    tw/                    # NativeWind/Tailwind utility wrappers
    global.css             # Tailwind CSS entry
    types/                 # Type declarations (SVG, etc.)
  assets/                  # Images, icons, fonts, animations
```

### Auth

Privy (`@privy-io/expo`) is the identity layer; `src/components/wallet/PrivyProviderRoot.tsx` mounts it when `EXPO_PUBLIC_PRIVY_APP_ID` is set. Sign-in in `OnboardingGate` is email, Google, Apple (iOS), or a Seeker / MWA / deeplink wallet via SIWS. Email and OAuth users sign with the Privy embedded wallet (`PrivyEmbeddedSigner`). Wallet users keep their legacy signer; `src/lib/wallet/privy-migration.ts` links that signer to a Privy user on first unlock by signing a SIWS message, never blocks the app, and retries on the next launch if declined or offline. The Loyal session comes from `POST /api/auth/privy/complete` on `apiBaseUrl` (loyal-web, default `https://next.askloyal.com`, the one API base for content, Earn and push).
# failed: doc still described create/import keypair onboarding after the Privy switch (2026-09-09)

# outcome: rewritten to match the shipped auth flow

# recurred: 0

### Local wallet upgrades and recovery

Legacy biometric login uses `wallet_biometric_password`, a SecureStore record
protected by biometric authentication. Keep it through PIN unlocks and native
module failures. Remove it only after a subsequent hardware biometric unlock
opens the persisted key to the same wallet. Checking the enabled flag must not
read the protected PIN or trigger an authentication prompt.

Enabling biometrics requests one approval: Android authenticates encryption,
while iOS encrypts with the public key and authenticates one verification
decrypt. Verify the stored wrapped bytes match before enabling; do not add
immediate verification decrypts on Android, which each open another prompt.
Keep the existing per-operation native authentication requirements unchanged.

Canceled or failed hardware reads are retryable; only an explicitly invalidated
key opens recovery. Recovery reuses the import screen without resetting the
wallet, rejects a different wallet's key before any storage writes, and clears
old biometric credentials only after the replacement wallet has been stored.

### Key Conventions

- **Path alias**: `@/*` maps to `./src/*` (configured in `tsconfig.json` and `jest.config.js`)
- **Shared packages**:
  - `@loyal-labs/shared` for generic shared types such as summaries
  - `@loyal-labs/grid-core` for runtime-agnostic Grid auth/domain helpers
- **API layer**: All API calls go through `src/services/api.ts`, which reads base URL from `src/config/env.ts`
- **Styling**: NativeWind v5 (Tailwind CSS v4) — use `className` prop on components from `src/tw/` wrappers
- **SVGs**: Imported as React components via `react-native-svg-transformer` (configured in `metro.config.js`)
- **Animations**: Lottie via `@lottiefiles/dotlottie-react` and `lottie-react-native`

### Environment Variables

Expo uses `EXPO_PUBLIC_` prefix for client-accessible env vars.

**Local development** (`.env`, gitignored):

```env
EXPO_PUBLIC_API_BASE_URL=https://next.askloyal.com
EXPO_PUBLIC_GRID_AUTH_BASE_URL=https://auth.askloyal.com
EXPO_PUBLIC_SOLANA_ENV=mainnet
```

- `EXPO_PUBLIC_API_BASE_URL` selects loyal-web, the one API server for content,
  Earn and push; its fallback and every EAS build profile use
  `https://next.askloyal.com`. This selects loyal-web, including its proxy for
  routes still owned by Next. Profile edits take effect in subsequent builds;
  they do not change installed apps or publish an OTA update.
- `EXPO_PUBLIC_GRID_AUTH_BASE_URL` selects the passkey auth domain; its fallback
  is `https://auth.askloyal.com`.
- `EXPO_PUBLIC_SOLANA_ENV` selects the Solana cluster.
- `EXPO_PUBLIC_VERCEL_PROTECTION_BYPASS` is optional and is sent only when
  testing a protected preview deployment.
- `EXPO_PUBLIC_PRIVY_APP_ID` and `EXPO_PUBLIC_PRIVY_CLIENT_ID` identify the Privy app (shared with web) and its mobile app client. Both are public and set in every `eas.json` profile; when unset, Privy sign-in is disabled and only existing legacy wallets work.

# failed: env list lacked the Privy ids when they were added (2026-09-09)

# outcome: listed with the same wording as env.ts

# recurred: 0

- Set `EXPO_PUBLIC_POSTHOG_KEY` to the publishable mobile project key in the EAS environment. `EXPO_PUBLIC_POSTHOG_HOST` defaults to `https://us.i.posthog.com`. A missing key or the disabled analytics switch skips collection. The existing mobile wallet ID determines the replay cohort across sessions and devices. Enable **Record user sessions** in that PostHog project for recordings on native iOS and Android builds.
- Replay pauses while the PIN pad is mounted; keep tap capture limited to iOS (`captureTouches: Platform.OS === "ios"`).
# failed: PostHog Android SDK can record tap coordinates inside masked PIN views while a pause is pending or if it fails (2026-12-13)
# outcome: Android session replays exclude tap coordinates while iOS keeps tap capture
# recurred: 0
- `EXPO_PUBLIC_ONESIGNAL_APP_ID` configures push notifications. Public environment variables are embedded when the JavaScript bundle is generated.
- `src/config/env.ts` provides a hardcoded fallback when a variable is unset
- Non-public env vars (no `EXPO_PUBLIC_` prefix) are build-time only, not embedded in the JS bundle
- Mobile should call the passkey auth domain via `EXPO_PUBLIC_GRID_AUTH_BASE_URL`; do not import browser/WebAuthn flow code from `passkey`

### Metro Configuration

- Custom `metro.config.js` extends Expo defaults with:
  - **Monorepo support**: `watchFolders` includes `../../packages/shared`
  - **SVG transformer**: `.svg` files treated as source (React components), not assets
  - **NativeWind**: `withNativewind()` wrapper for Tailwind CSS processing

### Testing

- Jest with `ts-jest` preset, `node` test environment
- Path aliases mirrored in `jest.config.js` `moduleNameMapper`
- Test files co-located: `src/**/__tests__/*.test.ts`

### Build Configuration

- **EAS project**: `loyal-labs/loyal-app` (ID: `7ecfef22-fa74-4fc9-b2f1-bf80acb81401`)
- **App variant**: `APP_VARIANT=development` gives separate bundle ID (`com.loyal.app.dev`) and name ("Loyal (Dev)")
- **New Architecture**: Enabled (`newArchEnabled: true`)
- **React Compiler**: Enabled (`experiments.reactCompiler: true`)
- **Typed Routes**: Enabled (`experiments.typedRoutes: true`)
- Generated `/ios` and `/android` folders are gitignored — managed by EAS/Prebuild

## Rules

- Lint after completing work: `npx expo lint`
- Do not start the dev server — user manages it
- Use `@/` import alias for all `src/` imports
- Keep API communication in `src/services/` — do not scatter fetch calls across components
- Follow the shared package boundary:
  - generic shared types go in `@loyal-labs/shared`
  - Grid runtime helpers go in `@loyal-labs/grid-core`
  - WebAuthn/passkey browser flow logic stays in `passkey`

### Referrals

`src/features/referrals/pending-code.ts` keeps one `{code, source}` in SecureStore until
`POST /api/referrals/claim` answers. `ClaimPendingCode` (mounted in `app/_layout.tsx`) sends it on
three events only, with no ready flag, timer or retry counter: right after the Privy session
exchange succeeds (`exchangeSession` calls `notifyPending`), when an unlocked wallet is present at
launch or after sign-in, and on foreground while a code is pending. It clears the code on a 2xx or
400 answer and keeps it on a network failure, 401 (no app user yet, so the next trigger binds),
429 or 5xx. Each claim reads the current wallet when it fires and drops its answer if the wallet
changed mid-flight. `resetWallet` clears the pending code.
Everything here runs only when MMKV `loyal.referrals` is `"1"` (`referralsEnabled()` in `enabled.ts`). `ref` in a URL or the Play Install Referrer is stored by `attribution.ts` as `link` or
`install_referrer`; `loyal-dev://i/<code>` is the `app/i/[code].tsx` route (`link`); the typed
field on sign-up (`create` intent) and in Settings while `can_claim` stores or sends `typed`.
Calls use the Earn bearer through `earnWalletRead`, types come from `@loyal-labs/api`. iOS has no
deferred deep link, so the typed field is its install path. `https://next.askloyal.com/i/<code>`
opens the app only after `applinks:next.askloyal.com` ships in a native build.

### Earn MAX

`src/features/earn-max/EarnMaxProvider.tsx` reads the Go routes
`/api/smart-accounts/earn-max/summary` and `/activity` (types from `@loyal-labs/api`)
through `fetchEarnMax` in `src/services/api.ts`, with the mobile Earn bearer from
`earn-session.ts`. A `smart_account_required` answer reads as no position.
`src/lib/solana/earn/mobile-earn-max.ts` exposes `executeMobileEarnMax`
for deposit, withdrawal request and claim. Amounts are bigint raw USDC units
(6 decimals); withdrawal also accepts `"max"`. It takes the account from the Go
summary's `config`; only a wallet with no smart account yet calls
`POST /api/smart-accounts/earn-max/context`, which provisions
it after verifying at least $1 of spendable mainnet USDC. Passive
summary/activity reads never provision an account. Pending withdrawal copy, the
deposit/withdraw gates and the APY label come from `@loyal-labs/shared`
`earn-max-view`, the same functions the web pane renders from.

The mainnet-only backend checks wallet ownership; mobile does not require an invite. Device
preparation calls the web's `prepareEarnMaxVoltr` from `@loyal-labs/smart-account-vaults`
and the existing native signer/confirmation path, using vault index 2. Claim
preparation rechecks cooldown and liquidity. Transactions are self-paid and
return a confirmed signature/slot; the provider refreshes summary/activity after
success, clears stale data on wallet changes/read failures, and polls every
15 seconds while foregrounded. A cooldown expiry alone does not mean liquidity is ready.
No confirmation write endpoint is needed: Voltr history is read from chain.

The dog tab is the wallet-based home; Library replaces Wallet in the tab bar.
Home's Earn and Earn MAX balances use the shared pulsing Skeleton while loading;
Earn MAX waits for its first completed read before showing the empty-deposit state.
Ordinary Earn now lives at `/(tabs)/earn`, with the old wallet route redirecting
to Home. Earn MAX reuses the Earn amount sheets, positions sheet, and charts.
Deposits accept mainnet USDC with a $1 minimum. Withdrawal requests have a
10-minute cooldown, then require a separate Claim from Activity when liquidity
is available. Withdraw is disabled while a withdrawal is pending.
Activity's Check status action disables itself and shows a spinner while it
refreshes, then acknowledges a successful read with a last-checked time. Failed
or superseded reads do not show a success timestamp.
Earn MAX summary and activity are GET reads with the cached Earn bearer, as
ordinary Earn reads are. Privy and local signers mint it without a prompt;
opening the screen and foreground polling never prompt other signers.
Earn balance errors show an explicit Sign in action instead of an empty position;
Home also hides an incomplete portfolio total. Manual Home refresh and Earn retry
can request the wallet signature, and a declined signature can be retried immediately.
An Earn sign-in always ends: the wallet has two minutes, or 15 seconds once the owner
is back in the app, and the server has 20 seconds. Owner-started sign-ins reject with
the reason, which the screen shows next to its retry; an approval the server never
answered is resent for four minutes without opening the wallet again. A wallet that
no longer honors its authorization is asked to connect again on the next attempt.
Each owner-started attempt reports `auth.sign_in` / `auto_reauth`; the failed stage is
the step it was waiting on: `wallet_connect`, `signer_ready` (reauthorization),
`wallet_approval` (signature) or `backend_session_valid` (server).
Background mint failures retain their cooldown. Position-load failures, including
partial API responses, never establish a zero balance.
The Earn MAX retry tap also signs in once. Both screens
render `EarnScreenControls` and `EarnChartTabs`, with back navigation and
full-width balance actions. MAX shows only APY without a funded position or
nonzero lifetime earnings; funded positions always expose Earned/APY. Until
reported earnings reach the chart's $0.00001 display precision, Earned shows an
explanation instead of an empty chart. MAX charts leave 16px below their date
labels. Ordinary Earn keeps Forecast and Autodeposit.
MAX's funding balance follows the wallet USDC account at confirmed commitment
(`useEarnMaxFundingUsdc`), ordered by slot and re-read on foreground. Its amount and positions sheets use the supplied Figma assets and
layout; the expanded positions card leaves the header and tab bar accessible.
Earn MAX charts use the activity API’s `earnings.performanceUsd` headline and
`earnings.days[].performanceUsd` bars, labeled Investment performance. Actual
trading losses remain included; changes in estimated exit costs are excluded.
Missing attribution shows unavailable, and missing daily marks are omitted.
Balances, withdrawal amounts, and the positions sheet retain their net values.
