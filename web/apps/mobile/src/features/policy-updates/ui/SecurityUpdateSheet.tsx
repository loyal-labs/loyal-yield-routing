import {
  BottomSheetBackdrop,
  BottomSheetModal,
  BottomSheetView,
} from "@gorhom/bottom-sheet";
import { useCallback, useEffect, useRef, useState } from "react";
import {
  ActivityIndicator,
  Pressable,
  StyleSheet,
  Switch,
  Text,
  View,
} from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { formatUsdAmount } from "@/components/sheets/sheetFacts";
import { withTapHaptic } from "@/lib/haptics";

import ShieldIcon from "../../../../assets/images/security/shield.svg";
import WarningIcon from "../../../../assets/images/security/warning-triangle-24.svg";
import { usePolicyUpdates } from "../model/PolicyUpdatesProvider";
import { UpdateLaterDialog } from "./UpdateLaterDialog";

const COLOR_NEGATIVE = "#F9363C";
const COLOR_NEGATIVE_TINT = "rgba(249, 54, 60, 0.14)";
const COLOR_TEXT_SECONDARY = "#8A8A8E";

// "Required security update" (Figma 1502:98689). Opens by itself once per
// launch while an update is pending, and from the home card. It never closes
// silently: swipe-down is off and the backdrop and "Not now" both ask
// "Update later?" first, because the protection only works once signed.
export function SecurityUpdateSheet() {
  const { sheetOpen, status, apply, closeSheet, idleReturn, setReturnIdle } =
    usePolicyUpdates();
  const sheetRef = useRef<BottomSheetModal>(null);
  const insets = useSafeAreaInsets();
  const [confirmLater, setConfirmLater] = useState(false);
  const applying = status.kind === "applying";

  useEffect(() => {
    if (sheetOpen) {
      sheetRef.current?.present();
    } else {
      setConfirmLater(false);
      sheetRef.current?.dismiss();
    }
  }, [sheetOpen]);

  const askLater = useCallback(() => {
    if (!applying) setConfirmLater(true);
  }, [applying]);

  const renderBackdrop = useCallback(
    (props: React.ComponentProps<typeof BottomSheetBackdrop>) => (
      <BottomSheetBackdrop
        {...props}
        disappearsOnIndex={-1}
        appearsOnIndex={0}
        opacity={0.2}
        pressBehavior="none"
        onPress={askLater}
      />
    ),
    [askLater],
  );

  return (
    <>
      <BottomSheetModal
        ref={sheetRef}
        enablePanDownToClose={false}
        enableContentPanningGesture={false}
        backdropComponent={renderBackdrop}
        onDismiss={closeSheet}
        handleComponent={null}
        backgroundStyle={styles.sheetBackground}
      >
        <BottomSheetView>
          <View style={styles.content}>
            <View style={styles.illustration}>
              <ShieldIcon width={128} height={128} />
            </View>
            <View style={styles.textLayout}>
              <Text style={styles.title}>Required security update</Text>
              <Text style={styles.description}>
                We’ve added extra safeguards to Loyal’s automation. To apply
                this required update, review and sign the transaction in your
                wallet.
              </Text>
              {idleReturn ? (
                <View style={styles.idleReturn}>
                  <View style={styles.idleReturnText}>
                    <Text style={styles.idleReturnTitle}>
                      Send{" "}
                      {formatUsdAmount(Number(idleReturn.amountRaw) / 1_000_000)}{" "}
                      back to your wallet
                    </Text>
                    <Text style={styles.idleReturnHint}>
                      This USDC is idle in your Earn vault. If this is off, it
                      stays there.
                    </Text>
                  </View>
                  <Switch
                    accessibilityLabel="Send idle USDC back to your wallet"
                    disabled={applying}
                    onValueChange={setReturnIdle}
                    thumbColor="#fff"
                    trackColor={{
                      false: "rgba(120,120,128,0.16)",
                      true: COLOR_NEGATIVE,
                    }}
                    value={idleReturn.selected}
                  />
                </View>
              ) : null}
              {status.kind === "error" ? (
                <Text style={styles.error}>{status.message}</Text>
              ) : null}
            </View>
          </View>

          <View
            style={[styles.buttons, { paddingBottom: 24 + insets.bottom }]}
          >
            <Pressable
              accessibilityRole="button"
              accessibilityState={{ busy: applying, disabled: applying }}
              disabled={applying}
              onPress={withTapHaptic(() => void apply())}
              style={({ pressed }) => [
                styles.button,
                styles.primary,
                pressed && styles.pressed,
              ]}
            >
              {applying ? (
                <ActivityIndicator color="#FFF" />
              ) : (
                <Text style={styles.primaryLabel}>Review and sign</Text>
              )}
            </Pressable>
            <Pressable
              accessibilityRole="button"
              disabled={applying}
              onPress={withTapHaptic(askLater)}
              style={({ pressed }) => [
                styles.button,
                styles.secondary,
                applying && styles.disabled,
                pressed && styles.pressed,
              ]}
            >
              <WarningIcon width={24} height={24} />
              <Text style={styles.secondaryLabel}>Not now</Text>
            </Pressable>
          </View>
        </BottomSheetView>
      </BottomSheetModal>

      <UpdateLaterDialog
        visible={confirmLater}
        onCancel={() => setConfirmLater(false)}
        onConfirm={() => {
          setConfirmLater(false);
          closeSheet();
        }}
      />
    </>
  );
}

const styles = StyleSheet.create({
  sheetBackground: {
    backgroundColor: "#FFF",
    borderTopLeftRadius: 38,
    borderTopRightRadius: 38,
  },
  content: {
    padding: 16,
  },
  illustration: {
    alignItems: "center",
    justifyContent: "center",
    paddingVertical: 32,
  },
  textLayout: {
    gap: 12,
    paddingTop: 16,
    paddingHorizontal: 16,
  },
  title: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 36,
    lineHeight: 40,
    color: "#000",
  },
  description: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    letterSpacing: -0.17,
    color: COLOR_TEXT_SECONDARY,
  },
  idleReturn: {
    flexDirection: "row",
    alignItems: "center",
    gap: 12,
    padding: 16,
    borderRadius: 20,
    backgroundColor: "#F5F5F5",
  },
  idleReturnText: {
    flex: 1,
    gap: 2,
  },
  idleReturnTitle: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    color: "#000",
  },
  idleReturnHint: {
    fontFamily: "Geist_500Medium",
    fontSize: 13,
    lineHeight: 18,
    color: COLOR_TEXT_SECONDARY,
  },
  error: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 20,
    color: COLOR_NEGATIVE,
  },
  buttons: {
    gap: 12,
    paddingTop: 16,
    paddingHorizontal: 24,
  },
  button: {
    height: 50,
    minWidth: 50,
    paddingHorizontal: 12,
    borderRadius: 78,
    flexDirection: "row",
    gap: 6,
    alignItems: "center",
    justifyContent: "center",
  },
  primary: {
    backgroundColor: "#000",
  },
  secondary: {
    backgroundColor: COLOR_NEGATIVE_TINT,
  },
  primaryLabel: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    color: "#FFF",
  },
  secondaryLabel: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    color: COLOR_NEGATIVE,
  },
  disabled: {
    opacity: 0.5,
  },
  pressed: {
    opacity: 0.85,
  },
});
