import * as Haptics from "expo-haptics";
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { AppState } from "react-native";

import { onEarnSessionMinted } from "@/lib/solana/earn/earn-session";
import { isWalletRejection } from "@/lib/wallet/rejection";
import { isWalletUnlocked, useWallet } from "@/lib/wallet/wallet-provider";

import {
  detectRequiredPolicyUpdates,
  type RequiredPolicyUpdate,
} from "./required-updates";

type ApplyStatus =
  | { kind: "idle" }
  | { kind: "applying" }
  | { kind: "error"; message: string };

type PolicyUpdatesModel = {
  // Total on-chain policies across every pending update; 0 hides the UI.
  policyCount: number;
  // USDC the update can send back to the wallet; null hides the switch.
  idleReturn: { amountRaw: string; selected: boolean } | null;
  setReturnIdle: (selected: boolean) => void;
  status: ApplyStatus;
  sheetOpen: boolean;
  openSheet: () => void;
  closeSheet: () => void;
  apply: () => Promise<boolean>;
  refresh: () => Promise<void>;
};

const Context = createContext<PolicyUpdatesModel | null>(null);

// Module scope on purpose: survives remounts of the tabs layout but resets on
// a cold start, which is exactly "opens automatically at launch" — "Update
// later" snoozes the sheet until the next launch, never longer.
let autoPromptedThisLaunch = false;

function usePolicyUpdatesModel(): PolicyUpdatesModel {
  const { publicKey, signer, state } = useWallet();
  const walletAddress = isWalletUnlocked(state) ? publicKey : null;
  const walletRef = useRef(walletAddress);
  walletRef.current = walletAddress;
  const signerRef = useRef(signer);
  signerRef.current = signer;
  const readVersion = useRef(0);

  const [updates, setUpdates] = useState<{
    walletAddress: string;
    items: RequiredPolicyUpdate[];
  } | null>(null);
  const [status, setStatus] = useState<ApplyStatus>({ kind: "idle" });
  const [sheetOpen, setSheetOpen] = useState(false);
  // Null until the owner touches the switch: the server's default applies.
  const [returnIdle, setReturnIdle] = useState<boolean | null>(null);

  const refresh = useCallback(async () => {
    if (!walletAddress) return;
    const version = ++readVersion.current;
    const items = await detectRequiredPolicyUpdates(walletAddress);
    if (
      readVersion.current === version &&
      walletRef.current === walletAddress
    ) {
      setUpdates({ walletAddress, items });
    }
  }, [walletAddress]);

  useEffect(() => {
    setUpdates(null);
    setStatus({ kind: "idle" });
    setSheetOpen(false);
    setReturnIdle(null);
    void refresh();
  }, [refresh]);

  useEffect(() => {
    const subscription = AppState.addEventListener("change", (next) => {
      if (next === "active") void refresh();
    });
    return () => subscription.remove();
  }, [refresh]);

  useEffect(
    () =>
      onEarnSessionMinted((minted) => {
        if (minted === walletRef.current) void refresh();
      }),
    [refresh],
  );

  const items =
    updates && updates.walletAddress === walletAddress ? updates.items : [];
  const policyCount = items.reduce((sum, item) => sum + item.policyCount, 0);

  useEffect(() => {
    if (policyCount > 0 && !autoPromptedThisLaunch) {
      autoPromptedThisLaunch = true;
      setSheetOpen(true);
    }
  }, [policyCount]);

  const itemsRef = useRef(items);
  itemsRef.current = items;

  const offer = items.find((item) => item.idleReturn)?.idleReturn;
  const returnSelected = offer ? (returnIdle ?? offer.default) : false;
  const returnSelectedRef = useRef(returnSelected);
  returnSelectedRef.current = returnSelected;
  const offeredRaw = offer?.amountRaw ?? null;
  const idleReturn = useMemo(
    () =>
      offeredRaw === null
        ? null
        : { amountRaw: offeredRaw, selected: returnSelected },
    [offeredRaw, returnSelected],
  );

  const apply = useCallback(async () => {
    const activeSigner = signerRef.current;
    const pending = itemsRef.current;
    if (!activeSigner || pending.length === 0) return false;
    setStatus({ kind: "applying" });
    try {
      // In order: a later update may assume an earlier one landed.
      for (const update of pending) {
        await update.apply(activeSigner, {
          returnIdle: returnSelectedRef.current,
        });
      }
      void Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success);
      setStatus({ kind: "idle" });
      setSheetOpen(false);
      // The server re-reads the chain; clear optimistically meanwhile.
      if (walletRef.current) {
        setUpdates({ walletAddress: walletRef.current, items: [] });
      }
      void refresh();
      return true;
    } catch (error) {
      if (isWalletRejection(error)) {
        // Declining in the wallet is a choice; stay on the sheet quietly.
        setStatus({ kind: "idle" });
      } else {
        console.error("[policy-updates] apply failed", error);
        setStatus({
          kind: "error",
          message:
            error instanceof Error
              ? error.message
              : "The security update failed. Try again.",
        });
      }
      // Something may have landed before the failure; re-read the chain.
      void refresh();
      return false;
    }
  }, [refresh]);

  const openSheet = useCallback(() => {
    setStatus((current) =>
      current.kind === "error" ? { kind: "idle" } : current,
    );
    setSheetOpen(true);
  }, []);
  const closeSheet = useCallback(() => setSheetOpen(false), []);

  return useMemo(
    () => ({
      policyCount,
      idleReturn,
      setReturnIdle,
      status,
      sheetOpen: sheetOpen && policyCount > 0,
      openSheet,
      closeSheet,
      apply,
      refresh,
    }),
    [
      policyCount,
      idleReturn,
      status,
      sheetOpen,
      openSheet,
      closeSheet,
      apply,
      refresh,
    ],
  );
}

export function PolicyUpdatesProvider({ children }: { children: ReactNode }) {
  const model = usePolicyUpdatesModel();
  return <Context.Provider value={model}>{children}</Context.Provider>;
}

export function usePolicyUpdates(): PolicyUpdatesModel {
  const model = useContext(Context);
  if (!model) {
    throw new Error("usePolicyUpdates must be used inside PolicyUpdatesProvider");
  }
  return model;
}
