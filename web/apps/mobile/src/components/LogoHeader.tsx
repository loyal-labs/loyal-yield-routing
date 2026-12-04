import { useRouter } from "expo-router";
import { BookOpen, Settings } from "lucide-react-native";
import type { ReactNode } from "react";
import { StyleSheet } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { withTapHaptic } from "@/lib/haptics";
import { Pressable, View } from "@/tw";

import Wordmark from "../../assets/images/loyal-wordmark.svg";

const ICON_COLOR = "#3C3C43";

function IconButton({
  onPress,
  label,
  children,
}: {
  onPress: () => void;
  label: string;
  children: ReactNode;
}) {
  return (
    <Pressable
      onPress={withTapHaptic(onPress)}
      accessibilityRole="button"
      accessibilityLabel={label}
      hitSlop={6}
      style={styles.iconButton}
    >
      {children}
    </Pressable>
  );
}

type LogoHeaderProps = {
  onSettingsPress?: () => void;
  onLibraryPress?: () => void;
  showLibrary?: boolean;
  showSettings?: boolean;
};

export function LogoHeader({
  onSettingsPress,
  onLibraryPress,
  showLibrary = true,
  showSettings = true,
}: LogoHeaderProps) {
  const { top } = useSafeAreaInsets();
  const router = useRouter();

  const handleSettings = () => {
    if (onSettingsPress) {
      onSettingsPress();
      return;
    }
    router.navigate("/(tabs)/profile");
  };

  const handleLibrary = () => {
    if (onLibraryPress) {
      onLibraryPress();
      return;
    }
    router.navigate("/(tabs)/library");
  };

  return (
    <View style={[styles.container, { paddingTop: top + 12 }]}>
      <Wordmark width={66} height={28} />
      <View style={styles.actions}>
        {showLibrary ? (
          <IconButton onPress={handleLibrary} label="Library">
            <BookOpen size={28} color={ICON_COLOR} strokeWidth={1.8} opacity={0.6} />
          </IconButton>
        ) : null}
        {showSettings ? (
          <IconButton onPress={handleSettings} label="Settings">
            <Settings size={28} color={ICON_COLOR} strokeWidth={1.8} opacity={0.6} />
          </IconButton>
        ) : null}
      </View>
    </View>
  );
}

const styles = StyleSheet.create({
  container: {
    flexDirection: "row",
    alignItems: "center",
    justifyContent: "space-between",
    backgroundColor: "#ffffff",
    paddingLeft: 16,
    paddingRight: 8,
    paddingBottom: 8,
  },
  actions: {
    flexDirection: "row",
    alignItems: "center",
  },
  iconButton: {
    width: 44,
    height: 44,
    alignItems: "center",
    justifyContent: "center",
    borderRadius: 22,
  },
});
