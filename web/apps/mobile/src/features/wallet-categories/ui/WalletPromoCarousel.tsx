import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  type LayoutChangeEvent,
  Linking,
  type NativeScrollEvent,
  type NativeSyntheticEvent,
  ScrollView,
  StyleSheet,
  View,
} from "react-native";

import { withTapHaptic } from "@/lib/haptics";
import { Pressable, Text } from "@/tw";

import MascotBlue from "../../../../assets/images/referrals/mascot-blue.svg";
import MascotPurple from "../../../../assets/images/referrals/mascot-purple.svg";
import MascotYellow from "../../../../assets/images/referrals/mascot-yellow.svg";
import BannerAutodepositArt from "../../../../assets/images/wallet/banner-autodeposit-art.svg";
import BannerMascotArt from "../../../../assets/images/wallet/banner-mascot.svg";
import BannerTelegramArt from "../../../../assets/images/wallet/banner-telegram-art.svg";
import BannerXArt from "../../../../assets/images/wallet/banner-x-art.svg";
import { buildPromoSlides, type PromoSlideId } from "../model/promo-slides";

const AUTOPLAY_MS = 5000;
const X_URL = "https://x.com/loyal_hq";
const TELEGRAM_URL = "https://t.me/loyal_tgchat";

function ReferralsCollageArtwork() {
  return (
    <View style={styles.collageWrap} accessibilityElementsHidden>
      <View style={styles.collageBlueWrap}>
        <View style={styles.collageBlueTile}>
          <View style={styles.collageBlueMascot}>
            <MascotBlue width={52.16} height={41.72} />
          </View>
        </View>
      </View>
      <View style={styles.collagePurpleWrap}>
        <View style={styles.collagePurpleTile}>
          <View style={styles.collagePurpleMascot}>
            <MascotPurple width={52.91} height={44.52} />
          </View>
        </View>
      </View>
      <View style={styles.collageYellowWrap}>
        <View style={styles.collageYellowTile}>
          <View style={styles.collageYellowMascot}>
            <MascotYellow width={52.91} height={44.52} />
          </View>
        </View>
      </View>
    </View>
  );
}

function SlideArtwork({ id }: { id: PromoSlideId }) {
  switch (id) {
    case "first-deposit":
      return (
        <View style={styles.squareArtWrap} accessibilityElementsHidden>
          <BannerMascotArt width={96} height={96} />
        </View>
      );
    case "referrals":
      return <ReferralsCollageArtwork />;
    case "autodeposit":
      return (
        <View style={styles.squareArtWrap} accessibilityElementsHidden>
          <BannerAutodepositArt width={96} height={96} />
        </View>
      );
    case "follow-x":
      return (
        <View style={styles.squareArtWrap} accessibilityElementsHidden>
          <BannerXArt width={96} height={96} />
        </View>
      );
    case "join-telegram":
      return (
        <View style={styles.squareArtWrap} accessibilityElementsHidden>
          <BannerTelegramArt width={96} height={96} />
        </View>
      );
  }
}

export function WalletPromoCarousel({
  hasAnyFunds,
  onPressReceive,
  onPressReferrals,
  onPressEarn,
}: {
  hasAnyFunds: boolean;
  onPressReceive: () => void;
  onPressReferrals: () => void;
  onPressEarn: () => void;
}) {
  const slides = useMemo(() => buildPromoSlides(hasAnyFunds), [hasAnyFunds]);
  const scrollerRef = useRef<ScrollView>(null);
  const draggingRef = useRef(false);
  const [cardWidth, setCardWidth] = useState(0);
  const [activeIndex, setActiveIndex] = useState(0);

  useEffect(() => {
    setActiveIndex(0);
    scrollerRef.current?.scrollTo({ x: 0, animated: false });
  }, [hasAnyFunds]);

  useEffect(() => {
    if (cardWidth <= 0 || slides.length <= 1) return;
    const timer = setInterval(() => {
      if (draggingRef.current) return;
      setActiveIndex((current) => {
        const next = (current + 1) % slides.length;
        scrollerRef.current?.scrollTo({ x: next * cardWidth, animated: true });
        return next;
      });
    }, AUTOPLAY_MS);
    return () => clearInterval(timer);
  }, [cardWidth, slides.length]);

  const handleLayout = useCallback((event: LayoutChangeEvent) => {
    const nextWidth = Math.max(0, Math.round(event.nativeEvent.layout.width) - 2);
    if (nextWidth > 0) {
      setCardWidth((current) => (current === nextWidth ? current : nextWidth));
    }
  }, []);

  const syncIndexFromOffset = useCallback(
    (offsetX: number) => {
      if (cardWidth <= 0) return;
      const next = Math.max(
        0,
        Math.min(slides.length - 1, Math.round(offsetX / cardWidth)),
      );
      setActiveIndex(next);
    },
    [cardWidth, slides.length],
  );

  const handleScrollEnd = useCallback(
    (event: NativeSyntheticEvent<NativeScrollEvent>) => {
      draggingRef.current = false;
      syncIndexFromOffset(event.nativeEvent.contentOffset.x);
    },
    [syncIndexFromOffset],
  );

  const handleSlidePress = useCallback(
    (id: PromoSlideId) => {
      switch (id) {
        case "first-deposit":
          onPressReceive();
          break;
        case "referrals":
          onPressReferrals();
          break;
        case "autodeposit":
          onPressEarn();
          break;
        case "follow-x":
          void Linking.openURL(X_URL).catch(() => {});
          break;
        case "join-telegram":
          void Linking.openURL(TELEGRAM_URL).catch(() => {});
          break;
      }
    },
    [onPressEarn, onPressReceive, onPressReferrals],
  );

  return (
    <View style={styles.frame} onLayout={handleLayout}>
      {cardWidth > 0 ? (
        <ScrollView
          ref={scrollerRef}
          horizontal
          pagingEnabled
          nestedScrollEnabled
          showsHorizontalScrollIndicator={false}
          decelerationRate="fast"
          scrollEventThrottle={16}
          onScrollBeginDrag={() => {
            draggingRef.current = true;
          }}
          onScrollEndDrag={(event) => {
            draggingRef.current = false;
            syncIndexFromOffset(event.nativeEvent.contentOffset.x);
          }}
          onMomentumScrollEnd={handleScrollEnd}
        >
          {slides.map((slide) => (
            <Pressable
              key={slide.id}
              accessibilityRole="button"
              accessibilityLabel={slide.accessibilityLabel}
              onPress={withTapHaptic(() => handleSlidePress(slide.id))}
              style={({ pressed }) => [
                styles.slide,
                { width: cardWidth },
                pressed && styles.slidePressed,
              ]}
            >
              <View style={styles.copyCol}>
                <Text style={styles.title} numberOfLines={3}>
                  {slide.title}
                </Text>
              </View>
              <SlideArtwork id={slide.id} />
            </Pressable>
          ))}
        </ScrollView>
      ) : null}

      <View style={styles.pagination} pointerEvents="none">
        {slides.map((slide, index) => (
          <View
            key={slide.id}
            style={[
              styles.dot,
              index === activeIndex ? styles.dotActive : styles.dotInactive,
            ]}
          />
        ))}
      </View>
    </View>
  );
}

const styles = StyleSheet.create({
  frame: {
    height: 96,
    width: "100%",
    borderRadius: 26,
    borderWidth: 1,
    borderColor: "rgba(0, 0, 0, 0.06)",
    backgroundColor: "#FFFFFF",
    overflow: "hidden",
  },
  slide: {
    height: 94,
    flexDirection: "row",
    alignItems: "stretch",
    justifyContent: "space-between",
  },
  slidePressed: {
    opacity: 0.75,
  },
  copyCol: {
    flex: 1,
    minWidth: 0,
    padding: 16,
    justifyContent: "flex-start",
  },
  title: {
    fontFamily: "Geist_500Medium",
    fontSize: 15,
    lineHeight: 18,
    color: "#000000",
    maxWidth: 210,
  },
  squareArtWrap: {
    width: 96,
    height: 94,
    overflow: "hidden",
    alignItems: "flex-end",
    justifyContent: "flex-end",
  },
  collageWrap: {
    width: 144,
    height: 94,
    position: "relative",
    overflow: "hidden",
  },
  collageBlueWrap: {
    position: "absolute",
    left: 73.94,
    top: 35.67,
    width: 58.83,
    height: 58.83,
    alignItems: "center",
    justifyContent: "center",
  },
  collageBlueTile: {
    width: 49.87,
    height: 49.87,
    borderRadius: 12.47,
    backgroundColor: "#51B2F9",
    overflow: "hidden",
    transform: [{ rotate: "11.52deg" }],
  },
  collageBlueMascot: {
    position: "absolute",
    right: -8.51,
    bottom: -3.14,
  },
  collagePurpleWrap: {
    position: "absolute",
    left: 11.6,
    top: 33.33,
    width: 59.61,
    height: 59.61,
    alignItems: "center",
    justifyContent: "center",
  },
  collagePurpleTile: {
    width: 49.88,
    height: 49.88,
    borderRadius: 12.47,
    backgroundColor: "#4E49FF",
    overflow: "hidden",
    transform: [{ rotate: "-12.68deg" }],
  },
  collagePurpleMascot: {
    position: "absolute",
    right: -9.27,
    bottom: -3.16,
  },
  collageYellowWrap: {
    position: "absolute",
    left: 45.11,
    top: 4.5,
    width: 54.34,
    height: 54.34,
    alignItems: "center",
    justifyContent: "center",
  },
  collageYellowTile: {
    width: 49.88,
    height: 49.88,
    borderRadius: 12.47,
    backgroundColor: "#FFD41B",
    overflow: "hidden",
    transform: [{ rotate: "5.39deg" }],
  },
  collageYellowMascot: {
    position: "absolute",
    right: -9.27,
    bottom: -3.17,
  },
  pagination: {
    position: "absolute",
    bottom: 6,
    left: 0,
    right: 0,
    flexDirection: "row",
    alignItems: "center",
    justifyContent: "center",
    gap: 6,
  },
  dot: {
    width: 4,
    height: 4,
    borderRadius: 2,
  },
  dotActive: {
    backgroundColor: "#F9363C",
  },
  dotInactive: {
    backgroundColor: "rgba(0, 0, 0, 0.12)",
  },
});
