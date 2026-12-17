"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { useEffect, useState } from "react";

import { ThemedIcon } from "@/components/wallet-workspace/facelift/themed-icon";
import { useSignInModal } from "@/contexts/sign-in-modal-context";
import {
  ApprovalScreenView,
  inspectAgentIntent,
  type LiveApprovalIntent,
} from "@/features/agent-access";
import { useTheme } from "@/hooks/use-theme";
import { useAuthCapability } from "@/lib/auth/capability";

const ASSET_BASE = "/wallet-workspace/facelift";

export default function AppAgentApprovePage() {
  const pathname = usePathname();
  const { isDark, toggleTheme } = useTheme();
  const { isHydrated, isSignedIn } = useAuthCapability();
  const { open: openSignIn } = useSignInModal();
  const segments = pathname.split("/").filter(Boolean);
  const intentId = segments[segments.length - 1] ?? "";

  const [loading, setLoading] = useState(true);
  const [liveIntent, setLiveIntent] = useState<LiveApprovalIntent | null>(null);

  useEffect(() => {
    if (!isHydrated) {
      setLoading(true);
      return;
    }
    if (!isSignedIn || !intentId) {
      setLiveIntent(null);
      setLoading(false);
      return;
    }
    let cancelled = false;
    setLoading(true);
    void inspectAgentIntent(intentId).then((found) => {
      if (!cancelled) {
        setLiveIntent(found);
        setLoading(false);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [intentId, isHydrated, isSignedIn]);

  return (
    <div className="flex min-h-dvh w-full flex-col items-center bg-muted px-2 py-4 text-foreground sm:justify-center sm:p-6">
      <div className="mb-3 flex w-full max-w-[420px] items-center justify-between px-2">
        <Link
          aria-label="Back to Loyal AI Agents"
          className="t-hover flex items-center gap-2 rounded-2xl px-2 py-1.5 hover:bg-accent"
          href="/app/agents"
        >
          <ThemedIcon
            className="h-5 w-12 text-foreground"
            label="Loyal"
            src={`${ASSET_BASE}/logotype.svg`}
          />
        </Link>
        <button
          aria-label={isDark ? "Switch to light theme" : "Switch to dark theme"}
          className="t-hover flex size-10 items-center justify-center rounded-full text-tertiary hover:bg-accent"
          onClick={(event) => {
            const rect = event.currentTarget.getBoundingClientRect();
            toggleTheme({
              x: rect.left + rect.width / 2,
              y: rect.top + rect.height / 2,
            });
          }}
          type="button"
        >
          <ThemedIcon
            className="size-5"
            src={`${ASSET_BASE}/settings/${isDark ? "sun" : "moon"}.svg`}
          />
        </button>
      </div>

      <main className="flex w-full max-w-[420px] flex-col overflow-clip rounded-3xl bg-card">
        {loading ? (
          <div className="flex min-h-[280px] items-center justify-center px-6 py-10 text-[15px] text-muted-foreground">
            Loading approval request…
          </div>
        ) : !isSignedIn ? (
          <div className="flex flex-col items-center gap-3 px-6 py-12 text-center">
            <h1 className="font-bold text-[22px] uppercase leading-7 tracking-[-0.22px] text-foreground">
              Sign in to review
            </h1>
            <p className="max-w-[300px] text-[15px] leading-5 text-muted-foreground">
              Connect your Loyal wallet to inspect and sign this agent approval
              request.
            </p>
            <button
              className="t-hover mt-2 flex h-12 items-center justify-center rounded-full bg-foreground px-7 font-medium text-[16px] text-background leading-5 hover:-translate-y-0.5 hover:bg-foreground/90 active:translate-y-0"
              onClick={openSignIn}
              type="button"
            >
              Connect wallet
            </button>
          </div>
        ) : !liveIntent ? (
          <div className="flex flex-col items-center gap-3 px-6 py-12 text-center">
            <h1 className="font-bold text-[22px] uppercase leading-7 tracking-[-0.22px] text-foreground">
              Request unavailable
            </h1>
            <p className="max-w-[300px] text-[15px] leading-5 text-muted-foreground">
              This approval request has expired, was already processed, or does
              not belong to your account.
            </p>
            <Link
              className="t-hover mt-2 flex h-11 items-center justify-center rounded-full bg-foreground px-6 font-medium text-[15px] text-background leading-5 hover:bg-foreground/90"
              href="/app/agents"
            >
              Back to AI Agents
            </Link>
          </div>
        ) : (
          <ApprovalScreenView liveIntent={liveIntent} />
        )}
      </main>
    </div>
  );
}
