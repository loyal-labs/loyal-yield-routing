"use client";

import Link from "next/link";
import { useRouter, useSearchParams } from "next/navigation";
import { Suspense, useEffect, useState } from "react";

import { ThemedIcon } from "@/components/wallet-workspace/facelift/themed-icon";
import {
  AgentBetaInviteGate,
  approveAgentPairing,
  approveOAuthConsent,
  ConsentPairingView,
  denyAgentPairing,
  fetchAgentBetaStatus,
  joinAgentBetaWaitlist,
  lookupAgentPairing,
  redeemAgentBetaCode,
  type AssistantId,
  type BetaRedeemResult,
} from "@/features/agent-access";
import { useTheme } from "@/hooks/use-theme";

const ASSET_BASE = "/wallet-workspace/facelift";

function parseAssistant(raw: string | null): AssistantId {
  if (
    raw === "chatgpt" ||
    raw === "claude" ||
    raw === "grok" ||
    raw === "dot" ||
    raw === "other"
  ) {
    return raw;
  }
  return "chatgpt";
}

function OAuthAuthorizeContent() {
  const router = useRouter();
  const searchParams = useSearchParams();
  const { isDark, toggleTheme } = useTheme();

  const mode = searchParams.get("mode") === "pairing" ? "pairing" : "oauth";
  const clientId = searchParams.get("client_id") ?? "";
  const redirectUri = searchParams.get("redirect_uri") ?? "";
  const codeChallenge = searchParams.get("code_challenge") ?? "";
  const codeChallengeMethod =
    searchParams.get("code_challenge_method") ?? "S256";
  const oauthState = searchParams.get("state") ?? "";
  const oauthResource = searchParams.get("resource") ?? "";
  const queryAgentName = searchParams.get("agent_name") ?? "";
  const assistant = parseAssistant(
    searchParams.get("assistant") ?? searchParams.get("client_id")
  );
  const pairingCode = (searchParams.get("user_code") ?? "").trim();

  const [loadingStatus, setLoadingStatus] = useState(true);
  const [authenticated, setAuthenticated] = useState(false);
  const [admitted, setAdmitted] = useState(false);
  const [waitlisted, setWaitlisted] = useState(false);
  const [hasEmail, setHasEmail] = useState(false);
  const [resolvedAgentName, setResolvedAgentName] = useState<string | undefined>(
    queryAgentName || undefined
  );

  const hasValidRequest =
    mode === "pairing"
      ? Boolean(pairingCode)
      : Boolean(clientId && redirectUri && codeChallenge);

  useEffect(() => {
    let cancelled = false;
    setLoadingStatus(true);
    void fetchAgentBetaStatus().then((status) => {
      if (cancelled) return;
      if (status) {
        setAuthenticated(true);
        setAdmitted(status.admitted || status.gateMode === "open");
        setWaitlisted(status.waitlisted);
        setHasEmail(status.hasEmail);
        if (mode === "pairing" && pairingCode) {
          void lookupAgentPairing(pairingCode).then((session) => {
            if (!cancelled && session?.agentName) {
              setResolvedAgentName(session.agentName);
            }
          });
        }
      } else {
        setAuthenticated(false);
        setAdmitted(false);
        setWaitlisted(false);
        setHasEmail(false);
      }
      setLoadingStatus(false);
    });
    return () => {
      cancelled = true;
    };
  }, [mode, pairingCode]);

  const handleRedeem = async (code: string): Promise<BetaRedeemResult> => {
    const result = await redeemAgentBetaCode(code);
    if (result === "admitted") setAdmitted(true);
    return result;
  };

  const handleJoinWaitlist = async (
    preferredAssistant: AssistantId,
    email?: string
  ) => {
    const result = await joinAgentBetaWaitlist(preferredAssistant, email);
    if (result.ok) {
      setWaitlisted(true);
      setHasEmail(result.hasEmail);
    }
    return result;
  };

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
        {loadingStatus ? (
          <div className="flex min-h-[280px] items-center justify-center px-6 py-10 text-[15px] text-muted-foreground">
            Checking beta access…
          </div>
        ) : !admitted ? (
          <AgentBetaInviteGate
            hasEmail={hasEmail}
            initialAssistant={assistant}
            onJoinWaitlist={handleJoinWaitlist}
            onRedeem={handleRedeem}
            onSignIn={() => router.push("/app/agents")}
            requiresSignIn={!authenticated}
            standalone
            waitlisted={waitlisted}
          />
        ) : !hasValidRequest ? (
          <div className="flex flex-col items-center gap-3 px-6 py-12 text-center">
            <h1 className="font-bold text-[22px] uppercase leading-7 tracking-[-0.22px] text-foreground">
              Invalid authorization link
            </h1>
            <p className="max-w-[300px] text-[15px] leading-5 text-muted-foreground">
              Start connecting from your AI assistant or open AI Agents in Loyal
              for setup instructions.
            </p>
            <Link
              className="t-hover mt-2 flex h-11 items-center justify-center rounded-full bg-foreground px-6 font-medium text-[15px] text-background leading-5 hover:bg-foreground/90"
              href="/app/agents"
            >
              Open AI Agents
            </Link>
          </div>
        ) : (
          <ConsentPairingView
            agentName={resolvedAgentName}
            assistant={assistant}
            mode={mode}
            onApprove={async ({ scopes, guardrails }) => {
              if (mode === "pairing") {
                return approveAgentPairing({
                  userCode: pairingCode,
                  scopes,
                  guardrails,
                });
              }
              const res = await approveOAuthConsent({
                clientId,
                redirectUri,
                codeChallenge,
                codeChallengeMethod,
                state: oauthState,
                resource: oauthResource,
                scopes,
                guardrails,
              });
              if (!res.ok) return res;
              return { ok: true, redirectUrl: res.redirectUrl };
            }}
            onComplete={() => router.push("/app/agents")}
            onDeny={
              mode === "pairing"
                ? async () => {
                    await denyAgentPairing(pairingCode);
                  }
                : undefined
            }
            pairingCode={pairingCode}
          />
        )}
      </main>
    </div>
  );
}

export default function OAuthAuthorizePage() {
  return (
    <Suspense
      fallback={
        <div className="flex min-h-dvh items-center justify-center bg-muted text-[14px] text-muted-foreground">
          Loading…
        </div>
      }
    >
      <OAuthAuthorizeContent />
    </Suspense>
  );
}
