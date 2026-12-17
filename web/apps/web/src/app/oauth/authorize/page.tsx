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
  PREVIEW_INVITE_CODE,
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
  const pairingCode = searchParams.get("user_code") ?? "XY77-KP29";
  const gatedPreview = searchParams.get("gated") === "1";

  const [isPreview, setIsPreview] = useState(true);
  const [admitted, setAdmitted] = useState(!gatedPreview);
  const [waitlisted, setWaitlisted] = useState(false);
  const [resolvedAgentName, setResolvedAgentName] = useState<string | undefined>(
    queryAgentName || undefined
  );

  const hasLiveOAuthParams =
    mode === "oauth" && Boolean(clientId && redirectUri && codeChallenge);

  useEffect(() => {
    let cancelled = false;
    void fetchAgentBetaStatus().then((status) => {
      if (cancelled) return;
      if (status) {
        setIsPreview(false);
        setAdmitted(status.admitted || status.gateMode === "open");
        setWaitlisted(status.waitlisted);
        if (mode === "pairing" && searchParams.get("user_code")) {
          void lookupAgentPairing(pairingCode).then((session) => {
            if (!cancelled && session?.agentName) {
              setResolvedAgentName(session.agentName);
            }
          });
        }
      } else {
        setIsPreview(true);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [mode, pairingCode, searchParams]);

  const handleRedeem = async (code: string): Promise<BetaRedeemResult> => {
    if (isPreview) {
      await new Promise((resolve) => window.setTimeout(resolve, 300));
      if (code.toUpperCase() === PREVIEW_INVITE_CODE) {
        setAdmitted(true);
        return "admitted";
      }
      return "invalid";
    }
    const result = await redeemAgentBetaCode(code);
    if (result === "admitted") setAdmitted(true);
    return result;
  };

  const handleJoinWaitlist = async (
    preferredAssistant: AssistantId
  ): Promise<boolean> => {
    if (isPreview) {
      setWaitlisted(true);
      return true;
    }
    const ok = await joinAgentBetaWaitlist(preferredAssistant);
    if (ok) setWaitlisted(true);
    return ok;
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
        <div className="flex items-center gap-1">
          {isPreview ? (
            <button
              className="t-hover rounded-full bg-accent px-3 py-1.5 font-medium text-[12px] text-muted-foreground hover:bg-accent-selected hover:text-foreground"
              onClick={() => setAdmitted((prev) => !prev)}
              type="button"
            >
              {admitted ? "Test beta gate" : "Skip gate"}
            </button>
          ) : null}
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
      </div>

      <main className="flex w-full max-w-[420px] flex-col overflow-clip rounded-3xl bg-card">
        {!admitted ? (
          <AgentBetaInviteGate
            initialAssistant={assistant}
            isPreview={isPreview}
            onJoinWaitlist={handleJoinWaitlist}
            onRedeem={handleRedeem}
            standalone
            waitlisted={waitlisted}
          />
        ) : (
          <ConsentPairingView
            agentName={resolvedAgentName}
            allowModeSwitch={isPreview}
            assistant={assistant}
            initialMode={mode}
            onApprove={
              !isPreview && (hasLiveOAuthParams || mode === "pairing")
                ? async ({ scopes, guardrails }) => {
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
                  }
                : undefined
            }
            onComplete={() => router.push("/app/agents?view=hub")}
            onDeny={
              !isPreview && mode === "pairing"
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
