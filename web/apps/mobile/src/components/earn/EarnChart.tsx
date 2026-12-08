import * as Haptics from "expo-haptics";
import { ArrowLeft, ArrowRight } from "lucide-react-native";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  type GestureResponderEvent,
  StyleSheet,
  Text,
  View,
} from "react-native";
import Animated, {
  cancelAnimation,
  Easing,
  Extrapolation,
  interpolate,
  runOnJS,
  type SharedValue,
  useAnimatedReaction,
  useAnimatedStyle,
  useFrameCallback,
  useSharedValue,
  withDelay,
  withSequence,
  withTiming,
} from "react-native-reanimated";

import { Skeleton } from "@/components/Skeleton";
import { useEarnEarnings } from "@/hooks/wallet/useEarnEarnings";
import type { EarnEarningsFreshness } from "@/lib/solana/earn/earn-api";
import { getShowTips } from "@/lib/settings";

import {
  buildDailyEarnedValues,
  resolveLiveAnchorMs,
  wholeDigitFactors,
} from "./earnChartModel";

const COLOR_WHITE = "#FFFFFF";
const COLOR_RED = "#F9363C";
const COLOR_GREEN = "#32B67C"; // the "+$X past month" gain subtitle
const COLOR_DIM_WHITE_40 = "rgba(255, 255, 255, 0.4)";
const COLOR_DIM_WHITE_60 = "rgba(255, 255, 255, 0.6)";

const OPACITY_DEFAULT = 0.32;
const OPACITY_EARNED = 0.85;
const OPACITY_BEYOND = 0.2; // every non-selected bar while scrubbing (white)

const BAR_RADIUS = 6;
const BAR_GAP = 3;
// Flat zero baseline for ~zero bars so a just-funded position still reads as a
// dashed baseline (Figma 74-19824 "new") rather than nothing.
const MIN_BAR_RATIO = 4 / 336;
const AXIS_HEADROOM = 1.12;
const SECONDS_PER_YEAR = 365 * 24 * 60 * 60;

const SHORT_MONTHS = [
  "Jan",
  "Feb",
  "Mar",
  "Apr",
  "May",
  "Jun",
  "Jul",
  "Aug",
  "Sep",
  "Oct",
  "Nov",
  "Dec",
];

const HINT_FADE_MS = 300;
const HINT_VISIBLE_MS = 2000;
const HINT_NUDGE = 12;

const ENTER_EASING = Easing.bezier(0.22, 1, 0.36, 1);
const BARS_GROW_DURATION = 720;
const STAGGER_SPREAD = 0.55;
const GROW_WINDOW = 0.45;
const APPEAR_DURATION = 360;
const APPEAR_RISE = 8;

const DIGIT_HEIGHT = 48; // matches the value line's lineHeight
const DIGIT_STRIP = [
  0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9,
];
const DISPLAY_DECIMALS = 5;
const WHOLE_FACTOR = 10 ** DISPLAY_DECIMALS;
const SMALLEST_PLACE = 1 / WHOLE_FACTOR;
const DECIMAL_FACTORS = Array.from(
  { length: DISPLAY_DECIMALS },
  (_, place) => WHOLE_FACTOR / 10 ** (place + 1),
);
const TICK_MS = 240;
const TICK_EASING = Easing.out(Easing.cubic);

// The "past month" gain. Shown to full precision (up to 6 dp, the Earn balance
// decimals) so sub-cent monthly earnings read as e.g. "+$0.013521" instead of
// collapsing to "+$0.01" — matching the web. minimumFractionDigits 2 keeps
// normal amounts at cents (e.g. "+$1.50").
function formatGain(value: number): string {
  return `$${value.toLocaleString("en-US", {
    minimumFractionDigits: 2,
    maximumFractionDigits: 6,
  })}`;
}

function splitDollars(value: number, decimals = 2) {
  const [whole, cents] = Math.abs(value).toFixed(decimals).split(".");
  return {
    whole: `${value < 0 ? "−" : ""}$${Number(whole).toLocaleString("en-US")}`,
    cents: `.${cents}`,
  };
}

function formatShortDate(iso: string, utc = false): string {
  const date = new Date(iso);
  return `${SHORT_MONTHS[utc ? date.getUTCMonth() : date.getMonth()]} ${utc ? date.getUTCDate() : date.getDate()}`;
}

function niceAxisMax(maxValue: number): number {
  if (!Number.isFinite(maxValue) || maxValue <= 0) {
    return 0;
  }
  const padded = maxValue * AXIS_HEADROOM;
  const magnitude = 10 ** Math.floor(Math.log10(padded));
  const quantum = magnitude / 10;
  return Math.ceil(padded / quantum) * quantum;
}

function formatAxisLabel(value: number): string {
  if (!Number.isFinite(value) || value <= 0) {
    return "$0.00";
  }
  if (value >= 0.01) {
    const decimals = Number.isInteger(value) ? 0 : 2;
    return `$${value.toLocaleString("en-US", {
      minimumFractionDigits: decimals,
      maximumFractionDigits: decimals,
    })}`;
  }
  return `$${value.toFixed(5).replace(/0+$/, "").replace(/\.$/, "")}`;
}

function ChartBar({
  index,
  barCount,
  height,
  color,
  opacity,
  dashed,
  progress,
}: {
  index: number;
  barCount: number;
  height: number;
  color: string;
  opacity: number;
  dashed: boolean;
  progress: SharedValue<number>;
}) {
  const animatedStyle = useAnimatedStyle(() => {
    const start = barCount > 1 ? (index / (barCount - 1)) * STAGGER_SPREAD : 0;
    const grow = interpolate(
      progress.value,
      [start, start + GROW_WINDOW],
      [0, 1],
      Extrapolation.CLAMP
    );
    return { transform: [{ scaleY: grow }] };
  });

  return (
    <Animated.View
      pointerEvents="none"
      style={[
        styles.bar,
        {
          height,
          opacity,
          ...(dashed
            ? {
                borderWidth: 1,
                borderStyle: "dashed",
                borderColor: color,
                backgroundColor: "transparent",
              }
            : { backgroundColor: color }),
        },
        animatedStyle,
      ]}
    />
  );
}

function RollingDigit({
  value,
  factor,
  color,
}: {
  value: SharedValue<number>;
  factor: number;
  color: string;
}) {
  const translateY = useSharedValue(0);
  const cell = useSharedValue(0);

  useAnimatedReaction(
    () => Math.floor(value.value / SMALLEST_PLACE / factor),
    (count, prev) => {
      const digit = ((count % 10) + 10) % 10;
      if (prev === null) {
        cell.value = digit;
        translateY.value = -digit * DIGIT_HEIGHT;
        return;
      }
      if (count === prev) {
        return;
      }
      const prevDigit = ((prev % 10) + 10) % 10;
      const steps = (((digit - prevDigit) % 10) + 10) % 10 || 10;
      const target = cell.value + steps;
      cell.value = target;
      translateY.value = withTiming(
        -target * DIGIT_HEIGHT,
        { duration: TICK_MS, easing: TICK_EASING },
        (finished) => {
          if (finished) {
            const normalized = ((target % 10) + 10) % 10;
            cell.value = normalized;
            translateY.value = -normalized * DIGIT_HEIGHT;
          }
        }
      );
    }
  );

  const animatedStyle = useAnimatedStyle(() => ({
    transform: [{ translateY: translateY.value }],
  }));

  return (
    <View style={styles.digitWindow}>
      <Animated.View style={animatedStyle}>
        {DIGIT_STRIP.map((n, i) => (
          <Text key={`${n}-${i}`} style={[styles.odometerChar, { color }]}>
            {n}
          </Text>
        ))}
      </Animated.View>
    </View>
  );
}

function countWholeDigits(dollars: number): number {
  "worklet";
  let n = Math.floor(Math.max(0, dollars));
  let digits = 1;
  while (n >= 10) {
    n = Math.floor(n / 10);
    digits += 1;
  }
  return digits;
}

function RollingOdometer({
  value,
  wholeFactors,
}: {
  value: SharedValue<number>;
  wholeFactors: number[];
}) {
  return (
    <View style={styles.odometer}>
      <Text style={[styles.odometerChar, styles.odometerWhole]}>$</Text>
      {wholeFactors.map((factor) => (
        <RollingDigit key={factor} value={value} factor={factor} color="#FFF" />
      ))}
      <Text style={[styles.odometerChar, styles.odometerCents]}>.</Text>
      {DECIMAL_FACTORS.map((factor) => (
        <RollingDigit
          key={factor}
          value={value}
          factor={factor}
          color={COLOR_DIM_WHITE_40}
        />
      ))}
    </View>
  );
}

function EarningsValue({
  live,
  baseValue,
  ratePerSecond,
  anchorMs,
  staticValue,
}: {
  live: boolean;
  baseValue: number;
  ratePerSecond: number;
  anchorMs: number | null;
  staticValue: number;
}) {
  const value = useSharedValue(0);
  const lastTs = useSharedValue(0);
  const [wholeDigits, setWholeDigits] = useState(() =>
    countWholeDigits(baseValue)
  );

  const frame = useFrameCallback((info) => {
    if (lastTs.value !== 0) {
      value.value += ((info.timestamp - lastTs.value) / 1000) * ratePerSecond;
    }
    lastTs.value = info.timestamp;
  }, false);

  useAnimatedReaction(
    () => countWholeDigits(value.value),
    (next, prev) => {
      if (prev !== null && next !== prev) {
        runOnJS(setWholeDigits)(next);
      }
    }
  );

  useEffect(() => {
    if (live) {
      const elapsedSec = anchorMs
        ? Math.max(0, (Date.now() - anchorMs) / 1000)
        : 0;
      const start = baseValue + ratePerSecond * elapsedSec;
      value.value = start;
      setWholeDigits(countWholeDigits(start));
      lastTs.value = 0;
      frame.setActive(true);
    } else {
      frame.setActive(false);
      lastTs.value = 0;
    }
    return () => frame.setActive(false);
  }, [live, baseValue, ratePerSecond, anchorMs, frame, value, lastTs]);

  const wholeFactors = useMemo(
    () => wholeDigitFactors(wholeDigits, WHOLE_FACTOR),
    [wholeDigits]
  );

  if (live) {
    return <RollingOdometer value={value} wholeFactors={wholeFactors} />;
  }

  const { whole, cents } = splitDollars(staticValue, 5);
  return (
    <Text style={styles.valueLine} numberOfLines={1}>
      <Text style={styles.valueWhole}>{whole}</Text>
      <Text style={styles.valueCents}>{cents}</Text>
    </Text>
  );
}

const SKELETON_TINT = "rgba(255, 255, 255, 0.12)";
const SKELETON_BAR_COUNT = 30;
const SKELETON_BAR_RATIOS = Array.from({ length: SKELETON_BAR_COUNT }, (_, i) =>
  Math.max(
    0.18,
    Math.min(1, 0.55 + 0.4 * Math.sin(i * 0.7) * Math.cos(i * 0.27))
  )
);

function ChartSkeleton() {
  return (
    <View style={styles.root}>
      <Skeleton style={styles.skeletonValue} />
      <View style={styles.subtitleRow}>
        <Skeleton style={styles.skeletonSubtitle} />
        <Skeleton style={styles.skeletonAxis} />
      </View>
      <Skeleton style={[styles.barsRow, { gap: BAR_GAP }]}>
        {SKELETON_BAR_RATIOS.map((ratio, i) => (
          <View
            key={i}
            style={[
              styles.skeletonBar,
              { height: `${Math.round(ratio * 100)}%` },
            ]}
          />
        ))}
      </Skeleton>
      <View style={styles.dateAxis}>
        <Skeleton style={[styles.skeletonDate, styles.dateStart]} />
        <Skeleton style={[styles.skeletonDate, styles.dateEnd]} />
      </View>
    </View>
  );
}

function ChartUnavailable() {
  return (
    <View style={[styles.root, styles.unavailableRoot]}>
      <Text style={styles.unavailableTitle}>Earnings history is updating</Text>
      <Text style={styles.unavailableBody}>
        Your balance isn&apos;t affected — we just can&apos;t chart the daily
        breakdown right now. Check back shortly.
      </Text>
    </View>
  );
}

export function EarnChart({ walletAddress }: { walletAddress: string | null }) {
  const { earnings, fetchedAtMs, freshness, generatedAt, status } =
    useEarnEarnings(walletAddress);
  return (
    <EarnChartContent
      earnings={earnings}
      fetchedAtMs={fetchedAtMs}
      freshness={freshness}
      generatedAt={generatedAt}
      status={status}
    />
  );
}

export function EarnChartContent({
  earnings,
  fetchedAtMs,
  freshness = "fresh",
  generatedAt = null,
  status,
  settled = false,
}: Omit<ReturnType<typeof useEarnEarnings>, "freshness" | "generatedAt"> & {
  freshness?: EarnEarningsFreshness | null;
  generatedAt?: string | null;
  settled?: boolean;
}) {
  const bars = useMemo(() => earnings?.bars ?? [], [earnings]);
  const barCount = bars.length;
  const lastIndex = Math.max(0, barCount - 1);
  const hasData = barCount > 0;
  const showSkeleton = !hasData && status === "loading";

  const principalUsd = earnings?.principalUsd ?? 0;
  const apyBps = earnings?.currentApyBps ?? 0;
  const ratePerSecond = (apyBps / 10_000) * (principalUsd / SECONDS_PER_YEAR);
  const todayEarned = earnings?.todayEarnedUsd ?? 0;
  const rangeEarned = earnings?.rangeEarnedUsd ?? 0;
  const liveAnchorMs = resolveLiveAnchorMs(generatedAt, fetchedAtMs);

  const { daily, axisMax } = useMemo(() => {
    const values = settled
      ? bars.map((bar) => bar.earnedUsd)
      : buildDailyEarnedValues(bars, todayEarned);
    let max = 0;
    for (let i = 0; i < bars.length; i += 1) {
      if (!bars[i].isCurrent) {
        max = Math.max(max, Math.abs(values[i]));
      }
    }
    if (max <= 0) {
      for (const value of values) {
        max = Math.max(max, Math.abs(value));
      }
    }
    return { daily: values, axisMax: niceAxisMax(max) };
  }, [bars, todayEarned, settled]);

  const [activeIdx, setActiveIdx] = useState(lastIndex);
  const [scrubbing, setScrubbing] = useState(false);
  const lastIdxRef = useRef(lastIndex);
  const [chartWidth, setChartWidth] = useState(0);
  const [barsAreaHeight, setBarsAreaHeight] = useState(0);

  useEffect(() => {
    if (!scrubbing) {
      setActiveIdx(lastIndex);
      lastIdxRef.current = lastIndex;
    }
  }, [lastIndex, scrubbing]);

  const progress = useSharedValue(0);
  const appear = useSharedValue(0);

  const [hintActive] = useState(getShowTips);
  const hintOpacity = useSharedValue(0);
  const hintNudge = useSharedValue(0);
  const hintDismissedRef = useRef(false);

  useEffect(() => {
    appear.value = withTiming(1, {
      duration: APPEAR_DURATION,
      easing: ENTER_EASING,
    });
    return () => cancelAnimation(appear);
  }, [appear]);

  const barsReady = barsAreaHeight > 0 && hasData;
  useEffect(() => {
    if (!barsReady) {
      return;
    }
    progress.value = withTiming(1, {
      duration: BARS_GROW_DURATION,
      easing: ENTER_EASING,
    });
    return () => cancelAnimation(progress);
  }, [barsReady, progress]);

  const dismissHint = useCallback(() => {
    if (hintDismissedRef.current) {
      return;
    }
    hintDismissedRef.current = true;
    cancelAnimation(hintNudge);
    hintOpacity.value = withTiming(0, { duration: HINT_FADE_MS });
  }, [hintOpacity, hintNudge]);

  useEffect(() => {
    if (!hintActive || !barsReady) {
      return;
    }
    hintOpacity.value = withTiming(1, {
      duration: HINT_FADE_MS,
      easing: ENTER_EASING,
    });
    hintNudge.value = withDelay(
      HINT_FADE_MS,
      withSequence(
        withTiming(-HINT_NUDGE, { duration: 260, easing: ENTER_EASING }),
        withTiming(HINT_NUDGE, { duration: 460, easing: ENTER_EASING }),
        withTiming(0, { duration: 260, easing: ENTER_EASING })
      )
    );
    const timer = setTimeout(dismissHint, HINT_VISIBLE_MS);
    return () => {
      clearTimeout(timer);
      cancelAnimation(hintOpacity);
      cancelAnimation(hintNudge);
    };
  }, [hintActive, barsReady, hintOpacity, hintNudge, dismissHint]);

  const hintAnimatedStyle = useAnimatedStyle(() => ({
    opacity: hintOpacity.value,
    transform: [{ translateX: hintNudge.value }],
  }));

  const rootAnimatedStyle = useAnimatedStyle(() => ({
    opacity: appear.value,
    transform: [
      { translateY: interpolate(appear.value, [0, 1], [APPEAR_RISE, 0]) },
    ],
  }));

  const handleSetActiveBar = useCallback(
    (event: GestureResponderEvent) => {
      dismissHint();
      if (chartWidth <= 0 || !hasData) {
        return;
      }
      setScrubbing(true);
      const ratio = Math.max(
        0,
        Math.min(1, event.nativeEvent.locationX / chartWidth)
      );
      const nextIdx = Math.min(lastIndex, Math.floor(ratio * barCount));
      if (lastIdxRef.current === nextIdx) {
        return;
      }
      lastIdxRef.current = nextIdx;
      void Haptics.selectionAsync();
      setActiveIdx(nextIdx);
    },
    [chartWidth, hasData, lastIndex, barCount, dismissHint]
  );

  const handleReleaseBar = useCallback(() => {
    setScrubbing(false);
    lastIdxRef.current = lastIndex;
    setActiveIdx(lastIndex);
  }, [lastIndex]);

  const isStale = !settled && freshness === "stale";
  const live = hasData && !scrubbing && activeIdx === lastIndex;
  const selectedBar = bars[activeIdx];
  const cursorCenterX =
    barCount > 0 ? ((activeIdx + 0.5) / barCount) * chartWidth : 0;

  if (showSkeleton) {
    return <ChartSkeleton />;
  }
  if (status === "unavailable" && !hasData) {
    return <ChartUnavailable />;
  }
  if (
    settled &&
    status === "ready" &&
    earnings &&
    Math.abs(earnings.lifetimeEarnedUsd) < SMALLEST_PLACE &&
    bars.every((bar) => Math.abs(bar.earnedUsd) < SMALLEST_PLACE)
  ) {
    return (
      <View style={[styles.root, styles.unavailableRoot]}>
        <Text style={styles.unavailableTitle}>Earnings are not yet visible</Text>
        <Text style={styles.unavailableBody}>
          Earnings will appear here once the vault reports an amount of at least
          $0.00001.
        </Text>
      </View>
    );
  }

  return (
    <Animated.View style={[styles.root, rootAnimatedStyle]}>
      <EarningsValue
        live={!settled && !isStale && live}
        baseValue={daily[lastIndex] ?? 0}
        ratePerSecond={ratePerSecond}
        anchorMs={liveAnchorMs}
        staticValue={
          settled && !scrubbing
            ? earnings?.lifetimeEarnedUsd ?? 0
            : daily[activeIdx] ?? 0
        }
      />

      <View style={styles.subtitleRow}>
        {scrubbing && selectedBar ? (
          <Text style={styles.subtitleDate}>
            {formatShortDate(selectedBar.startAt, settled)}
          </Text>
        ) : isStale ? (
          <Text style={styles.subtitleDate}>Updating earnings…</Text>
        ) : (
          <Text style={styles.subtitleGain}>
            {settled
              ? "Investment performance"
              : `${rangeEarned < 0 ? "−" : "+"}${formatGain(
                  Math.abs(rangeEarned)
                )} past month`}
          </Text>
        )}
        <Text style={styles.axisMax}>{formatAxisLabel(axisMax)}</Text>
      </View>

      <View
        style={[styles.barsRow, { gap: BAR_GAP }]}
        onLayout={(e) => {
          setChartWidth(e.nativeEvent.layout.width);
          setBarsAreaHeight(e.nativeEvent.layout.height);
        }}
        onStartShouldSetResponder={() => true}
        onStartShouldSetResponderCapture={() => true}
        onMoveShouldSetResponder={() => true}
        onMoveShouldSetResponderCapture={() => true}
        onResponderTerminationRequest={() => false}
        onResponderGrant={handleSetActiveBar}
        onResponderMove={handleSetActiveBar}
        onResponderRelease={handleReleaseBar}
        onResponderTerminate={handleReleaseBar}
      >
        {daily.map((value, i) => {
          const ratio =
            axisMax > 0
              ? Math.min(1, Math.max(MIN_BAR_RATIO, Math.abs(value) / axisMax))
              : MIN_BAR_RATIO;
          const earned = scrubbing && i === activeIdx;
          const color = earned || value < 0 ? COLOR_RED : COLOR_WHITE;
          const opacity = scrubbing
            ? earned
              ? OPACITY_EARNED
              : OPACITY_BEYOND
            : OPACITY_DEFAULT;
          return (
            <ChartBar
              key={i}
              index={i}
              barCount={barCount}
              height={ratio * barsAreaHeight}
              color={color}
              opacity={opacity}
              dashed={bars[i]?.isCurrent ?? false}
              progress={progress}
            />
          );
        })}

        {scrubbing && hasData ? (
          <View
            pointerEvents="none"
            style={[styles.cursor, { left: cursorCenterX }]}
          />
        ) : null}

        {hintActive ? (
          <Animated.View
            pointerEvents="none"
            style={[styles.swipeHint, hintAnimatedStyle]}
          >
            <View style={styles.swipeHintPill}>
              <ArrowLeft size={16} color={COLOR_DIM_WHITE_60} strokeWidth={2} />
              <Text style={styles.swipeHintText}>Swipe</Text>
              <ArrowRight
                size={16}
                color={COLOR_DIM_WHITE_60}
                strokeWidth={2}
              />
            </View>
          </Animated.View>
        ) : null}
      </View>

      <View style={styles.dateAxis}>
        <Text style={[styles.dateLabel, styles.dateStart]}>
          {hasData ? formatShortDate(bars[0].startAt, settled) : ""}
        </Text>
        <Text style={[styles.dateLabel, styles.dateEnd]}>
          {hasData ? formatShortDate(bars[lastIndex].startAt, settled) : ""}
        </Text>
      </View>
    </Animated.View>
  );
}

const styles = StyleSheet.create({
  root: {
    flex: 1,
    paddingHorizontal: 16,
    paddingBottom: 16,
  },
  valueLine: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 36,
    lineHeight: 48,
    letterSpacing: -0.4,
  },
  valueWhole: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 36,
    lineHeight: 48,
    color: "#FFF",
  },
  valueCents: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 36,
    lineHeight: 48,
    color: COLOR_DIM_WHITE_40,
  },
  odometer: {
    flexDirection: "row",
    alignItems: "flex-start",
    height: DIGIT_HEIGHT,
  },
  digitWindow: {
    height: DIGIT_HEIGHT,
    overflow: "hidden",
  },
  odometerChar: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 36,
    lineHeight: DIGIT_HEIGHT,
    height: DIGIT_HEIGHT,
    letterSpacing: -0.4,
    textAlign: "center",
    fontVariant: ["tabular-nums"],
    includeFontPadding: false,
  },
  odometerWhole: {
    color: "#FFF",
  },
  odometerCents: {
    color: COLOR_DIM_WHITE_40,
  },
  subtitleRow: {
    flexDirection: "row",
    alignItems: "flex-end",
    justifyContent: "space-between",
    paddingBottom: 8,
  },
  subtitleGain: {
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    lineHeight: 20,
    color: COLOR_GREEN,
  },
  unavailableRoot: {
    alignItems: "center",
    gap: 8,
    justifyContent: "center",
  },
  unavailableTitle: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 17,
    lineHeight: 24,
    color: COLOR_WHITE,
    textAlign: "center",
  },
  unavailableBody: {
    fontFamily: "Geist_400Regular",
    fontSize: 14,
    lineHeight: 20,
    color: COLOR_DIM_WHITE_60,
    textAlign: "center",
    maxWidth: 280,
  },
  subtitleDate: {
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    lineHeight: 20,
    color: COLOR_DIM_WHITE_60,
  },
  axisMax: {
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    lineHeight: 20,
    color: COLOR_DIM_WHITE_40,
  },
  barsRow: {
    flex: 1,
    flexDirection: "row",
    alignItems: "flex-end",
    justifyContent: "center",
    overflow: "hidden",
  },
  bar: {
    flex: 1,
    minWidth: 1,
    borderRadius: BAR_RADIUS,
    overflow: "hidden",
    transformOrigin: "50% 100%",
  },
  cursor: {
    position: "absolute",
    top: 0,
    bottom: 0,
    width: 2,
    marginLeft: -1,
    borderRadius: 1,
    backgroundColor: COLOR_RED,
  },
  swipeHint: {
    position: "absolute",
    top: 0,
    left: 0,
    right: 0,
    bottom: 0,
    flexDirection: "row",
    alignItems: "center",
    justifyContent: "center",
  },
  swipeHintPill: {
    flexDirection: "row",
    alignItems: "center",
    gap: 8,
    paddingHorizontal: 14,
    paddingVertical: 8,
    borderRadius: 9999,
    backgroundColor: "rgba(255, 255, 255, 0.1)",
  },
  swipeHintText: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 20,
    color: COLOR_DIM_WHITE_60,
  },
  dateAxis: {
    position: "relative",
    height: 16,
    marginTop: 8,
  },
  dateLabel: {
    fontFamily: "Geist_400Regular",
    fontSize: 13,
    lineHeight: 16,
    color: COLOR_DIM_WHITE_40,
  },
  dateStart: {
    position: "absolute",
    left: 0,
    top: 0,
  },
  dateEnd: {
    position: "absolute",
    right: 0,
    top: 0,
  },
  skeletonValue: {
    height: 36,
    width: 170,
    marginVertical: 6,
    borderRadius: 10,
    backgroundColor: SKELETON_TINT,
  },
  skeletonSubtitle: {
    height: 14,
    width: 130,
    borderRadius: 7,
    backgroundColor: SKELETON_TINT,
  },
  skeletonAxis: {
    height: 14,
    width: 48,
    borderRadius: 7,
    backgroundColor: SKELETON_TINT,
  },
  skeletonBar: {
    flex: 1,
    minWidth: 1,
    borderRadius: BAR_RADIUS,
    backgroundColor: SKELETON_TINT,
  },
  skeletonDate: {
    height: 12,
    width: 36,
    borderRadius: 6,
    backgroundColor: SKELETON_TINT,
  },
});
