import { View } from "@/tw";

import AssetsGlyphSvg from "../../../../assets/images/wallet/icon-assets-empty.svg";
import EarnCoinsSvg from "../../../../assets/images/wallet/earn-coins.svg";
import StablecoinsGlyphSvg from "../../../../assets/images/wallet/stablecoins-glyph.svg";

export function AssetsGlyph({ size = 28 }: { size?: number }) {
  return <AssetsGlyphSvg width={size} height={size} />;
}

export function StablecoinsGlyph({ size = 48 }: { size?: number }) {
  return <StablecoinsGlyphSvg width={size} height={size} />;
}

export function EarnGlyph({ size = 40 }: { size?: number }) {
  return <EarnCoinsSvg width={size} height={size} />;
}

export function CryptoGlyph({ size = 48 }: { size?: number }) {
  const unit = size / 48;
  const bar = {
    position: "absolute" as const,
    width: 6 * unit,
    borderRadius: 2 * unit,
    backgroundColor: "#FFFFFF",
  };
  return (
    <View
      style={{
        width: size,
        height: size,
        borderRadius: 12 * unit,
        backgroundColor: "#9946FC",
        overflow: "hidden",
      }}
    >
      <View style={{ ...bar, left: 8 * unit, top: 24 * unit, height: 16 * unit }} />
      <View style={{ ...bar, left: 21 * unit, top: 8 * unit, height: 32 * unit }} />
      <View style={{ ...bar, left: 34 * unit, top: 16 * unit, height: 24 * unit }} />
    </View>
  );
}
