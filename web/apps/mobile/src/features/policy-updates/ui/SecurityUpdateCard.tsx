import { Pressable, StyleSheet, Text, View } from "react-native";

import { withTapHaptic } from "@/lib/haptics";

import WarningIcon from "../../../../assets/images/security/warning-triangle-28.svg";
import { usePolicyUpdates } from "../model/PolicyUpdatesProvider";

const COLOR_NEGATIVE = "#F9363C";
const COLOR_NEGATIVE_SOFT = "rgba(249, 54, 60, 0.08)";
const COLOR_TEXT_SECONDARY = "#8A8A8E";

export function policyUpdateSummary(policyCount: number): string {
  const subject =
    policyCount === 1
      ? "1 onchain policy has"
      : `${policyCount} onchain policies have`;
  return `${subject} been updated. Sign the transactions in your wallet to apply the latest versions`;
}

// Home ($ tab) warning, under the balance (Figma 1502:98972). Stays until the
// update lands; "Review and sign" opens the same sheet the launch prompt uses.
export function SecurityUpdateCard() {
  const { policyCount, openSheet } = usePolicyUpdates();
  if (policyCount === 0) return null;

  return (
    <View style={styles.wrap}>
      <View style={styles.cell}>
        <View style={styles.left}>
          <View style={styles.iconBox}>
            <WarningIcon width={28} height={28} />
          </View>
        </View>
        <View style={styles.body}>
          <View style={styles.middle}>
            <Text style={styles.title}>Required security update</Text>
            <Text style={styles.subtitle}>
              {policyUpdateSummary(policyCount)}
            </Text>
          </View>
          <View style={styles.right}>
            <Pressable
              accessibilityRole="button"
              accessibilityLabel="Review and sign the security update"
              onPress={withTapHaptic(openSheet)}
              style={({ pressed }) => [
                styles.button,
                pressed && styles.pressed,
              ]}
            >
              <Text style={styles.buttonLabel}>Review and sign</Text>
            </Pressable>
          </View>
        </View>
      </View>
    </View>
  );
}

const styles = StyleSheet.create({
  wrap: {
    paddingHorizontal: 16,
    paddingVertical: 8,
  },
  cell: {
    flexDirection: "row",
    alignItems: "flex-start",
    paddingHorizontal: 16,
    borderRadius: 26,
    backgroundColor: COLOR_NEGATIVE_SOFT,
    overflow: "hidden",
  },
  left: {
    paddingRight: 12,
    paddingVertical: 8,
  },
  iconBox: {
    width: 28,
    height: 44,
    alignItems: "center",
    justifyContent: "center",
  },
  body: {
    flex: 1,
    minWidth: 1,
  },
  middle: {
    gap: 2,
    paddingTop: 16,
    paddingBottom: 11,
  },
  title: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    letterSpacing: -0.19,
    color: "#000",
  },
  subtitle: {
    fontFamily: "Geist_400Regular",
    fontSize: 15,
    lineHeight: 20,
    color: COLOR_TEXT_SECONDARY,
  },
  right: {
    paddingTop: 1,
    paddingBottom: 16,
    alignItems: "flex-start",
  },
  button: {
    paddingHorizontal: 16,
    paddingVertical: 8,
    borderRadius: 9999,
    backgroundColor: COLOR_NEGATIVE,
  },
  buttonLabel: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 20,
    color: "#FFF",
  },
  pressed: {
    opacity: 0.85,
  },
});
