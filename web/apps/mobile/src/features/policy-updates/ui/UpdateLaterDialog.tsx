import { Modal, Pressable, StyleSheet, Text, View } from "react-native";

import { withTapHaptic } from "@/lib/haptics";

const COLOR_NEGATIVE = "#F9363C";
const COLOR_TEXT_SECONDARY = "#8A8A8E";

// Confirmation before the required-update sheet closes (Figma 1502:99036).
// Cancel returns to the sheet; "Update later" closes it until the next launch.
export function UpdateLaterDialog({
  visible,
  onCancel,
  onConfirm,
}: {
  visible: boolean;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  return (
    <Modal
      visible={visible}
      transparent
      animationType="fade"
      statusBarTranslucent
      onRequestClose={onCancel}
    >
      <View style={styles.overlay}>
        <View style={styles.sheet} accessibilityViewIsModal>
          <View style={styles.content}>
            <Text style={styles.title}>Update later?</Text>
            <Text style={styles.description}>
              The extra protection won’t work until you complete the update.
            </Text>
          </View>
          <View style={styles.buttons}>
            <Pressable
              accessibilityRole="button"
              onPress={withTapHaptic(onCancel)}
              style={({ pressed }) => [
                styles.button,
                styles.cancel,
                pressed && styles.pressed,
              ]}
            >
              <Text style={styles.cancelLabel}>Cancel</Text>
            </Pressable>
            <Pressable
              accessibilityRole="button"
              onPress={withTapHaptic(onConfirm)}
              style={({ pressed }) => [
                styles.button,
                styles.confirm,
                pressed && styles.pressed,
              ]}
            >
              <Text style={styles.confirmLabel}>Update later</Text>
            </Pressable>
          </View>
        </View>
      </View>
    </Modal>
  );
}

const styles = StyleSheet.create({
  overlay: {
    flex: 1,
    alignItems: "center",
    justifyContent: "center",
    paddingHorizontal: 32,
    backgroundColor: "rgba(0, 0, 0, 0.2)",
  },
  sheet: {
    width: "100%",
    maxWidth: 360,
    borderRadius: 32,
    backgroundColor: "#FFF",
    overflow: "hidden",
    shadowColor: "#000",
    shadowOffset: { width: 0, height: 15 },
    shadowOpacity: 0.18,
    shadowRadius: 37.5,
    elevation: 12,
  },
  content: {
    gap: 12,
    paddingTop: 32,
    paddingHorizontal: 32,
  },
  title: {
    fontFamily: "Geist_600SemiBold",
    fontSize: 24,
    lineHeight: 28,
    letterSpacing: -0.24,
    color: "#000",
  },
  description: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    letterSpacing: -0.17,
    color: COLOR_TEXT_SECONDARY,
  },
  buttons: {
    flexDirection: "row",
    gap: 12,
    padding: 16,
  },
  button: {
    flex: 1,
    height: 50,
    minWidth: 50,
    paddingHorizontal: 12,
    borderRadius: 78,
    alignItems: "center",
    justifyContent: "center",
  },
  cancel: {
    backgroundColor: "rgba(0, 0, 0, 0.04)",
  },
  confirm: {
    backgroundColor: COLOR_NEGATIVE,
  },
  cancelLabel: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    color: "#000",
  },
  confirmLabel: {
    fontFamily: "Geist_500Medium",
    fontSize: 17,
    lineHeight: 22,
    color: "#FFF",
  },
  pressed: {
    opacity: 0.85,
  },
});
