"use server";

import { createHash, randomInt } from "node:crypto";

import { eq, sql } from "drizzle-orm";
import { revalidatePath } from "next/cache";

import { getDatabase } from "@/lib/core/database";
import { requireAdminSession } from "@/lib/require-admin-session";
import {
  agentBetaAccess,
  agentBetaInvites,
  agentBetaWaitlist,
  appUsers,
} from "@loyal-labs/db-core/schema";

const CODE_ALPHABET = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789";
const CODE_LENGTH = 6;

type CreateInvitesResult = {
  codes?: string[];
  error?: string;
  success?: boolean;
};

type ActionResult = {
  error?: string;
  success?: boolean;
  emailSent?: boolean;
  emailWarning?: string;
};

function generateCode(): { code: string; hash: string; prefix: string } {
  let code = "";
  for (let i = 0; i < CODE_LENGTH; i++) {
    code += CODE_ALPHABET[randomInt(0, CODE_ALPHABET.length)];
  }
  const hash = createHash("sha256").update(code).digest("hex");
  return { code, hash, prefix: `${code.slice(0, 2)}****` };
}

function parseBoundedInt(
  raw: string | null,
  fallback: number,
  min: number,
  max: number
): number | null {
  const trimmed = (raw ?? "").trim();
  if (!trimmed) return fallback;
  const parsed = Number.parseInt(trimmed, 10);
  if (!Number.isFinite(parsed) || parsed < min || parsed > max) return null;
  return parsed;
}

export async function createInvites(
  formData: FormData
): Promise<CreateInvitesResult> {
  await requireAdminSession();

  const count = parseBoundedInt(formData.get("count") as string | null, 1, 1, 50);
  if (count === null) return { error: "Count must be between 1 and 50" };

  const maxUses = parseBoundedInt(
    formData.get("maxUses") as string | null,
    1,
    1,
    1000
  );
  if (maxUses === null) return { error: "Max uses must be between 1 and 1000" };

  const rawDays = ((formData.get("expiresInDays") as string | null) ?? "").trim();
  let expiresAt: Date | null = null;
  if (rawDays) {
    const days = parseBoundedInt(rawDays, 0, 1, 365);
    if (days === null) return { error: "Expiry days must be between 1 and 365" };
    expiresAt = new Date(Date.now() + days * 24 * 60 * 60 * 1000);
  }

  const rawLabel = ((formData.get("label") as string | null) ?? "").trim();
  const label = rawLabel.length > 0 ? rawLabel : null;
  const createdBy = (process.env.ADMIN_USER ?? "admin").trim() || "admin";

  const db = getDatabase();
  const generated = Array.from({ length: count }, () => generateCode());

  try {
    await db.insert(agentBetaInvites).values(
      generated.map((item) => ({
        codeHashSha256: item.hash,
        codePrefix: item.prefix,
        label,
        maxUses,
        expiresAt,
        createdBy,
      }))
    );
  } catch {
    return { error: "Failed to create invite codes" };
  }

  revalidatePath("/agent-beta");
  return { codes: generated.map((item) => item.code), success: true };
}

export async function disableInvite(id: string): Promise<ActionResult> {
  await requireAdminSession();
  const db = getDatabase();
  try {
    await db
      .update(agentBetaInvites)
      .set({ disabledAt: sql`COALESCE(${agentBetaInvites.disabledAt}, now())` })
      .where(eq(agentBetaInvites.id, id));
  } catch {
    return { error: "Failed to disable invite" };
  }
  revalidatePath("/agent-beta");
  return { success: true };
}

export async function allowlistWallet(
  formData: FormData
): Promise<ActionResult> {
  await requireAdminSession();

  const target = ((formData.get("target") as string | null) ?? "").trim();
  if (!target) {
    return { error: "Enter a Solana wallet address or registered user email" };
  }
  const rawNote = ((formData.get("note") as string | null) ?? "").trim();
  const note = rawNote.length > 0 ? rawNote : null;

  const db = getDatabase();
  try {
    let walletAddress = target;
    let userId: string | null = null;
    let settingsPda = "";

    if (target.includes("@")) {
      const [user] = await db
        .select({
          id: appUsers.id,
          subjectAddress: appUsers.subjectAddress,
          smartAccountAddress: appUsers.smartAccountAddress,
        })
        .from(appUsers)
        .where(sql`lower(${appUsers.email}) = lower(${target})`)
        .limit(1);
      if (!user) return { error: "No Loyal user found with that email" };
      userId = user.id;
      walletAddress = user.subjectAddress;
      settingsPda = user.smartAccountAddress ?? "";
    }

    await db
      .insert(agentBetaAccess)
      .values({
        userId,
        walletAddress,
        settingsPda,
        note,
      })
      .onConflictDoUpdate({
        target: agentBetaAccess.walletAddress,
        set: {
          revokedAt: null,
          note: note ?? undefined,
        },
      });
  } catch {
    return { error: "Failed to allowlist account" };
  }

  revalidatePath("/agent-beta");
  return { success: true };
}

export async function revokeAccess(id: string): Promise<ActionResult> {
  await requireAdminSession();
  const db = getDatabase();
  try {
    await db
      .update(agentBetaAccess)
      .set({ revokedAt: sql`COALESCE(${agentBetaAccess.revokedAt}, now())` })
      .where(eq(agentBetaAccess.id, id));
  } catch {
    return { error: "Failed to revoke beta access" };
  }
  revalidatePath("/agent-beta");
  return { success: true };
}

export async function restoreAccess(id: string): Promise<ActionResult> {
  await requireAdminSession();
  const db = getDatabase();
  try {
    await db
      .update(agentBetaAccess)
      .set({ revokedAt: null })
      .where(eq(agentBetaAccess.id, id));
  } catch {
    return { error: "Failed to restore beta access" };
  }
  revalidatePath("/agent-beta");
  return { success: true };
}

export async function approveWaitlist(id: string): Promise<ActionResult> {
  await requireAdminSession();
  const db = getDatabase();
  try {
    const [entry] = await db
      .select({
        userId: agentBetaWaitlist.userId,
        walletAddress: agentBetaWaitlist.walletAddress,
        email: agentBetaWaitlist.email,
      })
      .from(agentBetaWaitlist)
      .where(eq(agentBetaWaitlist.id, id))
      .limit(1);
    if (!entry) return { error: "Waitlist entry not found" };

    let userId = entry.userId;
    let settingsPda = "";
    const [user] = await db
      .select({
        id: appUsers.id,
        smartAccountAddress: appUsers.smartAccountAddress,
      })
      .from(appUsers)
      .where(eq(appUsers.subjectAddress, entry.walletAddress))
      .limit(1);
    if (user) {
      userId = userId ?? user.id;
      settingsPda = user.smartAccountAddress ?? "";
    }

    const trimmedEmail = entry.email?.trim() ?? "";
    const note = trimmedEmail ? `Waitlist · ${trimmedEmail}` : "Waitlist";

    await db
      .insert(agentBetaAccess)
      .values({
        userId,
        walletAddress: entry.walletAddress,
        settingsPda,
        note,
      })
      .onConflictDoUpdate({
        target: agentBetaAccess.walletAddress,
        set: {
          revokedAt: null,
          note: sql`COALESCE(${agentBetaAccess.note}, ${note})`,
        },
      });
  } catch {
    return { error: "Failed to approve waitlist entry" };
  }
  revalidatePath("/agent-beta");
  return { success: true };
}

export async function dismissWaitlist(id: string): Promise<ActionResult> {
  await requireAdminSession();
  const db = getDatabase();
  try {
    await db.delete(agentBetaWaitlist).where(eq(agentBetaWaitlist.id, id));
  } catch {
    return { error: "Failed to dismiss waitlist entry" };
  }
  revalidatePath("/agent-beta");
  return { success: true };
}
