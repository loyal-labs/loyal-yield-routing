import type { Referrals } from "@loyal-labs/api";
import { useCallback, useEffect, useRef, useState } from "react";

import {
  deliberateSession,
  isEarnSignInFailure,
} from "@/lib/solana/earn/earn-session";
import { isWalletUnlocked, useWallet } from "@/lib/wallet/wallet-provider";
import { fetchReferrals, ReferralsApiError } from "@/services/api";

export function useReferrals() {
  const { publicKey, signer, state } = useWallet();
  const wallet = isWalletUnlocked(state) ? publicKey : null;
  const current = useRef(wallet);
  current.current = wallet;
  const signerRef = useRef(signer);
  signerRef.current = signer;
  const readVersion = useRef(0);

  const [data, setData] = useState<Referrals | null>(null);
  const [failed, setFailed] = useState(false);
  const [authRequired, setAuthRequired] = useState(false);
  const [signInError, setSignInError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);

  const refresh = useCallback(
    async (options?: { signIn?: boolean }) => {
      if (!wallet) return;
      const version = ++readVersion.current;
      const isCurrent = () =>
        current.current === wallet && readVersion.current === version;

      setLoading(true);
      try {
        if (options?.signIn && signerRef.current) {
          await deliberateSession(signerRef.current);
        }
        const next = await fetchReferrals(wallet, {
          interactive: options?.signIn,
        });
        if (isCurrent()) {
          setData(next);
          setFailed(false);
          setAuthRequired(false);
          setSignInError(null);
        }
      } catch (err) {
        if (isCurrent()) {
          const signInFailed = isEarnSignInFailure(err);
          setFailed(true);
          setAuthRequired(
            signInFailed ||
              (err instanceof ReferralsApiError && err.status === 401),
          );
          if (signInFailed) setSignInError(err.message);
        }
      } finally {
        if (isCurrent()) {
          setLoading(false);
        }
      }
    },
    [wallet],
  );

  useEffect(() => {
    readVersion.current += 1;
    setData(null);
    setFailed(false);
    setAuthRequired(false);
    setSignInError(null);
    void refresh();
  }, [refresh]);

  return { data, failed, authRequired, signInError, loading, refresh };
}
