"use client";

import { LoaderCircle } from "lucide-react";
import Image from "next/image";
import { useEffect, useState } from "react";

import { formatUsdAmount } from "@/components/wallet-workspace/facelift/action-screens";
import { useEscapeOverlay } from "@/components/wallet-workspace/facelift/escape-owner";
import { SheetReveal } from "@/components/wallet-workspace/facelift/sheet-reveal";
import { ThemedIcon } from "@/components/wallet-workspace/facelift/themed-icon";

import type { RequiredPolicyUpdates } from "../use-required-policy-updates";
import { UpdateLaterDialog } from "./update-later-dialog";
import { useDialogFocus } from "./use-dialog-focus";

const ASSET_BASE = "/wallet-workspace/facelift";

// "Required security update" (Figma 1502:98689). Opens by itself once per page
// load while an update is pending, and from the card. It never closes silently:
// "Not now", the backdrop and Esc all ask "Update later?" first, because the
// protection only works once signed.
export function SecurityUpdateModal({
  updates,
}: {
  updates: RequiredPolicyUpdates;
}) {
  const { apply, close, idleReturn, isBlocked, isOpen, setReturnIdle, status } =
    updates;
  const [isConfirmingLater, setIsConfirmingLater] = useState(false);
  const isApplying = status.kind === "applying";
  const panelRef = useDialogFocus(isOpen);

  const askLater = () => {
    if (!isApplying) {
      setIsConfirmingLater(true);
    }
  };
  useEscapeOverlay(isOpen, askLater);

  useEffect(() => {
    if (!isOpen) {
      setIsConfirmingLater(false);
    }
  }, [isOpen]);

  return (
    <>
      <SheetReveal
        isOpen={isOpen}
        label="Required security update"
        onClose={askLater}
        scrimClassName="fixed inset-0 z-50 flex items-center justify-center bg-black/20 p-4 backdrop-blur-[4px] max-[795px]:items-end max-[795px]:bg-white/60 max-[795px]:p-0 max-[795px]:pt-8"
        sheetClassName="flex max-h-full w-[400px] max-w-full flex-col overflow-y-auto rounded-3xl bg-card max-[795px]:w-full max-[795px]:rounded-b-none max-[795px]:shadow-[0px_-10px_40px_-10px_rgba(0,0,0,0.2)]"
      >
        <div className="outline-none" ref={panelRef} tabIndex={-1}>
          <div className="flex justify-center pt-12 pb-8">
            <Image
              alt=""
              height={128}
              priority
              src={`${ASSET_BASE}/security-shield.svg`}
              width={128}
            />
          </div>
          <div className="flex flex-col gap-3 px-8 py-4">
            <h2 className="text-balance font-semibold text-[36px] text-foreground leading-10 tracking-[-0.72px]">
              Required security update
            </h2>
            <p className="text-balance text-[16px] text-muted-foreground leading-5">
              We’ve added extra safeguards to Loyal’s automation. To apply this
              required update, review and sign the transaction in your wallet.
            </p>
            {idleReturn ? (
              <div className="flex items-center gap-3 rounded-2xl bg-muted p-4">
                <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <span className="font-medium text-[16px] text-foreground leading-5">
                    Send $
                    {formatUsdAmount(Number(idleReturn.amountRaw) / 1_000_000)}{" "}
                    back to your wallet
                  </span>
                  <span className="text-[13px] text-muted-foreground leading-4">
                    This USDC is idle in your Earn vault. If this is off, it
                    stays there.
                  </span>
                </div>
                <button
                  aria-checked={idleReturn.isSelected}
                  aria-label="Send idle USDC back to your wallet"
                  className={`t-hover relative inline-flex h-8 w-[52px] shrink-0 items-center rounded-full p-1 transition-colors disabled:opacity-60 ${
                    idleReturn.isSelected ? "bg-foreground" : "bg-accent-selected"
                  }`}
                  disabled={isApplying}
                  onClick={() => setReturnIdle(!idleReturn.isSelected)}
                  role="switch"
                  type="button"
                >
                  <span
                    className={`size-6 rounded-full bg-background shadow-sm transition-transform ${
                      idleReturn.isSelected ? "translate-x-5" : "translate-x-0"
                    }`}
                  />
                </button>
              </div>
            ) : null}
            {status.kind === "error" ? (
              <p
                className="max-h-32 overflow-y-auto break-words text-[13px] text-destructive leading-4"
                role="alert"
              >
                {status.message}
              </p>
            ) : null}
          </div>
          <div className="flex flex-col gap-3 px-6 pt-4 pb-6">
            <button
              aria-busy={isApplying}
              className="t-hover flex h-12 w-full items-center justify-center gap-2 rounded-full bg-foreground font-medium text-[16px] text-background leading-5 enabled:hover:-translate-y-0.5 enabled:hover:bg-foreground/90 enabled:active:translate-y-0 disabled:opacity-60"
              disabled={isApplying || isBlocked}
              onClick={() => void apply()}
              type="button"
            >
              {isApplying ? (
                <>
                  <LoaderCircle
                    aria-hidden="true"
                    className="size-5 animate-spin motion-reduce:animate-none"
                  />
                  Updating…
                </>
              ) : (
                "Review and sign"
              )}
            </button>
            <button
              className="t-hover flex h-12 w-full items-center justify-center gap-1.5 rounded-full bg-destructive/[0.14] font-medium text-[16px] text-destructive leading-5 enabled:hover:bg-destructive/20 disabled:opacity-40"
              disabled={isApplying}
              onClick={askLater}
              type="button"
            >
              <ThemedIcon
                className="size-6"
                src={`${ASSET_BASE}/icon-warning-triangle.svg`}
              />
              Not now
            </button>
          </div>
        </div>
      </SheetReveal>
      <UpdateLaterDialog
        isOpen={isOpen && isConfirmingLater}
        onCancel={() => setIsConfirmingLater(false)}
        onConfirm={() => {
          setIsConfirmingLater(false);
          close();
        }}
      />
    </>
  );
}
