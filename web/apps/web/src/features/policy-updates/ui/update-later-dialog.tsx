"use client";

import { useEscapeOverlay } from "@/components/wallet-workspace/facelift/escape-owner";
import { SheetReveal } from "@/components/wallet-workspace/facelift/sheet-reveal";

import { useDialogFocus } from "./use-dialog-focus";

// Confirmation before the required-update modal closes (Figma 1502:99036).
export function UpdateLaterDialog({
  isOpen,
  onCancel,
  onConfirm,
}: {
  isOpen: boolean;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  const panelRef = useDialogFocus(isOpen);
  useEscapeOverlay(isOpen, onCancel);

  return (
    <SheetReveal
      isOpen={isOpen}
      label="Update later?"
      onClose={onCancel}
      scrimClassName="fixed inset-0 z-[60] flex items-center justify-center bg-black/20 p-8"
      sheetClassName="w-[360px] max-w-full overflow-clip rounded-3xl bg-card shadow-[0px_15px_75px_0px_rgba(0,0,0,0.18)]"
    >
      <div className="outline-none" ref={panelRef} tabIndex={-1}>
        <div className="flex flex-col gap-3 px-8 pt-8 pb-4">
          <h2 className="font-semibold text-[24px] text-foreground leading-7 tracking-[-0.24px]">
            Update later?
          </h2>
          <p className="text-balance text-[16px] text-muted-foreground leading-5">
            The extra protection won’t work until you complete the update.
          </p>
        </div>
        <div className="flex gap-3 p-4">
          <button
            className="t-hover flex h-12 flex-1 items-center justify-center rounded-full bg-accent font-medium text-[16px] text-foreground leading-5 hover:bg-accent-active"
            onClick={onCancel}
            type="button"
          >
            Cancel
          </button>
          <button
            className="t-hover flex h-12 flex-1 items-center justify-center rounded-full bg-primary font-medium text-[16px] text-white leading-5 hover:bg-primary/90"
            onClick={onConfirm}
            type="button"
          >
            Update later
          </button>
        </div>
      </div>
    </SheetReveal>
  );
}
