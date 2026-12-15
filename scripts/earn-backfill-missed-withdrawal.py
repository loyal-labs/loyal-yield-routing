#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# dependencies = ["psycopg[binary]>=3.2", "requests>=2.32", "base58>=2.1"]
# ///
"""Record one classic Earn withdrawal that is on-chain but missing from the ledger.

Before the Go observer went live (2026-10-06) a withdrawal reached
loyal_yield.user_yield_position_withdrawals only if the client confirmed it.
When that confirm never arrived, the position kept the withdrawn amount as
principal and the app showed the user negative or zero earnings.

The script reads the transaction from chain, checks that it is a successful
Kamino withdraw from the user's Earn vault that pays USDC to the user's
signing wallet, finds the position that owned the vault at that slot, and
replays the position's ledger with the missing row to get the corrected
principal. It prints the plan and changes nothing unless --apply is given.
With --apply everything happens in one transaction:

  * one row in user_yield_position_withdrawals (source_type chain_snapshot,
    source_metadata.kind = manual_backfill), copied from a sibling withdrawal
    of the same position so every column the live schema requires is filled;
  * a linked withdrawal_partial holding event, only when the position's other
    withdrawals have one (a legacy-only ledger stays legacy-only);
  * user_yield_positions.principal_amount_raw set to the replayed principal.

Triggers bump earn_history_day_revisions, so cached earnings recompute.

Usage:
  DATABASE_URL=... scripts/earn-backfill-missed-withdrawal.py <signature> [--apply]
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import sys
from datetime import datetime, timezone
from decimal import Decimal

import base58
import psycopg
import requests
from psycopg.rows import dict_row

RPC = os.environ.get("SOLANA_RPC_URL", "https://fredra-z7l52f-fast-mainnet.helius-rpc.com")
KLEND = "KLend2g3cP87fffoy8q1mQqGKjrxjC8boSyAYavgmjD"
SMART_ACCOUNT_PROGRAM = "SMRTzfY6DfH5ik3TKiyLFfXexV8uSG3d2UksSCYdunG"
TOKEN_PROGRAM = "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"
ALLOWED_TOP_LEVEL = {
    "ComputeBudget111111111111111111111111111111",
    "ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL",
    SMART_ACCOUNT_PROGRAM,
}
SCHEMA = "loyal_yield"
WITHDRAW_V2 = hashlib.sha256(
    b"global:withdraw_obligation_collateral_and_redeem_reserve_collateral_v2"
).digest()[:8]
WITHDRAW_V1 = hashlib.sha256(
    b"global:withdraw_obligation_collateral_and_redeem_reserve_collateral"
).digest()[:8]


def die(message: str) -> None:
    sys.exit(f"earn-backfill-missed-withdrawal: {message}")


def rpc(method: str, params: list) -> dict:
    response = requests.post(RPC, json={"jsonrpc": "2.0", "id": 1, "method": method, "params": params}, timeout=60)
    response.raise_for_status()
    body = response.json()
    if "error" in body:
        die(f"{method}: {body['error']}")
    return body["result"]


def read_chain_withdrawal(signature: str) -> dict:
    tx = rpc("getTransaction", [signature, {"encoding": "jsonParsed", "maxSupportedTransactionVersion": 0, "commitment": "finalized"}])
    if tx is None:
        die("transaction not found at finalized commitment")
    if tx["meta"]["err"] is not None:
        die(f"transaction failed on-chain: {tx['meta']['err']}")
    message = tx["transaction"]["message"]
    signers = [key["pubkey"] for key in message["accountKeys"] if key.get("signer")]
    if len(signers) != 1:
        die(f"expected one signer (the user's wallet), got {signers}")
    wallet = signers[0]

    # Only compute-budget, ATA creation and exactly one smart-account execute
    # may sit at the top level; every other program would be able to move the
    # mint in the same transaction and inflate what the user "received".
    top = message["instructions"]
    unexpected = {ix.get("programId") for ix in top} - ALLOWED_TOP_LEVEL
    if unexpected:
        die(f"unexpected top-level programs: {sorted(unexpected)}")
    smart = [i for i, ix in enumerate(top) if ix.get("programId") == SMART_ACCOUNT_PROGRAM]
    if len(smart) != 1:
        die(f"expected one smart-account instruction, found {len(smart)}")
    inner = [ix for group in tx["meta"]["innerInstructions"] if group["index"] == smart[0] for ix in group["instructions"]]

    withdraws = [ix["accounts"] for ix in inner
                 if ix.get("programId") == KLEND and "data" in ix
                 and base58.b58decode(ix["data"])[:8] in (WITHDRAW_V2, WITHDRAW_V1)]
    if len(withdraws) != 1:
        die(f"expected exactly one Kamino withdraw inside the smart-account call, found {len(withdraws)}")
    accounts = withdraws[0]
    vault, market, reserve, mint = accounts[0], accounts[2], accounts[4], accounts[5]
    reserve_supply, destination = accounts[8], accounts[9]

    keys = [key["pubkey"] for key in message["accountKeys"]]
    owners = {keys[b["accountIndex"]]: b.get("owner") for b in tx["meta"]["preTokenBalances"] + tx["meta"]["postTokenBalances"]}
    owners[destination] = owners.get(destination)

    redeemed = withdrawn = 0
    for ix in inner:
        parsed = ix.get("parsed")
        if ix.get("programId") != TOKEN_PROGRAM or not isinstance(parsed, dict) or parsed.get("type") not in ("transfer", "transferChecked"):
            continue
        info = parsed["info"]
        if info.get("mint", mint) != mint:
            continue
        amount = int(info["tokenAmount"]["amount"] if "tokenAmount" in info else info["amount"])
        source, target = info["source"], info["destination"]
        if source == reserve_supply and target == destination:
            redeemed += amount
            if owners.get(destination) == wallet:
                withdrawn += amount
        elif info.get("authority") == vault and source == destination and owners.get(target) == wallet:
            withdrawn += amount
        elif info.get("authority") == vault or source == reserve_supply:
            die(f"unexpected {mint} transfer {source} -> {target}; check by hand")
    if redeemed <= 0:
        die("the Kamino withdraw redeemed nothing")
    if not 0 < withdrawn <= redeemed:
        die(f"wallet received {withdrawn} of {redeemed} redeemed: not a withdrawal to the user")

    # Obligation balance before the withdraw, from KLend's own log lines only.
    deposited_before, depth, inside = None, 0, False
    for line in tx["meta"]["logMessages"]:
        if line.startswith("Program ") and " invoke [" in line:
            depth += 1
            inside = line.startswith(f"Program {KLEND} invoke")
            continue
        if line.startswith("Program ") and (line.endswith(" success") or " failed" in line):
            depth -= 1
            inside = False
            continue
        if inside and deposited_before is None and line.startswith("Program log: Deposit:") and "amount:" in line:
            deposited_before = int(Decimal(line.split("amount:")[1].split()[0]))
    block_time = datetime.fromtimestamp(tx["blockTime"], tz=timezone.utc)
    return {
        "signature": signature, "slot": tx["slot"], "confirmed_at": block_time, "wallet": wallet,
        "vault": vault, "market": market, "reserve": reserve, "mint": mint, "withdrawn": withdrawn,
        "redeemed": redeemed,
        "remaining": (deposited_before - redeemed) if deposited_before is not None else None,
    }


def columns(cur, table: str) -> list[str]:
    cur.execute(
        """SELECT column_name FROM information_schema.columns
           WHERE table_schema = %s AND table_name = %s ORDER BY ordinal_position""",
        (SCHEMA, table),
    )
    return [row["column_name"] for row in cur.fetchall()]


def replay(rows: list[dict]) -> int:
    principal = 0
    for row in rows:
        if row["kind"] == "deposit":
            principal += row["amount"]
        else:
            principal -= min(principal, row["amount"])
    return principal


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("signature")
    parser.add_argument("--apply", action="store_true", help="write the repair (default: dry run)")
    args = parser.parse_args()
    dsn = os.environ.get("DATABASE_URL")
    if not dsn:
        die("set DATABASE_URL")

    chain = read_chain_withdrawal(args.signature)
    print("on-chain:", json.dumps({k: (v.isoformat() if isinstance(v, datetime) else v) for k, v in chain.items()}, indent=2))

    with psycopg.connect(dsn, row_factory=dict_row) as conn, conn.cursor() as cur:
        cur.execute(f"SELECT id FROM {SCHEMA}.user_yield_position_withdrawals WHERE withdrawal_signature = %s", (chain["signature"],))
        if cur.fetchone():
            die("this withdrawal is already recorded; nothing to do")

        cur.execute(
            f"""SELECT position.*, first_deposit.confirmed_slot AS first_slot
                FROM {SCHEMA}.user_yield_positions position
                JOIN {SCHEMA}.user_yield_position_deposits first_deposit
                  ON first_deposit.deposit_signature = position.first_deposit_signature
                 AND first_deposit.settings = position.settings
                 AND first_deposit.vault_index = position.vault_index
                 AND first_deposit.vault_pubkey = position.vault_pubkey
                 AND first_deposit.wallet_address = position.wallet_address
                WHERE position.wallet_address = %s AND position.vault_pubkey = %s
                  AND first_deposit.confirmed_slot <= %s
                ORDER BY first_deposit.confirmed_slot DESC, position.id DESC
                LIMIT 1
                FOR UPDATE OF position""",
            (chain["wallet"], chain["vault"], chain["slot"]),
        )
        position = cur.fetchone()
        if position is None:
            die("no Earn position for this wallet and vault at that slot")
        key = (position["settings"], position["vault_index"], position["vault_pubkey"], position["wallet_address"])

        cur.execute(
            f"""SELECT id, confirmed_slot, confirmed_at, principal_amount_raw AS amount, policy_id, policy_account, policy_seed
                FROM {SCHEMA}.user_yield_position_deposits
                WHERE settings = %s AND vault_index = %s AND vault_pubkey = %s AND wallet_address = %s
                  AND confirmed_slot >= %s ORDER BY confirmed_slot, id""",
            (*key, position["first_slot"]),
        )
        deposits = cur.fetchall()
        cur.execute(
            f"""SELECT withdrawal.id, withdrawal.confirmed_slot, withdrawal.confirmed_at,
                       withdrawal.withdrawn_amount_raw AS amount,
                       EXISTS (SELECT 1 FROM {SCHEMA}.user_yield_position_holding_events holding
                               WHERE holding.source_withdrawal_id = withdrawal.id) AS linked
                FROM {SCHEMA}.user_yield_position_withdrawals withdrawal
                WHERE settings = %s AND vault_index = %s AND vault_pubkey = %s AND wallet_address = %s
                  AND confirmed_slot >= %s ORDER BY confirmed_slot, id""",
            (*key, position["first_slot"]),
        )
        withdrawals = cur.fetchall()
        if not withdrawals:
            die("the position has no recorded withdrawal to copy the row shape from")
        if any(w["confirmed_slot"] == chain["slot"] for w in withdrawals):
            die("a different withdrawal is recorded in the same slot; check by hand")
        owning = [d for d in deposits if d["confirmed_slot"] <= chain["slot"]]
        if not owning:
            die("no deposit at or before the withdrawal slot")
        owning = owning[-1]

        ledger = [{"kind": "deposit", "slot": d["confirmed_slot"], "amount": d["amount"]} for d in deposits]
        ledger += [{"kind": "withdrawal", "slot": w["confirmed_slot"], "amount": w["amount"]} for w in withdrawals]
        recorded = replay(sorted(ledger, key=lambda r: r["slot"]))
        ledger.append({"kind": "withdrawal", "slot": chain["slot"], "amount": chain["withdrawn"]})
        ledger.sort(key=lambda r: r["slot"])
        corrected = replay(ledger)
        principal_before_missing = replay([r for r in ledger if r["slot"] < chain["slot"]])
        missing_delta = -min(principal_before_missing, chain["withdrawn"])

        link_holding = all(w["linked"] for w in withdrawals)
        if not link_holding and any(w["linked"] for w in withdrawals):
            die("the position mixes linked and legacy withdrawals; decide the holding event by hand")

        print(f"position {position['id']} status={position['status']} current={position['current_amount_raw']}")
        print(f"  stored principal      {position['principal_amount_raw']}")
        print(f"  replay without fix    {recorded}")
        print(f"  replay with the fix   {corrected}")
        print(f"  owning deposit id     {owning['id']} (policy {owning['policy_id']})")
        print(f"  holding event         {'yes (siblings are linked)' if link_holding else 'no (legacy ledger)'}")
        if recorded != position["principal_amount_raw"]:
            die("stored principal does not match the ledger replay even before the fix; investigate first")

        sibling = withdrawals[-1]["id"]
        wcols = [c for c in columns(cur, "user_yield_position_withdrawals") if c != "id"]
        overrides = {
            "withdrawal_signature": chain["signature"], "confirmed_slot": chain["slot"],
            "confirmed_at": chain["confirmed_at"], "created_at": datetime.now(timezone.utc),
            "policy_id": owning["policy_id"], "policy_account": owning["policy_account"],
            "policy_seed": owning["policy_seed"], "target_reserve": chain["reserve"],
            "market": chain["market"], "liquidity_mint": chain["mint"],
            "withdrawn_amount_raw": chain["withdrawn"], "mode": "partial",
            "source_type": "chain_snapshot", "source_id": chain["reserve"],
            "source_metadata": json.dumps({"kind": "manual_backfill", "reason": "pre-observer withdrawal never confirmed by the client", "redeemedRaw": chain["redeemed"]}),
            "reserve_withdrawals": "[]",
        }
        select = ", ".join(f"%({c})s" if c in overrides else c for c in wcols)
        cur.execute(
            f"""INSERT INTO {SCHEMA}.user_yield_position_withdrawals ({", ".join(wcols)})
                SELECT {select} FROM {SCHEMA}.user_yield_position_withdrawals WHERE id = %(sibling)s
                RETURNING id""",
            {**{c: v for c, v in overrides.items() if c in wcols}, "sibling": sibling},
        )
        withdrawal_id = cur.fetchone()["id"]

        holding_id = None
        if link_holding:
            if chain["remaining"] is None:
                die("could not read the obligation balance after the withdraw from the logs")
            cur.execute(
                f"""INSERT INTO {SCHEMA}.user_yield_position_holding_events (
                        position_id, event_type, reserve, market, liquidity_mint, amount_raw,
                        principal_delta_raw, holding_delta_raw, observed_slot, observed_at,
                        source_signature, source_withdrawal_id, created_at)
                    VALUES (%s, 'withdrawal_partial', %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, now())
                    RETURNING id""",
                (position["id"], chain["reserve"], chain["market"], chain["mint"], chain["remaining"],
                 missing_delta, -chain["redeemed"], chain["slot"], chain["confirmed_at"], chain["signature"], withdrawal_id),
            )
            holding_id = cur.fetchone()["id"]

        cur.execute(
            f"UPDATE {SCHEMA}.user_yield_positions SET principal_amount_raw = %s, updated_at = now() WHERE id = %s",
            (corrected, position["id"]),
        )
        print(f"  inserted withdrawal {withdrawal_id}" + (f", holding event {holding_id}" if holding_id else ""))
        if args.apply:
            conn.commit()
            print("APPLIED")
        else:
            conn.rollback()
            print("dry run: rolled back (pass --apply to write)")


if __name__ == "__main__":
    main()
