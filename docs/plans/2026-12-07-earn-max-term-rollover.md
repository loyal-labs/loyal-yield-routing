# Earn MAX term debt: roll over through Kamino, not by borrowing

Status: plan, 7 December 2026, read at main `04da654e6`. Nothing here is built. This document sends no transaction and changes no policy. Each claim is labelled measured, inferred or guess.

## Goal

An Earn MAX lane that borrows on a Kamino term reserve keeps its debt across every maturity with no person acting and no unwind.

## Done

Counted on mainnet across one real maturity of a lane holding term debt:

1. At least one `rollover_fixed_term_borrow` transaction lands on our obligation inside the rollover window.
2. The borrow slot's `LastBorrowedAtTimestamp` moves forward and the term end moves by one full term.
3. Debt changes by accrued interest only. No borrow instruction lands in that window.
4. Zero `debt_zero` steps on the lane in the window.
5. Zero operator rows (`HOLD_*`, `backyard_lane_exits`) in the window.

Sources: the obligation account on chain and `loyal_yield.multiply_operations`.

## What is true today

| Fact | Evidence | Label |
|---|---|---|
| KLend has a native rollover, `rollover_fixed_term_borrow`. Any signer may send it. A same-reserve roll resets the slot's term clock and moves no tokens. | KLend source `c3258aa`: `lib.rs:539`, `handler_rollover_fixed_term_borrow.rs:190`, `lending_operations.rs:984-1018` | measured in source |
| The rollover needs the obligation owner to opt in first with `update_obligation_config` (rollover enabled, max borrow rate, min term, open-term allowed). | `lib.rs:530`, `handler_update_obligation_config.rs:41-47`, `state/obligation.rs:1345-1364` | measured in source |
| The deployed program runs both instructions. One keeper, `RoLLazMa2S6LefmVAaWobSagAEXXqncuGAmXmdyw6X4`, landed 221 rollovers on the wYLDS reserve from 29 Oct to 7 Dec 2026. 214 borrowers sent the opt-in themselves. | scan of all 3,145 signatures of reserve `34GJjXf7jGTdNL8Yw1HtqWSVvfX6JTsft3UsuFFUL7VU`; example `8C5f9GiyjphsKgM5bT6RoD7vxsXdTL3TT5F7msEo3cp4HnhLMprZKJHzZx5P3WymFvjdzEsFZMo4TAGkhmNRbhY` | measured on chain |
| Our Go code builds neither instruction. | `go/workers/internal/programs/kamino/kamino.go:30-38` | measured |
| The engine's substitute is a keep-alive: inside 3 days of maturity it borrows the minimum step (10 wYLDS) on the same reserve to restart the term. | `backyard/decide_term.go:8-52`, `backyard/target.go:172-176`, `:759` | measured |
| The keep-alive has never run. Of 104,695 operations from 22 Aug to 8 Dec 2026, none has reason `term_keepalive`. | group-by on `multiply_operations`, live database | measured |
| The one real maturity ended in an unwind. AUTO/AUTO/wYLDS, about 7,045 wYLDS of debt, was delevered to zero in four `debt_zero` steps on 13 Nov 2026, 03:09 to 07:06 UTC, 24 hours before its term end. No operator row is near it. The lane has held zero debt since. | `multiply_operations`, `multiply_position_snapshots` | measured |
| The keep-alive had no room for the whole window from 3 days to 1 day. The likely cause is the lane's own LTV ceiling, not the reserve: the reserve has about 2.3M wYLDS of borrow room today. | `decide_term.go:36-52`; reserve decode | inferred, not replayed |
| Only AUTO/AUTO/wYLDS can carry term debt. Every other debt reserve has `DebtTermSeconds` 0. No lane holds term debt today, so no maturity is pending. | decode of all lane reserves and 13 obligations, chain clock 2026-12-08 04:52 UTC | measured |
| Native rollover is open to us. Every obligation is in elevation group 0, and our routes require group 0. The AUTO market `Btu8835QDYgdTnMJJBSidbfQhrZzryZbMhCpty6h6Xdk` has rollover configuration enabled with a 259,200 second window. | `lending_operations.rs:1206`; `backyard/kamino_initialize.go:88`; market decode | measured |
| All our borrow slots have an all-zero rollover config. | slot decode at offset 144 | measured |
| Past maturity there is no penalty rate. The debt becomes liquidatable, ramping to the full amount over 3 days, and no further borrow is accepted. | Oct 11 reading of KLend v1.25.0, `liquidation_operations.rs:49,610` | measured then, not re-read at `c3258aa` |

## Lies table

| The lie in the code | The fix | What gets deleted |
|---|---|---|
| A term is renewed by borrowing more. | Renew with the protocol's rollover, which changes no debt and needs no borrow room. | The keep-alive: `termKeepAliveSeconds`, `termKeepAliveBorrowRaw`, `termKeepAliveReason`, `termKeepAliveRoom`, `ruleTermKeepAlive`, `LaneTarget.KeepAlive`, and its exemptions in `execution_policy.go:23,82`, `investment_exit.go:40`, `nav_certificate.go:138-156`, `step_prepare.go:65,327`, `target.go:172-176,759`, with their tests. |
| The renewal window is a constant of 3 days. | Read the window from the lending market account. | The constant. |
| A lane on a term reserve is ready once it has borrowed. | A term slot is ready only when its rollover config is set. The engine sets it as a step and holds no term debt without it past the window. | Nothing. |
| `docs/plans/2026-11-05-backyard-earn-max.md` says the engine "keeps the lane alive or delevers to zero debt, then re-levers on a new term". | Rewrite the paragraph from this table. Production delevered and did not re-lever. | The sentence. |

## Design

### Data shape

One term state per held lane, derived from chain accounts on every tick and stored nowhere:

```go
type termState uint8

const (
	termNone      termState = iota // no term debt on the slot
	termUnknown                    // term debt with no borrow time: hold, as today
	termUnarmed                    // term debt, rollover config not set
	termArmed                      // config set, window not open
	termRollable                   // config set, window open, market allows it
	termDue                        // under one day left and not rolled
	termExpired                    // at or past the term end
)
```

Inputs added to `Snapshot`: the slot's rollover config (enabled, max rate bps, min term, open-term allowed), the market's rollover flag and window, and the reserve's current borrow rate against the slot's max rate. `DebtTermEndUnix` stays.

`termTarget` becomes a table from state to target:

| State | Target | Step |
|---|---|---|
| `termNone`, `termArmed` | none | none |
| `termUnknown` | `term_unknown` | hold, as today |
| `termUnarmed` | `term_arm` | `update_obligation_config`, signed by the vault through its policy |
| `termRollable` | `term_rollover` | refresh reserve, refresh obligation, `rollover_fixed_term_borrow`, signed by the engine's fee payer alone |
| `termDue`, `termExpired` | `term_maturity`, debt zero | the existing delever, unchanged |

### Decisions and the principle behind each

- **Fix at source.** The keep-alive compensates for a missing protocol call. It is replaced, not kept beside the rollover.
- **Subtract before you add.** The keep-alive is deleted in the same change that adds the rollover. It never ran, so no behaviour is lost.
- **Make operations idempotent.** The engine sends the rollover itself when the window opens and does not depend on Kamino's keeper. If the keeper rolls first, the next tick reads a later term end and the state is `termArmed`. A duplicate send fails the window check on chain and costs a fee only.
- **Model the domain.** One state enum and one table replace the three interleaved conditions in `termTarget` and `termDeleverDue`.
- **Boundary discipline.** New byte offsets are decoded once in `programs/kamino` and trusted inside `backyard`.
- **The delever at one day left stays** as the safety net. It is the one path proven in production.

### What the rollover does not need

The rollover is permissionless, so it goes out as a plain transaction from the engine's fee payer. It needs no Squads policy, no vault signature and no lookup table change.

### What needs the vault

The opt-in is signed by the obligation owner, which is the Squads vault acting through a policy-constrained signer. The `policyAuto` lane policy has no constraint for `update_obligation_config`. Adding one is a fresh-seed forward rollover of that policy, compiled and installed the way the existing Kamino constraints are (`programs/kamino/instructions.go:65-79`, `tools/backyard-voltr`). The install is a production action and waits for the owner.

## Units

| Unit | Work | Proof at the unit's end |
|---|---|---|
| U0 premises | Scratch only. (a) Build the rollover instruction and simulate it against another borrower's obligation that is inside its window on reserve `34GJ…`. (b) Read whether the rollover config lives on the obligation or on the borrow slot, and whether it survives a slot repaid to zero. (c) Read the repay and borrow checks inside `check_rollover_possible` and the max-rate and min-term resolution at `state/obligation.rs:1253-1288`. (d) Replay the wYLDS snapshots of 10 to 13 Nov through `termKeepAliveRoom` to name which gate was false. | Simulation succeeds. Three written answers with `path:line`. One named gate. |
| U1 `programs/kamino` | Decode the market rollover flag and windows and the slot rollover config. Add `RolloverFixedTermBorrow` and `UpdateObligationConfig` builders and the policy constraint for the second. | Builds. Decoders match the U0 chain reads byte for byte. |
| U2 `backyard` | Term state and table, the two new steps, the rollover sent outside Squads, deletion of the keep-alive. | Builds. No reference to the keep-alive remains. |
| U3 policy | Add the constraint to `policyAuto`, compile, prepare the fresh-seed install as signed-unsent with its simulation. | Simulation succeeds. Install waits for the owner. |
| U4 alerts and docs | Alert when a lane is `termRollable` for more than a set time without a landed rollover. Update `docs/vault-alerts.md`, the Telegram message cases and the Earn MAX plan doc. | Rules tests pass. |
| U5 live | Ship, install the policy, let a term lane cross a maturity. | The five Done counts. |

U0 runs first and can stop the plan. If U0(b) shows the config is obligation-wide and permanent, U3 shrinks to one vault-signed transaction and no policy change. U1 then U2 are serial on shared types. U3 and U4 are independent of each other and follow U1.

The change touches money, so the end round carries `RISK: money` and runs the review, verifier and breaker seats once over the whole diff.

## Open owner calls

| Call | Recommendation |
|---|---|
| Delete the keep-alive, or keep it as a second fallback. | Delete. It never ran and it grows debt. |
| Max borrow rate to set in the opt-in. | The reserve's curve ceiling. The engine's own spread rule already steps a lane down when the spread turns thin. |
| Rely on Kamino's keeper alone, or send the rollover ourselves too. | Send it ourselves. The keeper is a second sender for free. |
| How a lane gets term debt for the live proof. AUTO/wYLDS holds none and re-enters only when the selector picks it. | Run the first maturity on the small looping vault `6HTfVjwk5FfW4GH67hmEen7VHeURdB5EJj6E429qTrUY`, then Earn MAX. The proof takes at least 27 days from the borrow either way, since the window opens 3 days before a 30-day term ends. |
| Go-ahead for the policy install and the production ship. | Asked when U3 and the end round are clean. |

## Not verified

- Whether a same-reserve rollover charges any fee. The 221 keeper transactions paid only the network fee; the source read found no transfer.
- The cost and effect of a rollover into a different reserve. This plan uses same-reserve only.
- Whether `ST999VUTo5QExYEX9bz1oDDoKGkjXG9zpphy4Hj7VWh` is the Earn MAX vault and `6HTf…` the looping vault. Taken from the two partner handoff docs.
- Why AUTO/wYLDS did not re-lever after 13 Nov. Out of scope here.
- That "auto-rollover for the Kamino vaults", as reported by Rodion, means this. No written source was found; the code fits the remark.
