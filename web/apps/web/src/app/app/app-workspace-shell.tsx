"use client";

import { usePathname } from "next/navigation";

import { AutodepositMockSheet } from "@/components/wallet-sidebar/autodeposit-mock-sheet";
import { WorkspaceFaceliftShell } from "@/components/wallet-workspace/facelift/shell";
import { useClaimPendingCode } from "@/features/referrals/use-claim-pending-code";

export function AppWorkspaceShell() {
  useClaimPendingCode();
  const pathname = usePathname();
  if (pathname.startsWith("/app/agent-approve")) {
    return null;
  }
  return (
    <>
      <WorkspaceFaceliftShell />
      <AutodepositMockSheet />
    </>
  );
}
