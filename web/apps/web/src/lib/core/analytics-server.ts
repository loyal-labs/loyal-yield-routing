import "server-only";

import {
  type AnalyticsPrimitive,
  createWorkspaceProfileUpdate,
  withWorkspaceProperties,
} from "@loyal-labs/shared";

import { getServerEnv } from "@/lib/core/config/server";

export type ServerAnalyticsProperties = Record<string, AnalyticsPrimitive>;

const WEBSITE_WORKSPACE = "website" as const;
const CAPTURE_TIMEOUT_MS = 5000;

function getCaptureUrl(host: string): string {
  return `${host.replace(/\/+$/, "")}/capture/`;
}

export function trackServerAnalyticsEvent(
  eventName: string,
  properties: ServerAnalyticsProperties
): void {
  const { posthogKey, posthogHost } = getServerEnv();
  if (!posthogKey) {
    return;
  }

  const { distinct_id: rawDistinctId, ...restProperties } = properties;
  const distinctId =
    typeof rawDistinctId === "string" && rawDistinctId.trim().length > 0
      ? rawDistinctId
      : eventName;
  const workspaceProfile = createWorkspaceProfileUpdate(WEBSITE_WORKSPACE);

  const payload = {
    api_key: posthogKey,
    event: eventName,
    distinct_id: distinctId,
    properties: {
      ...withWorkspaceProperties(WEBSITE_WORKSPACE, restProperties),
      $set: workspaceProfile.set,
      $set_once: workspaceProfile.setOnce,
    },
  };

  void fetch(getCaptureUrl(posthogHost), {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
    },
    body: JSON.stringify(payload),
    signal: AbortSignal.timeout(CAPTURE_TIMEOUT_MS),
  })
    .then((response) => {
      if (!response.ok) {
        console.error(
          `Failed to track PostHog event: ${eventName} (HTTP ${response.status})`
        );
      }
    })
    .catch((error) => {
      console.error(`Failed to track PostHog event: ${eventName}`, error);
    });
}
