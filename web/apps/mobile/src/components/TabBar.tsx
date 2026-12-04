import type { BottomTabBarProps } from "@react-navigation/bottom-tabs";
import { BlurView } from "expo-blur";
import * as Haptics from "expo-haptics";
import { useCallback, useMemo } from "react";
import { Platform, StyleSheet } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";
import Svg, { Path } from "react-native-svg";

import { useActivity } from "@/features/activity/model/ActivityProvider";
import { useEarnMax } from "@/features/earn-max/EarnMaxProvider";
import { QUESTS_ENABLED } from "@/lib/feature-flags";
import { isWalletUnlocked, useWallet } from "@/lib/wallet/wallet-provider";
import { Pressable, View } from "@/tw";

const EARN_ROUTE_NAME = "index";

export const TAB_ORDER = [
  "referrals",
  "quests",
  EARN_ROUTE_NAME,
  "activity",
  "browser",
] as const;

type TabName = (typeof TAB_ORDER)[number];

const ACTIVE_ICON_COLOR = "#0F0D13";
const INACTIVE_ICON_COLOR = "#AFADB3";

const TAB_LABELS: Record<TabName, string> = {
  referrals: "Referrals",
  quests: "Quests",
  [EARN_ROUTE_NAME]: "Home",
  activity: "Activity",
  browser: "Browser",
};

const TAB_ICON_PATHS: Record<TabName, { d: string; evenOdd?: boolean }> = {
  referrals: {
    d: "M8.74886 3.5C11.3262 3.5 13.4155 5.58934 13.4155 8.16667C13.4155 10.744 11.3262 12.8333 8.74886 12.8333C6.17153 12.8333 4.08219 10.744 4.08219 8.16667C4.08219 5.58934 6.17153 3.5 8.74886 3.5ZM19.2488 3.5C21.8262 3.5 23.9155 5.58934 23.9155 8.16667C23.9155 10.744 21.8262 12.8333 19.2488 12.8333C16.6716 12.8333 14.5822 10.744 14.5822 8.16667C14.5822 5.58934 16.6716 3.5 19.2488 3.5ZM13.2449 24.5H4.25216C2.31181 24.5 0.42168 22.7653 1.03994 20.5491C2.22236 16.3108 5.39931 14 8.74855 14C12.0978 14 15.2747 16.3108 16.4572 20.5491C17.0755 22.7653 15.1853 24.5 13.2449 24.5ZM18.7056 19.9221C18.1365 17.8822 17.1581 16.1567 15.9004 14.8191C16.9451 14.2784 18.087 14 19.2494 14C22.5987 14 25.7756 16.3108 26.9581 20.5491C27.5763 22.7653 25.6862 24.5 23.7458 24.5H17.8847C18.7808 23.2807 19.1899 21.6581 18.7056 19.9221Z",
  },
  quests: {
    d: "M19.832 11.6654C20.6487 10.8487 21.8037 11.6654 22.7487 11.6654C23.5222 11.6654 24.2641 11.3581 24.8111 10.8111C25.3581 10.2641 25.6654 9.52225 25.6654 8.7487C25.6654 7.97515 25.3581 7.23328 24.8111 6.6863C24.2641 6.13932 23.5222 5.83203 22.7487 5.83203C22.594 5.83203 22.4456 5.77057 22.3362 5.66118C22.2268 5.55178 22.1654 5.40341 22.1654 5.2487C22.1654 4.47515 21.8581 3.73328 21.3111 3.1863C20.7641 2.63932 20.0222 2.33203 19.2487 2.33203C18.4752 2.33203 17.7333 2.63932 17.1863 3.1863C16.6393 3.73328 16.332 4.47515 16.332 5.2487C16.332 6.1937 17.1487 7.3487 16.332 8.16537L8.16537 16.332C7.3487 17.1487 6.1937 16.332 5.2487 16.332C4.47515 16.332 3.73328 16.6393 3.1863 17.1863C2.63932 17.7333 2.33203 18.4752 2.33203 19.2487C2.33203 20.0222 2.63932 20.7641 3.1863 21.3111C3.73328 21.8581 4.47515 22.1654 5.2487 22.1654C5.57536 22.1654 5.83203 22.422 5.83203 22.7487C5.83203 23.5222 6.13932 24.2641 6.6863 24.8111C7.23328 25.3581 7.97515 25.6654 8.7487 25.6654C9.52225 25.6654 10.2641 25.3581 10.8111 24.8111C11.3581 24.2641 11.6654 23.5222 11.6654 22.7487C11.6654 21.8037 10.8487 20.6487 11.6654 19.832L19.832 11.6654Z",
  },
  [EARN_ROUTE_NAME]: {
    d: "M13.9996 0.583333C14.8049 0.583445 15.4579 1.23632 15.4579 2.04167V3.01465C17.6083 3.28456 19.7417 4.1355 21.2149 5.6818C21.7703 6.2648 21.7486 7.18727 21.166 7.74284C20.5828 8.29823 19.6593 8.27569 19.1038 7.69271C18.2571 6.80423 16.9227 6.20451 15.4579 5.95866V13.0418C16.8639 13.4092 18.3951 13.8426 19.6199 14.5332C20.3787 14.9611 21.1007 15.5278 21.6308 16.3105C22.1726 17.1108 22.4579 18.0554 22.4579 19.1338C22.4579 21.1002 21.4239 22.586 20.0038 23.5464C18.7202 24.4144 17.095 24.8793 15.4579 25.0264V25.9583C15.4579 26.7637 14.8049 27.4166 13.9996 27.4167C13.1943 27.4165 12.5413 26.7637 12.5413 25.9583V24.9626C11.5904 24.8342 10.6525 24.6023 9.77842 24.2585C8.13031 23.61 6.59419 22.5224 5.7156 20.8929C5.33382 20.1841 5.59944 19.2995 6.30804 18.9173C7.01678 18.5356 7.90143 18.8001 8.28363 19.5086C8.73831 20.3519 9.61937 21.062 10.846 21.5446C11.3749 21.7527 11.9486 21.9064 12.5413 22.0106V15.2829C11.2829 14.9231 9.97817 14.4701 8.89886 13.7869C7.29748 12.773 6.12461 11.2096 6.12461 8.83317C6.12466 7.08012 6.9314 5.68464 8.12982 4.71452C9.29274 3.77336 10.8053 3.23821 12.3362 3.02604C12.404 3.01666 12.4729 3.0103 12.5413 3.00212V2.04167C12.5413 1.23634 13.1943 0.583485 13.9996 0.583333ZM15.4579 22.0983C16.6335 21.96 17.6516 21.6157 18.3701 21.1299C19.158 20.5969 19.5413 19.943 19.5413 19.1338C19.5413 18.5958 19.4073 18.2289 19.2154 17.9455C19.0119 17.6451 18.6849 17.3549 18.1866 17.0739C17.4582 16.6633 16.5364 16.3616 15.4579 16.0633V22.0983ZM12.5413 5.94727C11.4614 6.12372 10.5681 6.49398 9.96527 6.98177C9.36221 7.46992 9.04133 8.06836 9.04128 8.83317C9.04128 10.0378 9.546 10.7441 10.4597 11.3226C11.033 11.6854 11.7356 11.9706 12.5413 12.2318V5.94727Z",
    evenOdd: true,
  },
  activity: {
    d: "M14 25.6667C20.4433 25.6667 25.6667 20.4433 25.6667 14C25.6667 7.55668 20.4433 2.33333 14 2.33333C7.55668 2.33333 2.33333 7.55668 2.33333 14C2.33333 20.4433 7.55668 25.6667 14 25.6667ZM15.1667 9.33333C15.1667 8.689 14.6443 8.16667 14 8.16667C13.3557 8.16667 12.8333 8.689 12.8333 9.33333V14C12.8333 14.3094 12.9563 14.6062 13.175 14.825L16.0917 17.7416C16.5473 18.1972 17.286 18.1972 17.7416 17.7416C18.1972 17.286 18.1972 16.5473 17.7416 16.0917L15.1667 13.5168V9.33333Z",
    evenOdd: true,
  },
  browser: {
    d: "M2.33333 14C2.33333 7.55668 7.55668 2.33333 14 2.33333C20.4433 2.33333 25.6667 7.55668 25.6667 14C25.6667 20.4433 20.4433 25.6667 14 25.6667C7.55668 25.6667 2.33333 20.4433 2.33333 14ZM16.9443 9.62183C17.8152 9.3843 18.6144 10.1834 18.3769 11.0544L17.0709 15.843C16.9078 16.4408 16.4408 16.9078 15.843 17.0709L11.0544 18.3769C10.1834 18.6144 9.3843 17.8152 9.62183 16.9443L10.9278 12.1557C11.0909 11.5579 11.5579 11.0909 12.1557 10.9278L16.9443 9.62183Z",
    evenOdd: true,
  },
};

const TAB_CELL_HEIGHT = 54;
const PILL_PADDING = 4;
export const TAB_BAR_HEIGHT = TAB_CELL_HEIGHT + PILL_PADDING * 2 + 8;

function TabGlyph({ name, focused }: { name: TabName; focused: boolean }) {
  const spec = TAB_ICON_PATHS[name];
  const color = focused ? ACTIVE_ICON_COLOR : INACTIVE_ICON_COLOR;
  return (
    <Svg width={28} height={28} viewBox="0 0 28 28" fill="none">
      <Path
        d={spec.d}
        fill={color}
        fillRule={spec.evenOdd ? "evenodd" : undefined}
        clipRule={spec.evenOdd ? "evenodd" : undefined}
      />
    </Svg>
  );
}

export function TabBar({ state, navigation }: BottomTabBarProps) {
  const wallet = useWallet();
  const { anyUnread: otherUnread } = useActivity();
  const { unread: maxUnread } = useEarnMax();
  const anyUnread = otherUnread || maxUnread;
  const insets = useSafeAreaInsets();

  const visibleRoutes = useMemo(
    () =>
      state.routes
        .map((route, index) => ({ route, index }))
        .filter(
          ({ route }) =>
            (TAB_ORDER as readonly string[]).includes(route.name) &&
            (QUESTS_ENABLED || route.name !== "quests"),
        )
        .sort(
          (left, right) =>
            TAB_ORDER.indexOf(left.route.name as TabName) -
            TAB_ORDER.indexOf(right.route.name as TabName),
        ),
    [state.routes],
  );

  const visibleIndex = useMemo(
    () =>
      visibleRoutes.findIndex(
        ({ index, route }) =>
          index === state.index ||
          (["earn", "earn-max"].includes(state.routes[state.index]?.name) &&
            route.name === EARN_ROUTE_NAME),
      ),
    [visibleRoutes, state.index, state.routes],
  );

  const wrapperStyle = useMemo(
    () => [styles.wrapper, { paddingBottom: Math.max(insets.bottom, 16) }],
    [insets.bottom],
  );

  const handlePress = useCallback(
    (routeName: string, originalIndex: number) => {
      if (!QUESTS_ENABLED && routeName === "quests") return;

      const event = navigation.emit({
        type: "tabPress",
        target: state.routes[originalIndex].key,
        canPreventDefault: true,
      });

      if (!event.defaultPrevented && state.index !== originalIndex) {
        void Haptics.selectionAsync();
        navigation.navigate(routeName);
      }
    },
    [navigation, state],
  );

  if (!isWalletUnlocked(wallet.state)) return null;

  return (
    <View style={wrapperStyle} pointerEvents="box-none">
      <View style={styles.pill}>
        <BlurView intensity={36} tint="light" style={StyleSheet.absoluteFill} />
        <View
          pointerEvents="none"
          style={[StyleSheet.absoluteFill, styles.pillTint]}
        />
        {visibleRoutes.map(({ route, index: originalIndex }, visI) => {
          const isFocused = visI === visibleIndex;
          const name = route.name as TabName;

          return (
            <Pressable
              key={route.key}
              style={({ pressed }) => [
                styles.tab,
                isFocused && styles.tabFocused,
                pressed && styles.tabPressed,
              ]}
              onPress={() => handlePress(route.name, originalIndex)}
              accessibilityRole="tab"
              accessibilityState={isFocused ? { selected: true } : {}}
              accessibilityLabel={TAB_LABELS[name]}
            >
              <View style={styles.iconWrap}>
                <TabGlyph name={name} focused={isFocused} />
                {name === "activity" && anyUnread ? (
                  <View style={styles.unreadDot} />
                ) : null}
              </View>
            </Pressable>
          );
        })}
      </View>
    </View>
  );
}

const styles = StyleSheet.create({
  wrapper: {
    position: "absolute",
    bottom: 0,
    left: 0,
    right: 0,
    paddingHorizontal: 16,
    paddingTop: 8,
  },
  pill: {
    flexDirection: "row",
    alignItems: "center",
    padding: PILL_PADDING,
    borderRadius: 9999,
    overflow: "hidden",
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: "rgba(0, 0, 0, 0.06)",
  },
  pillTint: {
    backgroundColor:
      Platform.OS === "android"
        ? "rgba(242, 242, 242, 0.92)"
        : "rgba(242, 242, 242, 0.75)",
  },
  tab: {
    flex: 1,
    height: TAB_CELL_HEIGHT,
    borderRadius: 9999,
    alignItems: "center",
    justifyContent: "center",
  },
  tabFocused: {
    backgroundColor: "#FFFFFF",
    boxShadow: "0 1px 4px rgba(0, 0, 0, 0.06)",
  },
  tabPressed: {
    opacity: 0.7,
  },
  iconWrap: {
    width: 28,
    height: 28,
    alignItems: "center",
    justifyContent: "center",
  },
  unreadDot: {
    position: "absolute",
    top: -1,
    right: -2,
    width: 6,
    height: 6,
    borderRadius: 3,
    backgroundColor: "#F9363C",
  },
});
