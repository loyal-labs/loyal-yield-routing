import type { CapturedNetworkRequest } from "posthog-js";

export const DEFAULT_POSTHOG_HOST = "https://us.i.posthog.com";
export const DEFAULT_POSTHOG_PROXY_PATH = "/ingest";

const SENSITIVE_QUERY_KEYS = new Set([
  "access_token",
  "api-key",
  "api_key",
  "apikey",
  "auth",
  "authorization",
  "code",
  "device_code",
  "email",
  "id_token",
  "jwt",
  "key",
  "nonce",
  "otp",
  "password",
  "privy_token",
  "refresh_token",
  "secret",
  "session",
  "sig",
  "signature",
  "state",
  "token",
  "user_code",
]);

const SENSITIVE_HEADER_PATTERN =
  /auth|cookie|csrf|key|password|privy|secret|session|sig|token|xsrf/i;

const SENSITIVE_HOSTS = [
  "auth.privy.io",
  "api.privy.io",
  ".privy.systems",
];

// /api/agent/ carries agent API keys (POST /api/agent/keys returns plainKey),
// pairing codes and OAuth approval redirects; none of it may reach a replay.
const SENSITIVE_PATH_PREFIXES = [
  "/api/agent/",
  "/api/auth/",
  "/api/cap",
  "/api/referrals/claim",
  "/api/smart-accounts/yield-optimization/realtime/token",
];

// The pairing code travels as the path segment after these prefixes.
const PAIRING_CODE_PATH_PATTERN =
  /^(\/(?:api\/agent|app\/agents)\/pair\/)(?!approve$|deny$)[^/]+/;

const IGNORED_NETWORK_HOSTS = [
  "posthog.com",
  "datadoghq.com",
  "analytics.twitter.com",
  "static.ads-twitter.com",
];

const SENSITIVE_JSON_FIELD_PATTERN =
  /("(?:password|passcode|pin|otp|secret|secret_?key|private_?key|mnemonic|seed(?:_?phrase)?|recovery_?phrase|token|access_?token|refresh_?token|id_?token|identity_?token|privy_?id_?token|jwt|authorization|cookie|api_?key|plain_?key|user_?code|device_?code|redirect_?url|email)"\s*:\s*)"(?:\\.|[^"\\])*"/gi;

const JWT_PATTERN =
  /\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b/g;

// Agent API keys (agentmcp.APIKeyPrefix) wherever they appear in a body.
const AGENT_API_KEY_PATTERN = /\bloyal_ak_[A-Za-z0-9_-]+/g;

// FNV-1a over the wallet distinct ID gives the same deterministic 20% bucket
// across reloads and matches the mobile PostHog replay cohort formula.
export function inReplayCohort(distinctId: string): boolean {
  let hash = 2166136261;
  for (let i = 0; i < distinctId.length; i++) {
    hash = Math.imul(hash ^ distinctId.charCodeAt(i), 16777619);
  }
  return (hash >>> 0) % 5 === 0;
}

export function resolvePostHogUiHost(ingestHost: string): string {
  try {
    const parsed = new URL(ingestHost);
    const hostname = parsed.hostname.toLowerCase();
    if (hostname === "us.i.posthog.com" || hostname === "us-assets.i.posthog.com") {
      return "https://us.posthog.com";
    }
    if (hostname === "eu.i.posthog.com" || hostname === "eu-assets.i.posthog.com") {
      return "https://eu.posthog.com";
    }
    return parsed.origin;
  } catch {
    return "https://us.posthog.com";
  }
}

function parseUrl(rawUrl: string): URL | null {
  try {
    const base =
      typeof window !== "undefined" ? window.location.origin : "https://app.askloyal.com";
    return new URL(rawUrl, base);
  } catch {
    return null;
  }
}

function hostMatches(hostname: string, pattern: string): boolean {
  const lower = hostname.toLowerCase();
  if (pattern.startsWith(".")) {
    return lower.endsWith(pattern);
  }
  return lower === pattern || lower.endsWith(`.${pattern}`);
}

function isSensitiveEndpoint(url: URL): boolean {
  if (SENSITIVE_HOSTS.some((host) => hostMatches(url.hostname, host))) {
    return true;
  }
  return SENSITIVE_PATH_PREFIXES.some((prefix) =>
    url.pathname.startsWith(prefix)
  );
}

function isIgnoredAnalyticsRequest(url: URL, proxyPath: string): boolean {
  if (
    url.pathname === proxyPath ||
    url.pathname.startsWith(`${proxyPath}/`)
  ) {
    return true;
  }
  return IGNORED_NETWORK_HOSTS.some((host) => hostMatches(url.hostname, host));
}

function sanitizeUrl(rawUrl: string, stripAllQuery: boolean): string {
  const parsed = parseUrl(rawUrl);
  if (!parsed) {
    return stripAllQuery ? rawUrl.split("?")[0] ?? rawUrl : rawUrl;
  }

  let changed = false;
  const pathname = parsed.pathname.replace(
    PAIRING_CODE_PATH_PATTERN,
    "$1[REDACTED]"
  );
  if (pathname !== parsed.pathname) {
    parsed.pathname = pathname;
    changed = true;
  }

  if (stripAllQuery) {
    parsed.search = "";
    parsed.hash = "";
    return parsed.toString();
  }

  for (const key of [...parsed.searchParams.keys()]) {
    if (SENSITIVE_QUERY_KEYS.has(key.toLowerCase())) {
      parsed.searchParams.set(key, "[REDACTED]");
      changed = true;
    }
  }

  return changed ? parsed.toString() : rawUrl;
}

function sanitizeHeaders(
  headers: Record<string, string> | undefined
): Record<string, string> | undefined {
  if (!headers) {
    return undefined;
  }

  const sanitized: Record<string, string> = {};
  for (const [key, value] of Object.entries(headers)) {
    if (SENSITIVE_HEADER_PATTERN.test(key)) {
      continue;
    }
    sanitized[key] = value;
  }
  return sanitized;
}

function sanitizeBody(body: string | null | undefined): string | null | undefined {
  if (typeof body !== "string" || body.length === 0) {
    return body;
  }

  return body
    .replace(SENSITIVE_JSON_FIELD_PATTERN, '$1"[REDACTED]"')
    .replace(JWT_PATTERN, "[REDACTED_JWT]")
    .replace(AGENT_API_KEY_PATTERN, "[REDACTED_AGENT_KEY]");
}

export function sanitizeCapturedNetworkRequest(
  request: CapturedNetworkRequest,
  proxyPath: string = DEFAULT_POSTHOG_PROXY_PATH
): CapturedNetworkRequest | null {
  const rawName = typeof request.name === "string" ? request.name : "";
  const parsed = rawName ? parseUrl(rawName) : null;

  // Initial navigation/performance entries are required replay metadata;
  // sanitize query parameters but never drop them.
  if (request.isInitial) {
    return {
      ...request,
      name: rawName ? sanitizeUrl(rawName, false) : rawName,
      requestHeaders: undefined,
      responseHeaders: undefined,
      requestBody: undefined,
      responseBody: undefined,
    };
  }

  if (parsed && isIgnoredAnalyticsRequest(parsed, proxyPath)) {
    return null;
  }

  if (parsed && isSensitiveEndpoint(parsed)) {
    return {
      ...request,
      name: sanitizeUrl(rawName, true),
      requestHeaders: undefined,
      responseHeaders: undefined,
      requestBody: undefined,
      responseBody: undefined,
    };
  }

  return {
    ...request,
    name: rawName ? sanitizeUrl(rawName, false) : rawName,
    requestHeaders: sanitizeHeaders(request.requestHeaders),
    responseHeaders: sanitizeHeaders(request.responseHeaders),
    requestBody: sanitizeBody(request.requestBody),
    responseBody: sanitizeBody(request.responseBody),
  };
}
