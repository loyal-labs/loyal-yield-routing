import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useMemo,
  useState,
} from "react";

import { mmkv } from "@/lib/storage";

const BALANCE_HIDDEN_KEY = "loyal:balance-hidden";

export const HIDDEN_BALANCE_MASK = "••••";

type BalanceVisibilityContextValue = {
  isBalanceHidden: boolean;
  toggleBalanceHidden: () => void;
};

const BalanceVisibilityContext = createContext<BalanceVisibilityContextValue>({
  isBalanceHidden: false,
  toggleBalanceHidden: () => {},
});

function readStoredBalanceHidden(): boolean {
  try {
    return mmkv.getBoolean(BALANCE_HIDDEN_KEY) === true;
  } catch {
    return false;
  }
}

function writeStoredBalanceHidden(hidden: boolean): void {
  try {
    mmkv.setBoolean(BALANCE_HIDDEN_KEY, hidden);
  } catch {
    // Non-fatal: privacy preference still updates in memory for this session.
  }
}

export function BalanceVisibilityProvider({
  children,
}: {
  children: ReactNode;
}) {
  const [isBalanceHidden, setIsBalanceHidden] = useState(
    readStoredBalanceHidden,
  );

  const toggleBalanceHidden = useCallback(() => {
    setIsBalanceHidden((current) => {
      const next = !current;
      writeStoredBalanceHidden(next);
      return next;
    });
  }, []);

  const value = useMemo(
    () => ({ isBalanceHidden, toggleBalanceHidden }),
    [isBalanceHidden, toggleBalanceHidden],
  );

  return (
    <BalanceVisibilityContext.Provider value={value}>
      {children}
    </BalanceVisibilityContext.Provider>
  );
}

export function useBalanceVisibility(): BalanceVisibilityContextValue {
  return useContext(BalanceVisibilityContext);
}
