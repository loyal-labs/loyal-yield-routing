import type { BottomSheetModal } from "@gorhom/bottom-sheet";
import { useCallback, useEffect, useRef } from "react";

export type BottomSheetModalPhase =
  | "closed"
  | "presenting"
  | "open"
  | "dismissing";

export type BottomSheetModalHandle = Pick<
  BottomSheetModal,
  "present" | "dismiss" | "snapToIndex"
>;

type ControllerOptions = {
  getSheet: () => BottomSheetModalHandle | null;
  onDismiss: () => void;
  onChange?: (index: number) => void;
  scheduleFrame?: (cb: () => void) => number;
  cancelFrame?: (id: number) => void;
  scheduleTimer?: (cb: () => void, ms: number) => ReturnType<typeof setTimeout>;
  cancelTimer?: (id: ReturnType<typeof setTimeout>) => void;
  dismissFallbackMs?: number;
};

const DEFAULT_DISMISS_FALLBACK_MS = 700;

/**
 * Coordinates React `open` state with `@gorhom/bottom-sheet`'s imperative
 * `BottomSheetModal` lifecycle.
 *
 * Prevents three races in `@gorhom/bottom-sheet`:
 * 1. `present()` defers mounting inside `requestAnimationFrame`, so a synchronous
 *    `dismiss()` right after `present()` hits `handleDismiss`'s early-exit no-op
 *    and leaves the modal open while React thinks `open === false`.
 * 2. Calling `present()` while a sheet is mid-`forceClose` collides with the
 *    active dismiss animation, causing `onDismiss` to immediately close the
 *    re-opened sheet (or leaving `open === true` permanently stuck).
 * 3. If a dismiss is dropped before `BottomSheet` mounts, a bounded watchdog
 *    recovers the controller back to `closed` (or replays a queued `present`).
 */
export function createBottomSheetModalController(options: ControllerOptions) {
  const scheduleFrame =
    options.scheduleFrame ?? ((cb: () => void) => requestAnimationFrame(cb));
  const cancelFrame =
    options.cancelFrame ?? ((id: number) => cancelAnimationFrame(id));
  const scheduleTimer =
    options.scheduleTimer ?? ((cb: () => void, ms: number) => setTimeout(cb, ms));
  const cancelTimer =
    options.cancelTimer ??
    ((id: ReturnType<typeof setTimeout>) => clearTimeout(id));
  const dismissFallbackMs =
    options.dismissFallbackMs ?? DEFAULT_DISMISS_FALLBACK_MS;

  let phase: BottomSheetModalPhase = "closed";
  let pendingPresent = false;
  let dismissDispatched = false;
  let deferredFrameId: number | null = null;
  let dismissWatchdogId: ReturnType<typeof setTimeout> | null = null;
  let lastOpen = false;
  let lastNonce: number | undefined;

  const clearPendingFrame = () => {
    if (deferredFrameId !== null) {
      cancelFrame(deferredFrameId);
      deferredFrameId = null;
    }
  };

  const clearDismissWatchdog = () => {
    if (dismissWatchdogId !== null) {
      cancelTimer(dismissWatchdogId);
      dismissWatchdogId = null;
    }
  };

  const presentNow = () => {
    clearPendingFrame();
    clearDismissWatchdog();
    pendingPresent = false;
    dismissDispatched = false;
    const sheet = options.getSheet();
    if (!sheet) {
      phase = "closed";
      return;
    }
    phase = "presenting";
    sheet.present();
  };

  const finishDismiss = () => {
    clearPendingFrame();
    clearDismissWatchdog();
    dismissDispatched = false;
    if (pendingPresent) {
      presentNow();
      return;
    }
    phase = "closed";
    options.onDismiss();
  };

  const armDismissWatchdog = () => {
    clearDismissWatchdog();
    dismissWatchdogId = scheduleTimer(() => {
      dismissWatchdogId = null;
      if (phase === "dismissing") {
        finishDismiss();
      }
    }, dismissFallbackMs);
  };

  const dismissNow = (notifyIfClosed: boolean) => {
    pendingPresent = false;
    if (phase === "dismissing") {
      return;
    }
    if (phase === "closed") {
      if (notifyIfClosed) {
        options.onDismiss();
      }
      return;
    }
    const wasPresenting = phase === "presenting";
    phase = "dismissing";
    dismissDispatched = false;
    armDismissWatchdog();
    if (wasPresenting) {
      clearPendingFrame();
      // Wait two animation frames so `BottomSheetModal.present()`'s internal
      // rAF mounts `<BottomSheet>` before we invoke `dismiss()`.
      deferredFrameId = scheduleFrame(() => {
        deferredFrameId = scheduleFrame(() => {
          deferredFrameId = null;
          if (phase === "dismissing") {
            dismissDispatched = true;
            options.getSheet()?.dismiss();
          }
        });
      });
      return;
    }
    dismissDispatched = true;
    options.getSheet()?.dismiss();
  };

  return {
    getPhase: () => phase,

    sync(open: boolean, openNonce?: number) {
      const nonceChanged =
        openNonce !== undefined && openNonce !== lastNonce;
      const openChanged = open !== lastOpen;
      lastOpen = open;
      lastNonce = openNonce;

      if (!openChanged && !nonceChanged) {
        return;
      }

      if (open) {
        if (phase === "dismissing") {
          clearPendingFrame();
          if (!dismissDispatched) {
            // The sheet never actually dispatched `dismiss()`, so it is still
            // mounting from the earlier `present()`. Cancel the pending close.
            clearDismissWatchdog();
            pendingPresent = false;
            phase = "presenting";
          } else {
            pendingPresent = true;
          }
        } else if (phase === "closed") {
          presentNow();
        } else {
          pendingPresent = false;
          if (phase === "open") {
            options.getSheet()?.snapToIndex(0);
          }
        }
      } else {
        dismissNow(false);
      }
    },

    requestDismiss() {
      dismissNow(true);
    },

    handleChange(index: number) {
      if (index >= 0) {
        if (phase === "presenting") {
          phase = "open";
        } else if (phase === "dismissing") {
          dismissDispatched = true;
          options.getSheet()?.dismiss();
        }
      }
      options.onChange?.(index);
    },

    handleDismiss() {
      finishDismiss();
    },

    dispose() {
      clearPendingFrame();
      clearDismissWatchdog();
    },
  };
}

export function useControlledBottomSheetModal({
  open,
  openNonce,
  onDismiss,
  onChange,
}: {
  open: boolean;
  openNonce?: number;
  onDismiss: () => void;
  onChange?: (index: number) => void;
}) {
  const ref = useRef<BottomSheetModal>(null);
  const onDismissRef = useRef(onDismiss);
  onDismissRef.current = onDismiss;
  const onChangeRef = useRef(onChange);
  onChangeRef.current = onChange;

  const controllerRef = useRef<ReturnType<
    typeof createBottomSheetModalController
  > | null>(null);
  if (!controllerRef.current) {
    controllerRef.current = createBottomSheetModalController({
      getSheet: () => ref.current,
      onDismiss: () => onDismissRef.current(),
      onChange: (index) => onChangeRef.current?.(index),
    });
  }

  useEffect(() => {
    controllerRef.current?.sync(open, openNonce);
  }, [open, openNonce]);

  useEffect(() => {
    const controller = controllerRef.current;
    return () => {
      controller?.dispose();
    };
  }, []);

  const handleChange = useCallback((index: number) => {
    controllerRef.current?.handleChange(index);
  }, []);

  const handleDismiss = useCallback(() => {
    controllerRef.current?.handleDismiss();
  }, []);

  const requestDismiss = useCallback(() => {
    controllerRef.current?.requestDismiss();
  }, []);

  return {
    ref,
    handleChange,
    handleDismiss,
    requestDismiss,
  };
}
