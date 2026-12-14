const DEFAULT_POSTHOG_API_ORIGIN = "https://us.i.posthog.com";
const DEFAULT_POSTHOG_ASSET_ORIGIN = "https://us-assets.i.posthog.com";

const FORWARDED_REQUEST_HEADERS = [
  "accept",
  "accept-language",
  "content-encoding",
  "content-type",
  "forwarded",
  "origin",
  "referer",
  "user-agent",
  "x-forwarded-for",
  "x-real-ip",
  "x-vercel-forwarded-for",
] as const;

// Fetch transparently decompresses upstreamResponse.body, so omit
// content-encoding and content-length to avoid a mismatch with the body bytes.
const FORWARDED_RESPONSE_HEADERS = [
  "cache-control",
  "content-type",
  "date",
  "etag",
  "vary",
] as const;

const POSTHOG_AUTH_PATTERN = /^Bearer ph[csx]_/i;

function resolvePostHogOrigins(): { apiOrigin: string; assetOrigin: string } {
  const configured = process.env.NEXT_PUBLIC_POSTHOG_HOST?.trim();
  if (!configured) {
    return {
      apiOrigin: DEFAULT_POSTHOG_API_ORIGIN,
      assetOrigin: DEFAULT_POSTHOG_ASSET_ORIGIN,
    };
  }

  try {
    const parsed = new URL(configured);
    const hostname = parsed.hostname.toLowerCase();
    if (hostname === "us.i.posthog.com") {
      return {
        apiOrigin: parsed.origin,
        assetOrigin: "https://us-assets.i.posthog.com",
      };
    }
    if (hostname === "eu.i.posthog.com") {
      return {
        apiOrigin: parsed.origin,
        assetOrigin: "https://eu-assets.i.posthog.com",
      };
    }
    return {
      apiOrigin: parsed.origin,
      assetOrigin: parsed.origin,
    };
  } catch {
    return {
      apiOrigin: DEFAULT_POSTHOG_API_ORIGIN,
      assetOrigin: DEFAULT_POSTHOG_ASSET_ORIGIN,
    };
  }
}

function buildUpstreamUrl(request: Request, path: string[]): URL {
  const requestUrl = new URL(request.url);
  const { apiOrigin, assetOrigin } = resolvePostHogOrigins();
  const isAssetPath = path[0] === "static" || path[0] === "array";
  const origin = isAssetPath ? assetOrigin : apiOrigin;
  const trailingSlash = requestUrl.pathname.endsWith("/") ? "/" : "";
  const upstreamUrl = new URL(`${origin}/${path.join("/")}${trailingSlash}`);
  upstreamUrl.search = requestUrl.search;
  return upstreamUrl;
}

function buildUpstreamHeaders(request: Request): Headers {
  const headers = new Headers();

  for (const headerName of FORWARDED_REQUEST_HEADERS) {
    const headerValue = request.headers.get(headerName);
    if (headerValue) {
      headers.set(headerName, headerValue);
    }
  }

  // Never forward cf-connecting-ip upstream: us-assets.i.posthog.com is fronted
  // by Cloudflare and rejects forwarded CF-Connecting-IP headers with HTTP 403
  // (Error 1000). Preserve client IP via standard forwarding headers instead.
  const cfConnectingIp = request.headers.get("cf-connecting-ip")?.trim();
  if (cfConnectingIp) {
    if (!headers.has("x-forwarded-for")) {
      headers.set("x-forwarded-for", cfConnectingIp);
    }
    if (!headers.has("x-real-ip")) {
      headers.set("x-real-ip", cfConnectingIp);
    }
  }

  const authHeader = request.headers.get("authorization")?.trim();
  if (authHeader && POSTHOG_AUTH_PATTERN.test(authHeader)) {
    headers.set("authorization", authHeader);
  }

  return headers;
}

function buildResponseHeaders(headers: Headers): Headers {
  const nextHeaders = new Headers();

  for (const headerName of FORWARDED_RESPONSE_HEADERS) {
    const headerValue = headers.get(headerName);
    if (headerValue) {
      nextHeaders.set(headerName, headerValue);
    }
  }

  return nextHeaders;
}

async function proxyPostHogRequest(
  request: Request,
  path: string[]
): Promise<Response> {
  const upstreamResponse = await fetch(buildUpstreamUrl(request, path), {
    method: request.method,
    headers: buildUpstreamHeaders(request),
    body:
      request.method === "GET" || request.method === "HEAD"
        ? undefined
        : await request.arrayBuffer(),
    redirect: "manual",
  });

  return new Response(
    request.method === "HEAD" ? null : upstreamResponse.body,
    {
      status: upstreamResponse.status,
      statusText: upstreamResponse.statusText,
      headers: buildResponseHeaders(upstreamResponse.headers),
    }
  );
}

export async function GET(
  request: Request,
  { params }: { params: Promise<{ path: string[] }> }
) {
  const { path } = await params;
  return proxyPostHogRequest(request, path);
}

export async function HEAD(
  request: Request,
  { params }: { params: Promise<{ path: string[] }> }
) {
  const { path } = await params;
  return proxyPostHogRequest(request, path);
}

export async function POST(
  request: Request,
  { params }: { params: Promise<{ path: string[] }> }
) {
  const { path } = await params;
  return proxyPostHogRequest(request, path);
}

export async function OPTIONS(
  request: Request,
  { params }: { params: Promise<{ path: string[] }> }
) {
  const { path } = await params;
  return proxyPostHogRequest(request, path);
}
