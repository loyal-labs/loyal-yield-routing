"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { useEffect, useState } from "react";

import { ThemedIcon } from "@/components/wallet-workspace/facelift/themed-icon";
import {
  ApprovalScreenView,
  inspectAgentIntent,
  type LiveApprovalIntent,
} from "@/features/agent-access";
import { useTheme } from "@/hooks/use-theme";

const ASSET_BASE = "/wallet-workspace/facelift";

export default function AppAgentApprovePage() {
  const pathname = usePathname();
  const { isDark, toggleTheme } = useTheme();
  const segments = pathname.split("/").filter(Boolean);
  const intentId = segments[segments.length - 1] ?? "";
  const [liveIntent, setLiveIntent] = useState<LiveApprovalIntent | null>(null);

  useEffect(() => {
    if (!intentId) return;
    let cancelled = false;
    void inspectAgentIntent(intentId).then((found) => {
      if (!cancelled && found) {
        setLiveIntent(found);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [intentId]);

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
        <ApprovalScreenView
          initialScenarioId={intentId}
          liveIntent={liveIntent}
          showScenarioSwitcher={!liveIntent}
        />
      </main>
    </div>
  );
}
