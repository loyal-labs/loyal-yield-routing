import { useEffect, useRef } from "react";

/**
 * Moves focus into a dialog while it is open, keeps Tab inside it and gives
 * focus back on close. Focus lands on the panel rather than on a button, so a
 * key press meant for the page can't start signing when the modal opens by
 * itself. The panel needs tabIndex={-1}.
 */
export function useDialogFocus(isOpen: boolean) {
  const panelRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const panel = panelRef.current;
    if (!(isOpen && panel)) {
      return;
    }
    const previous =
      document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null;
    // The panel is still offscreen here; focusing must not scroll to it.
    panel.focus({ preventScroll: true });

    const trapTab = (event: KeyboardEvent) => {
      if (event.key !== "Tab") {
        return;
      }
      const buttons = [
        ...panel.querySelectorAll<HTMLElement>("button:not(:disabled)"),
      ];
      const first = buttons[0];
      const last = buttons.at(-1);
      const active = document.activeElement;
      if (event.shiftKey && (active === first || active === panel)) {
        event.preventDefault();
        last?.focus();
      } else if (!event.shiftKey && (active === last || !last)) {
        event.preventDefault();
        first?.focus();
      }
    };
    panel.addEventListener("keydown", trapTab);
    return () => {
      panel.removeEventListener("keydown", trapTab);
      previous?.focus({ preventScroll: true });
    };
  }, [isOpen]);

  return panelRef;
}
