"use client";

import { useState, useTransition } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";

import {
  allowlistWallet,
  approveWaitlist,
  createInvites,
  disableInvite,
  dismissWaitlist,
  restoreAccess,
  revokeAccess,
} from "./actions";

export type AgentBetaPageProps = {
  gateMode: string;
  totals: {
    activeInvites: number;
    admittedUsers: number;
    revokedUsers: number;
    waitlistCount: number;
  };
  invites: Array<{
    id: string;
    codePrefix: string;
    label: string | null;
    maxUses: number;
    useCount: number;
    expiresAt: string | null;
    createdBy: string;
    disabledAt: string | null;
    createdAt: string;
  }>;
  access: Array<{
    id: string;
    walletAddress: string;
    settingsPda: string;
    inviteLabel: string | null;
    inviteQuota: number;
    note: string | null;
    grantedAt: string;
    revokedAt: string | null;
  }>;
  waitlist: Array<{
    id: string;
    walletAddress: string;
    email: string | null;
    preferredAssistant: string | null;
    admitted: boolean;
    createdAt: string;
  }>;
};

function shortAddr(addr: string): string {
  if (addr.length <= 12) return addr;
  return `${addr.slice(0, 6)}…${addr.slice(-4)}`;
}

export function AgentBetaManager({
  gateMode,
  totals,
  invites,
  access,
  waitlist,
}: AgentBetaPageProps) {
  const [pending, startTransition] = useTransition();
  const [generatedCodes, setGeneratedCodes] = useState<string[]>([]);
  const [copied, setCopied] = useState(false);
  const [copiedWallet, setCopiedWallet] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  async function copyWallet(address: string) {
    await navigator.clipboard.writeText(address);
    setCopiedWallet(address);
    window.setTimeout(() => {
      setCopiedWallet((prev) => (prev === address ? null : prev));
    }, 1500);
  }

  function onCreateInvites(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const fd = new FormData(form);
    setError(null);
    setMessage(null);
    startTransition(async () => {
      const result = await createInvites(fd);
      if (result.error) {
        setError(result.error);
        return;
      }
      setGeneratedCodes(result.codes ?? []);
      setCopied(false);
      form.reset();
    });
  }

  function onAllowlist(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = event.currentTarget;
    const fd = new FormData(form);
    setError(null);
    setMessage(null);
    startTransition(async () => {
      const result = await allowlistWallet(fd);
      if (result.error) {
        setError(result.error);
        return;
      }
      if (result.emailWarning) {
        setMessage(`Account added to Private Beta access. ${result.emailWarning}`);
      } else if (result.emailSent) {
        setMessage("Account added to Private Beta access and invite email sent.");
      } else {
        setMessage("Account added to Private Beta access.");
      }
      form.reset();
    });
  }

  async function copyCodes() {
    if (generatedCodes.length === 0) return;
    await navigator.clipboard.writeText(generatedCodes.join("\n"));
    setCopied(true);
  }

  return (
    <div className="space-y-6">
      <div className="grid grid-cols-2 gap-3 md:grid-cols-5">
        <div className="rounded-lg border border-border bg-card p-4">
          <p className="text-xs text-muted-foreground">Gate mode</p>
          <p className="mt-1 font-semibold text-lg">
            {gateMode === "open" ? "Open (GA)" : "Invite only"}
          </p>
        </div>
        <div className="rounded-lg border border-border bg-card p-4">
          <p className="text-xs text-muted-foreground">Active codes</p>
          <p className="mt-1 font-semibold text-lg tabular-nums">
            {totals.activeInvites}
          </p>
        </div>
        <div className="rounded-lg border border-border bg-card p-4">
          <p className="text-xs text-muted-foreground">Admitted testers</p>
          <p className="mt-1 font-semibold text-lg tabular-nums">
            {totals.admittedUsers}
          </p>
        </div>
        <div className="rounded-lg border border-border bg-card p-4">
          <p className="text-xs text-muted-foreground">Revoked</p>
          <p className="mt-1 font-semibold text-lg tabular-nums">
            {totals.revokedUsers}
          </p>
        </div>
        <div className="rounded-lg border border-border bg-card p-4">
          <p className="text-xs text-muted-foreground">Waitlist</p>
          <p className="mt-1 font-semibold text-lg tabular-nums">
            {totals.waitlistCount}
          </p>
        </div>
      </div>

      {error && (
        <div className="rounded-md bg-destructive/10 px-4 py-2.5 text-sm text-destructive">
          {error}
        </div>
      )}
      {message && (
        <div className="rounded-md bg-emerald-500/10 px-4 py-2.5 text-sm text-emerald-600 dark:text-emerald-400">
          {message}
        </div>
      )}

      {generatedCodes.length > 0 && (
        <div className="rounded-lg border border-amber-500/40 bg-amber-500/5 p-4">
          <div className="flex items-center justify-between gap-3">
            <div>
              <p className="font-semibold text-sm">
                Generated invite codes (shown once)
              </p>
              <p className="text-xs text-muted-foreground">
                Only SHA-256 hashes are stored. Copy these now before refreshing.
              </p>
            </div>
            <Button onClick={() => void copyCodes()} size="sm" type="button">
              {copied ? "Copied" : "Copy all"}
            </Button>
          </div>
          <pre className="mt-3 overflow-x-auto rounded bg-muted p-3 font-mono text-sm">
            {generatedCodes.join("\n")}
          </pre>
        </div>
      )}

      <div className="grid gap-4 lg:grid-cols-2">
        <form
          className="space-y-3 rounded-lg border border-border bg-card p-4"
          onSubmit={onCreateInvites}
        >
          <h3 className="font-semibold text-sm">Mint invite codes</h3>
          <div className="grid grid-cols-3 gap-3">
            <label className="block">
              <span className="mb-1 block text-xs text-muted-foreground">
                Count (1–50)
              </span>
              <Input defaultValue="5" max={50} min={1} name="count" type="number" />
            </label>
            <label className="block">
              <span className="mb-1 block text-xs text-muted-foreground">
                Max uses each
              </span>
              <Input defaultValue="1" max={1000} min={1} name="maxUses" type="number" />
            </label>
            <label className="block">
              <span className="mb-1 block text-xs text-muted-foreground">
                Expires (days)
              </span>
              <Input
                max={365}
                min={1}
                name="expiresInDays"
                placeholder="Optional"
                type="number"
              />
            </label>
          </div>
          <label className="block">
            <span className="mb-1 block text-xs text-muted-foreground">
              Label (optional)
            </span>
            <Input name="label" placeholder="Founders & design testers" />
          </label>
          <Button disabled={pending} size="sm" type="submit">
            Generate codes
          </Button>
        </form>

        <form
          className="space-y-3 rounded-lg border border-border bg-card p-4"
          onSubmit={onAllowlist}
        >
          <h3 className="font-semibold text-sm">Direct allowlist wallet or email</h3>
          <label className="block">
            <span className="mb-1 block text-xs text-muted-foreground">
              Solana wallet address or registered email
            </span>
            <Input
              name="target"
              placeholder="Wallet pubkey or tester@example.com"
              required
            />
          </label>
          <label className="block">
            <span className="mb-1 block text-xs text-muted-foreground">
              Note (optional)
            </span>
            <Input name="note" placeholder="Rodion test wallet" />
          </label>
          <Button disabled={pending} size="sm" type="submit">
            Grant access
          </Button>
        </form>
      </div>

      <section className="space-y-2">
        <h3 className="font-semibold text-sm">Invite codes</h3>
        <div className="rounded-lg border border-border bg-card">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Code</TableHead>
                <TableHead>Label</TableHead>
                <TableHead>Uses</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Created</TableHead>
                <TableHead className="text-right">Action</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {invites.length === 0 ? (
                <TableRow>
                  <TableCell className="text-muted-foreground" colSpan={6}>
                    No invite codes minted yet.
                  </TableCell>
                </TableRow>
              ) : (
                invites.map((inv) => {
                  const exhausted = inv.useCount >= inv.maxUses;
                  const disabled = inv.disabledAt !== null;
                  const expired =
                    inv.expiresAt !== null &&
                    new Date(inv.expiresAt).getTime() <= Date.now();
                  return (
                    <TableRow key={inv.id}>
                      <TableCell className="font-mono text-xs">
                        {inv.codePrefix}
                      </TableCell>
                      <TableCell>{inv.label ?? "—"}</TableCell>
                      <TableCell className="tabular-nums">
                        {inv.useCount} / {inv.maxUses}
                      </TableCell>
                      <TableCell>
                        <Badge
                          variant={
                            disabled || exhausted || expired
                              ? "secondary"
                              : "default"
                          }
                        >
                          {disabled
                            ? "Disabled"
                            : expired
                            ? "Expired"
                            : exhausted
                            ? "Used"
                            : "Active"}
                        </Badge>
                      </TableCell>
                      <TableCell className="text-xs text-muted-foreground">
                        {new Date(inv.createdAt).toLocaleDateString()}
                      </TableCell>
                      <TableCell className="text-right">
                        {!disabled && !exhausted && !expired && (
                          <Button
                            disabled={pending}
                            onClick={() =>
                              startTransition(async () => {
                                const res = await disableInvite(inv.id);
                                if (res.error) setError(res.error);
                              })
                            }
                            size="sm"
                            type="button"
                            variant="outline"
                          >
                            Disable
                          </Button>
                        )}
                      </TableCell>
                    </TableRow>
                  );
                })
              )}
            </TableBody>
          </Table>
        </div>
      </section>

      <section className="space-y-2">
        <h3 className="font-semibold text-sm">Admitted testers</h3>
        <div className="rounded-lg border border-border bg-card">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Wallet</TableHead>
                <TableHead>Source / Note</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Granted</TableHead>
                <TableHead className="text-right">Action</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {access.length === 0 ? (
                <TableRow>
                  <TableCell className="text-muted-foreground" colSpan={5}>
                    No admitted testers yet.
                  </TableCell>
                </TableRow>
              ) : (
                access.map((row) => (
                  <TableRow key={row.id}>
                    <TableCell className="font-mono text-xs">
                      <button
                        className="cursor-pointer hover:underline"
                        onClick={() => void copyWallet(row.walletAddress)}
                        title={`Click to copy: ${row.walletAddress}`}
                        type="button"
                      >
                        {copiedWallet === row.walletAddress
                          ? "Copied"
                          : shortAddr(row.walletAddress)}
                      </button>
                    </TableCell>
                    <TableCell>{row.note ?? row.inviteLabel ?? "Invite code"}</TableCell>
                    <TableCell>
                      <Badge variant={row.revokedAt ? "destructive" : "default"}>
                        {row.revokedAt ? "Revoked" : "Active"}
                      </Badge>
                    </TableCell>
                    <TableCell className="text-xs text-muted-foreground">
                      {new Date(row.grantedAt).toLocaleDateString()}
                    </TableCell>
                    <TableCell className="text-right">
                      {row.revokedAt ? (
                        <Button
                          disabled={pending}
                          onClick={() =>
                            startTransition(async () => {
                              const res = await restoreAccess(row.id);
                              if (res.error) setError(res.error);
                            })
                          }
                          size="sm"
                          type="button"
                          variant="outline"
                        >
                          Restore
                        </Button>
                      ) : (
                        <Button
                          disabled={pending}
                          onClick={() =>
                            startTransition(async () => {
                              const res = await revokeAccess(row.id);
                              if (res.error) setError(res.error);
                            })
                          }
                          size="sm"
                          type="button"
                          variant="outline"
                        >
                          Revoke
                        </Button>
                      )}
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </div>
      </section>

      <section className="space-y-2">
        <h3 className="font-semibold text-sm">Waitlist</h3>
        <div className="rounded-lg border border-border bg-card">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Wallet</TableHead>
                <TableHead>Email</TableHead>
                <TableHead>Assistant</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Requested</TableHead>
                <TableHead className="text-right">Action</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {waitlist.length === 0 ? (
                <TableRow>
                  <TableCell className="text-muted-foreground" colSpan={6}>
                    Waitlist is empty.
                  </TableCell>
                </TableRow>
              ) : (
                waitlist.map((row) => (
                  <TableRow key={row.id}>
                    <TableCell className="font-mono text-xs">
                      <button
                        className="cursor-pointer hover:underline"
                        onClick={() => void copyWallet(row.walletAddress)}
                        title={`Click to copy: ${row.walletAddress}`}
                        type="button"
                      >
                        {copiedWallet === row.walletAddress
                          ? "Copied"
                          : shortAddr(row.walletAddress)}
                      </button>
                    </TableCell>
                    <TableCell>{row.email ?? "—"}</TableCell>
                    <TableCell className="capitalize">
                      {row.preferredAssistant ?? "—"}
                    </TableCell>
                    <TableCell>
                      <Badge variant={row.admitted ? "default" : "secondary"}>
                        {row.admitted ? "Admitted" : "Waiting"}
                      </Badge>
                    </TableCell>
                    <TableCell className="text-xs text-muted-foreground">
                      {new Date(row.createdAt).toLocaleDateString()}
                    </TableCell>
                    <TableCell className="text-right">
                      <div className="flex justify-end gap-2">
                        {!row.admitted && (
                          <Button
                            disabled={pending}
                            onClick={() => {
                              setError(null);
                              setMessage(null);
                              startTransition(async () => {
                                const res = await approveWaitlist(row.id);
                                if (res.error) {
                                  setError(res.error);
                                  return;
                                }
                                const label =
                                  row.email ?? shortAddr(row.walletAddress);
                                if (res.emailWarning) {
                                  setMessage(
                                    `Approved ${label} for Private Beta. ${res.emailWarning}`
                                  );
                                } else if (res.emailSent) {
                                  setMessage(
                                    `Approved ${label} for Private Beta and sent invite email.`
                                  );
                                } else {
                                  setMessage(
                                    `Approved ${label} for Private Beta.`
                                  );
                                }
                              });
                            }}
                            size="sm"
                            type="button"
                            variant="default"
                          >
                            Approve
                          </Button>
                        )}
                        <Button
                          disabled={pending}
                          onClick={() => {
                            setError(null);
                            setMessage(null);
                            startTransition(async () => {
                              const res = await dismissWaitlist(row.id);
                              if (res.error) {
                                setError(res.error);
                                return;
                              }
                              setMessage("Waitlist request dismissed.");
                            });
                          }}
                          size="sm"
                          type="button"
                          variant="outline"
                        >
                          Dismiss
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </div>
      </section>
    </div>
  );
}
