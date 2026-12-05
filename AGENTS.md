<!-- BEGIN:nextjs-agent-rules -->
# This is NOT the Next.js you know

This version has breaking changes. APIs and project structure may differ from your training data. Read the relevant guide in `node_modules/next/dist/docs/` before writing any code. Heed deprecation notices.
<!-- END:nextjs-agent-rules -->

## Project Setup

This is a Bun-managed Next.js app. Use `bun install`, `bun dev`, `bun run build`, and `bun run lint`.

## Secrets

Local non-critical secrets (`loyal-noncritical-env`) work through either `opx` (configured in `.opx.toml`, backed by the `loyal-dev` 1Password Service Account for headless/worktree runs) or the desktop 1Password Environment mount at `.env.1password` (ignored by Git through `.env*`).

Do not write plaintext secrets to `.env` files, source files, command arguments, logs, or chat. When a command needs environment variables, run it via `opx` (when installed) or `op run`:

```sh
# Headless / RAM-cached / worktree-safe (preferred when opx is installed)
opx names
opx run -- sh -c '<command>'
opx set <KEY> --from-stdin

# Desktop 1Password mount fallback (still supported)
op run --env-file=.env.1password -- sh -c '<command>'
```

Keep shell variable expansion inside the `sh -c` subprocess so `opx run` or `op run` injects values before the command reads them.

## Worker Deploys

The workers run on the Go engine in `go/workers`, deployed to `loyal-main` from `deploy/hetzner`. The Rust worker crates, their images and the Render Blueprint are retired.

`loyal-yield-realtime` is the one Rust service left. It runs on `loyal-main`, not on Render (all Render services are retired), as the plain systemd unit `deploy/hetzner/systemd/loyal-realtime.service`, not as a container. `Dockerfile.light-workers` builds it and the `realtime-image` workflow publishes immutable `ghcr.io/loyal-labs/loyal-yield-routing/light-workers:sha-<commit>` tags on main. The box runs a binary copied out of one of those tags, pinned by its sha256 at `/opt/loyal/bin/loyal-yield-realtime`; see the realtime section of `deploy/hetzner/README.md` for how to extract, seal and cut over.

SQL migrations live in `migrations/yield` and `migrations/timescale`; apply them with `go/workers/cmd/loyal-migrate` and never edit an applied file.

Loyal runs on the AWS box `loyal-main`; the Hetzner boxes `loyal-workers` and `loyal-db-primary` are retired and stay untouched until deleted. `deploy/aws/TEAM.md` says how to sign in and reach the box.

## Architecture

This project should follow Loyal's vertical-slice architecture style as it grows.

### Autodeposit transaction boundary

Do not propose combining the Autodeposit subscription pull and Kamino deposit into one Solana transaction. The combined route exceeds Solana's transaction size limit, so these operations must remain separate transactions. Solve failures between them through clear ownership and durable handoff state.

### Current Structure

The current app surface is intentionally small. `src/app/` owns App Router routes and route handlers. `src/app/page.tsx` is the main page entrypoint, `src/app/layout.tsx` is the root document shell, and `src/app/globals.css` is the global Tailwind/CSS entrypoint.

### Vertical Slice Direction

Organize new work by owning feature. Keep route files as thin orchestration layers and move reusable UI, domain logic, server logic, data access, and integrations into the feature that owns them.

For substantial new features, prefer this shape:

```text
src/features/<feature-name>/
  index.ts        # public entrypoints only
  ui/
  server/
  domain/
  data/
  integrations/
  types.ts
```

Extend an existing slice in place when behavior belongs to that feature. Avoid deep imports across slices; import through a slice's public `index.ts` when cross-slice access is truly needed. Keep feature-specific behavior inside its owning slice until it is clearly reused by multiple slices, then promote stable primitives to `src/lib/`.

Keep `src/app/**/page.tsx`, `layout.tsx`, and route handlers focused on composition, request handling, and wiring. Preserve server/client boundaries. Server-only helpers should live in dedicated server modules such as `server.ts` or `*.server.ts` and must not be imported by client components.

### Shared Library Direction

Use `src/lib/` for cross-slice infrastructure and integration primitives only. Do not create broad horizontal folders for feature-specific code just because files share a technical type.

Examples of code that may belong in `src/lib/` after reuse is proven include framework-safe utilities, shared API clients, validation or serialization helpers, and stable integration wrappers used by multiple features.

## Squads Testing

Use `bun run test:squads` for the lean Rust test crate around Squads smart-account flows. Use `bun run test:squads:e2e` for the heavier ignored historical Kamino replay when changes touch route policy composition, heap/compute assumptions, or replay-sensitive behavior.

## Rust Test Policy

Default to no new Rust tests outside the smart-account proof surface. The proof surface is `crates/squads-test-harness`, `crates/loyal-hub-swap-program`, `crates/loyal-hub-abi`, and the smallest necessary `crates/loyal-actions` tests that protect route action construction, policy bytes, account planning, and ABI/spec compatibility.

Outside that surface, prefer `cargo check`, targeted dry runs, live read-only verification, or existing E2E flows. Add or keep a Rust test only when it protects an external contract that would compile while broken: Render CLI/env behavior, DB migration or query shape, signer/secret parsing, ABI/spec drift, or live-gated integration checks. Do not add tests that only restate struct fields, defaults, builder output, source substrings, or mocked JSON shapes.

For Loyal Hub verification work, treat `crates/loyal-hub-swap-program/verification/loyal_hub_swap.qedspec` as the behavioral source of truth. Treat `crates/loyal-hub-abi/schema/loyal_hub_abi.schema` as the byte-layout source of truth for instruction tags, account positions, data offsets, PDA seed bytes, max-count limits, and byte record lengths. Run `bun run verify:hub-abi-spec-drift` whenever the ABI schema or QEDGen spec changes so overlapping handler accounts and arguments stay aligned. Run `bun run verify:qedgen:check` for spec coverage, `bun run verify:qedgen:proptest` for generated property tests, and `bun run verify:qedgen:probe` for the Pinocchio probe pass. `bun run verify:qedgen` runs the ABI/spec drift gate plus those active QEDGen gates.

For Loyal Hub `cargo kani` proof loops, use bounded solver runs. Use 5-minute per-harness timeouts for normal iteration/probe runs; if a proof times out at 5 minutes, treat that as a signal to improve the model, witness, or proof decomposition instead of waiting longer. Use 20-minute per-harness timeouts only for final confirmation runs after the 5-minute probe is promising. Do not run open-ended Kani proof loops for Loyal Hub.

The generated Loyal Hub ABI crate lives in `crates/loyal-hub-abi`. Edit its schema instead of hand-maintaining matching layout constants in the program, SDK, policies, or tests. The action SDK lives in `crates/loyal-actions`. Keep route action construction, route topology, protocol lane configuration, instruction data builders, PDA helpers, and action account planning there so it can move cleanly into Loyal's broader monorepo.

The helper crate lives in `crates/squads-test-harness` and should stay focused on reusable LiteSVM setup, Squads PDA derivation, account seeding helpers, test-only protocol adapters, and deterministic action scenarios. That crate may adapt Loyal Hub instructions into Squads payloads, but should not duplicate Loyal Hub wire data or PDA derivation.

Keep multi-wallet Loyal Hub lane simulations test-local until another test family needs the same machinery. `crates/squads-test-harness/tests/loyal_hub_lane_simulation.rs` is the scenario entrypoint; `crates/squads-test-harness/tests/loyal_hub_lane_simulation/support.rs` owns its event-derived ledger, lane scheduler, inventory planner, metric derivation, and balance assertions. The simulation may model scheduling and expected balances, but swaps and rebalances should still execute through LiteSVM, Squads, SPL Token accounts, Loyal Actions, and the Loyal Hub SBF.

The Rust test crate follows this module layout:

```text
crates/squads-test-harness/src/
  lib.rs                         # public facade and prelude
  squads.rs                      # Squads PDA derivation, settings setup, payload basics
  runtime.rs                     # LiteSVM setup, funded contexts, program loading, tx sending
  policies.rs                    # raw policy-family facade
  policies/
    lifecycle.rs                 # policy removal/settings lifecycle helpers
    spending_limits.rs           # spending-limit policy creation
    program_interaction/
      common.rs                  # shared Squads ProgramInteraction encoding
      stable_swap.rs             # Jupiter and Loyal Hub stable-swap constraints
      kamino.rs                  # Kamino reserve constraints and legacy Kamino route helpers
      route_bundles.rs           # all-in-one route policy builders
  actions.rs                     # adapters into loyal-actions plus fluent route-action execution
  protocols.rs                   # mock protocol data, SPL seeding, SBF mock loading
  types.rs                       # shared public harness structs and crate-private wire types
```

Prefer `squads_test_harness::prelude::*` for scenario tests and module-qualified imports when a test is intentionally exercising one slice. Keep route action construction in `crates/loyal-actions`; keep test adapters and fluent execution wrappers in `actions.rs`; keep raw Squads instruction builders in `policies/**`; keep mock protocol state and instruction data in `protocols.rs`; keep low-level Squads account and payload primitives in `squads.rs`.

Route tests should execute through named actions instead of raw constraint indexes:

```rust
let withdraw_ix = route_action_setup.withdraw()?.build(
    delegated_signer,
    vault_index,
    withdraw_instructions,
    withdraw_accounts,
);
```

Use `.jupiter()?.build(JupiterSwapExecution { ... })` and `.hub()?.build(HubSwapExecution { ... })` for swap lanes. Treat the lower-level `execute_loyal_action_*` helpers as internal test plumbing instead of the default surface in scenario tests.

Root-level re-exports exist for compatibility, but new reusable helpers should live in the owning module above instead of becoming broad horizontal utilities. Preserve `pub(crate)` for Squads wire types unless a test truly needs them as public API.

Keep Squads test scaffolding small. Add app-specific test programs or scenarios only when a real yield-routing flow needs them, and prefer deterministic helpers over broad framework wrappers.

## Git and Pull Requests

Use the same commit and PR conventions as Loyal's main repositories.

### Commit Conventions

Commits should use Conventional Commits:

```text
type(scope): description
```

Allowed types: `feat`, `fix`, `chore`, `docs`, `style`, `refactor`, `perf`, `test`, `build`, `ci`, and `revert`.

Scope is optional but encouraged. Use the area being changed, such as `yield-routing`, `ui`, `docs`, or `ci`.

Commit rules: never add `Co-Authored-By` trailers or co-author attribution, keep the subject line under 100 characters, use imperative mood in the description, do not end the subject line with a period, and validate locally before pushing with the relevant lint/test commands for the files changed.

### Branch and Worktree Conventions

When working from a Linear issue, branches should follow the Linear-style format:

```text
<issue-number-short-description>
```

Example:

```text
ASK-123-add-yield-routing
```

In this smaller project, do not switch branches or create worktrees unless the task calls for it.

### Pull Requests

- PR titles must follow the same conventional commit format: `type(scope): description`.
- PR bodies should be a simple one or two sentence summary of the changes, without heavy templates or checklists unless the repo later adopts one.
- Only merge after required checks and deployment previews are successful.
- Prefer squash-and-merge for PRs.
- Keep PRs scoped to one feature or fix; avoid mixing unrelated refactors with product changes.
