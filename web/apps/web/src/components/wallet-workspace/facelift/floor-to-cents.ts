import { formatFlooredCents } from "@loyal-labs/shared";

export function floorToCents(usd: number): string {
  return formatFlooredCents(usd);
}
