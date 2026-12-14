export const NATIVE_SOL_MINT_ADDRESS =
  "So11111111111111111111111111111111111111112";

export const SOL_LAMPORTS_PER_SOL = 1_000_000_000;

/** Minimum lamports required to keep a 0-byte Solana system account rent-exempt. */
export const SOL_RENT_EXEMPT_MINIMUM_LAMPORTS = 890_880;

/**
 * Minimum lamports kept in a wallet so it stays above Solana's rent-exempt floor
 * (890,880) and Loyal Earn's withdrawal fee floor (1,000,000 lamports / 0.001 SOL).
 */
export const SOL_WALLET_MIN_KEEP_LAMPORTS = 1_000_000;

/**
 * SOL reserved on Send MAX: 0.001 SOL wallet floor + 0.00005 SOL fee/truncation
 * headroom so the post-transfer balance always stays rent-exempt and Earn-ready.
 */
export const SOL_SEND_MAX_RESERVE_LAMPORTS = 1_050_000;
export const SOL_SEND_MAX_RESERVE_SOL =
  SOL_SEND_MAX_RESERVE_LAMPORTS / SOL_LAMPORTS_PER_SOL;

/**
 * Fallback SOL reserves on Swap MAX when no simulated Jupiter fee estimate is
 * available yet:
 * - Existing destination ATA: covers temporary WSOL ATA (~2.04M lamports) +
 *   fees while keeping >= 1M lamports after WSOL closes.
 * - New/unknown destination ATA: also covers destination ATA creation (~2.04M).
 */
export const SOL_SWAP_EXISTING_ATA_RESERVE_LAMPORTS = 3_000_000;
export const SOL_SWAP_NEW_ATA_RESERVE_LAMPORTS = 5_000_000;

export function isNativeSolAsset(asset: {
  mint?: string | null;
  symbol?: string | null;
}): boolean {
  if (asset.mint) {
    return asset.mint === NATIVE_SOL_MINT_ADDRESS;
  }
  return asset.symbol?.toUpperCase() === "SOL";
}

export function computeSolSwapMaxReserveSol(args?: {
  estimatedTotalLamports?: number | null;
  destinationAtaExists?: boolean;
}): number {
  const estimated = args?.estimatedTotalLamports;
  if (
    typeof estimated === "number" &&
    Number.isFinite(estimated) &&
    estimated > 0
  ) {
    return (
      (Math.ceil(estimated) + SOL_SEND_MAX_RESERVE_LAMPORTS) /
      SOL_LAMPORTS_PER_SOL
    );
  }
  const fallbackLamports = args?.destinationAtaExists
    ? SOL_SWAP_EXISTING_ATA_RESERVE_LAMPORTS
    : SOL_SWAP_NEW_ATA_RESERVE_LAMPORTS;
  return fallbackLamports / SOL_LAMPORTS_PER_SOL;
}

function toPlainDecimalFromPrecision(value: number): string {
  const raw = value.toPrecision(15);
  const expIndex = raw.search(/[eE]/);
  if (expIndex === -1) {
    return raw;
  }
  const mantissa = raw.slice(0, expIndex);
  const exponent = Number.parseInt(raw.slice(expIndex + 1), 10);
  const [intPart = "0", fracPart = ""] = mantissa.split(".");
  const digits = `${intPart}${fracPart}`;
  const decimalPos = intPart.length + exponent;
  if (decimalPos <= 0) {
    return `0.${"0".repeat(-decimalPos)}${digits}`;
  }
  if (decimalPos >= digits.length) {
    return `${digits}${"0".repeat(decimalPos - digits.length)}`;
  }
  return `${digits.slice(0, decimalPos)}.${digits.slice(decimalPos)}`;
}

const BIGINT_ZERO = BigInt(0);
const BIGINT_ONE = BigInt(1);

function pow10BigInt(decimals: number): bigint {
  return BigInt(`1${"0".repeat(decimals)}`);
}

function formatScaledBigInt(
  scaled: bigint,
  decimals: number,
  trimTrailingZeros: boolean
): string {
  if (decimals <= 0) {
    return scaled.toString();
  }
  const factor = pow10BigInt(decimals);
  const whole = scaled / factor;
  const fraction = (scaled % factor).toString().padStart(decimals, "0");
  if (!trimTrailingZeros) {
    return `${whole.toString()}.${fraction}`;
  }
  const trimmed = fraction.replace(/0+$/, "");
  return trimmed.length > 0 ? `${whole.toString()}.${trimmed}` : whole.toString();
}

function floorToScaledBigInt(value: number, decimals: number): bigint {
  if (!Number.isFinite(value) || value <= 0) {
    return BIGINT_ZERO;
  }
  const safeDecimals = Math.max(0, Math.floor(decimals));
  const plain = toPlainDecimalFromPrecision(value);
  const [intPart = "0", fracPart = ""] = plain.split(".");
  const truncatedFrac =
    safeDecimals > 0
      ? fracPart.slice(0, safeDecimals).padEnd(safeDecimals, "0")
      : "";
  const factor = pow10BigInt(safeDecimals);
  let scaled =
    BigInt(intPart || "0") * factor +
    (truncatedFrac.length > 0 ? BigInt(truncatedFrac) : BIGINT_ZERO);

  while (
    scaled > BIGINT_ZERO &&
    Number(formatScaledBigInt(scaled, safeDecimals, false)) > value
  ) {
    scaled -= BIGINT_ONE;
  }
  return scaled;
}

/**
 * Floors a non-negative number to `decimals` decimal places without IEEE-754
 * multiplication noise (e.g. `2.3` stays `"2.30"`, `19.99` stays `"19.99"`)
 * while guaranteeing `Number(result) <= value`.
 */
export function formatFlooredDecimals(
  value: number,
  decimals: number,
  options?: { trimTrailingZeros?: boolean }
): string {
  const safeDecimals = Math.max(0, Math.floor(decimals));
  const trim = options?.trimTrailingZeros ?? false;
  const scaled = floorToScaledBigInt(value, safeDecimals);
  return formatScaledBigInt(scaled, safeDecimals, trim);
}

export function floorToDecimals(value: number, decimals: number): number {
  return Number(formatFlooredDecimals(value, decimals));
}

export function formatFlooredCents(usd: number): string {
  return formatFlooredDecimals(usd, 2);
}

/**
 * Formats the displayed amount when MAX is selected on a 6-decimal USD-pegged
 * withdrawal balance: matches the 2-decimal rounded balance label when >= $0.005
 * (e.g. `0.9998` -> `"1.00"`), and preserves sub-cent dust precision when
 * `< $0.005` (e.g. `0.001585` -> `"0.001585"`) so dust stays visibly actionable.
 */
export function formatMaxWithdrawLabel(value: number, maxDecimals = 6): string {
  if (!Number.isFinite(value) || value <= 0) {
    return "0";
  }
  const roundedToCents = value.toFixed(2);
  return Number(roundedToCents) > 0
    ? roundedToCents
    : value.toFixed(maxDecimals);
}

export function computeMaxSpendableAmount(args: {
  balance: number;
  decimals: number;
  inUsd?: boolean;
  isNativeSol: boolean;
  solReserveSol?: number;
  usdPrice?: number | null;
}): { inputValue: string; tokenAmount: number } {
  if (!Number.isFinite(args.balance) || args.balance <= 0) {
    return { inputValue: "", tokenAmount: 0 };
  }
  const reserve =
    args.isNativeSol &&
    typeof args.solReserveSol === "number" &&
    Number.isFinite(args.solReserveSol) &&
    args.solReserveSol > 0
      ? args.solReserveSol
      : 0;
  const spendable = Math.max(0, args.balance - reserve);
  if (spendable <= 0) {
    return { inputValue: "", tokenAmount: 0 };
  }

  const safeDecimals = Math.max(0, Math.floor(args.decimals));
  const tokenScaled = floorToScaledBigInt(spendable, safeDecimals);
  if (tokenScaled <= BIGINT_ZERO) {
    return { inputValue: "", tokenAmount: 0 };
  }
  const tokenInput = formatScaledBigInt(tokenScaled, safeDecimals, true);
  const tokenAmount = Number(tokenInput);

  if (!args.inUsd) {
    return { inputValue: tokenInput, tokenAmount };
  }

  const price = args.usdPrice;
  if (typeof price !== "number" || !Number.isFinite(price) || price <= 0) {
    return { inputValue: "", tokenAmount: 0 };
  }

  let usdScaled = floorToScaledBigInt(spendable * price, 2);
  while (
    usdScaled > BIGINT_ZERO &&
    Number(formatScaledBigInt(usdScaled, 2, false)) / price > spendable
  ) {
    usdScaled -= BIGINT_ONE;
  }
  if (usdScaled <= BIGINT_ZERO) {
    return { inputValue: "", tokenAmount: 0 };
  }
  const usdInput = formatScaledBigInt(usdScaled, 2, false);
  return {
    inputValue: usdInput,
    tokenAmount: Number(usdInput) / price,
  };
}
