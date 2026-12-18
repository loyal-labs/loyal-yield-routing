import type {
  AgentBetaStatus,
  AssistantId,
  BetaRedeemResult,
  BetaWaitlistJoinResult,
} from "../types";

export async function fetchAgentBetaStatus(): Promise<AgentBetaStatus | null> {
  try {
    const res = await fetch("/api/agent/beta/status", {
      credentials: "include",
      headers: { Accept: "application/json" },
    });
    if (!res.ok) return null;
    const data = (await res.json()) as Partial<AgentBetaStatus>;
    if (typeof data.admitted !== "boolean") return null;
    return {
      admitted: data.admitted,
      gateMode: data.gateMode === "open" ? "open" : "invite_only",
      waitlisted: Boolean(data.waitlisted),
      hasEmail: Boolean(data.hasEmail),
      preferredAssistant: data.preferredAssistant ?? null,
    };
  } catch {
    return null;
  }
}

export async function redeemAgentBetaCode(
  code: string
): Promise<BetaRedeemResult> {
  try {
    const res = await fetch("/api/agent/beta/redeem", {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
      },
      body: JSON.stringify({ code }),
    });
    if (res.ok) return "admitted";
    const payload = (await res.json().catch(() => null)) as {
      error?: { code?: string };
    } | null;
    const errCode = payload?.error?.code;
    if (res.status === 429 || errCode === "rate_limited") return "rate_limited";
    if (res.status === 403 || errCode === "beta_access_revoked") return "revoked";
    if (errCode === "code_used") return "used";
    if (errCode === "code_expired") return "expired";
    if (errCode === "code_disabled") return "disabled";
    if (res.status === 400 || errCode === "invalid_code") return "invalid";
    return "error";
  } catch {
    return "error";
  }
}

export async function joinAgentBetaWaitlist(
  preferredAssistant: AssistantId,
  email?: string
): Promise<BetaWaitlistJoinResult> {
  try {
    const trimmedEmail = email?.trim();
    const res = await fetch("/api/agent/beta/waitlist", {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
      },
      body: JSON.stringify(
        trimmedEmail
          ? { preferredAssistant, email: trimmedEmail }
          : { preferredAssistant }
      ),
    });
    if (res.ok) {
      const data = (await res.json().catch(() => null)) as Partial<AgentBetaStatus> | null;
      return { ok: true, hasEmail: Boolean(data?.hasEmail ?? trimmedEmail) };
    }
    const payload = (await res.json().catch(() => null)) as {
      error?: { message?: string };
    } | null;
    return {
      ok: false,
      error:
        payload?.error?.message ?? "Could not join waitlist right now. Try again.",
    };
  } catch {
    return {
      ok: false,
      error: "Could not join waitlist right now. Check your connection and try again.",
    };
  }
}
