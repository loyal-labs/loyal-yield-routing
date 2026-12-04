import type { FC } from "react";
import type { SvgProps } from "react-native-svg";

import Avatar01 from "../../../assets/images/referrals/avatars/avatar-01.svg";
import Avatar02 from "../../../assets/images/referrals/avatars/avatar-02.svg";
import Avatar03 from "../../../assets/images/referrals/avatars/avatar-03.svg";
import Avatar04 from "../../../assets/images/referrals/avatars/avatar-04.svg";
import Avatar05 from "../../../assets/images/referrals/avatars/avatar-05.svg";
import Avatar06 from "../../../assets/images/referrals/avatars/avatar-06.svg";
import Avatar07 from "../../../assets/images/referrals/avatars/avatar-07.svg";
import Avatar08 from "../../../assets/images/referrals/avatars/avatar-08.svg";
import Avatar09 from "../../../assets/images/referrals/avatars/avatar-09.svg";
import Avatar10 from "../../../assets/images/referrals/avatars/avatar-10.svg";
import Avatar11 from "../../../assets/images/referrals/avatars/avatar-11.svg";
import Avatar12 from "../../../assets/images/referrals/avatars/avatar-12.svg";
import Avatar13 from "../../../assets/images/referrals/avatars/avatar-13.svg";
import Avatar14 from "../../../assets/images/referrals/avatars/avatar-14.svg";
import Avatar15 from "../../../assets/images/referrals/avatars/avatar-15.svg";
import Avatar16 from "../../../assets/images/referrals/avatars/avatar-16.svg";
import Avatar17 from "../../../assets/images/referrals/avatars/avatar-17.svg";
import Avatar18 from "../../../assets/images/referrals/avatars/avatar-18.svg";
import Avatar19 from "../../../assets/images/referrals/avatars/avatar-19.svg";
import Avatar20 from "../../../assets/images/referrals/avatars/avatar-20.svg";
import Avatar21 from "../../../assets/images/referrals/avatars/avatar-21.svg";
import Avatar22 from "../../../assets/images/referrals/avatars/avatar-22.svg";
import Avatar23 from "../../../assets/images/referrals/avatars/avatar-23.svg";
import Avatar24 from "../../../assets/images/referrals/avatars/avatar-24.svg";

const AVATARS: readonly FC<SvgProps>[] = [
  Avatar01,
  Avatar02,
  Avatar03,
  Avatar04,
  Avatar05,
  Avatar06,
  Avatar07,
  Avatar08,
  Avatar09,
  Avatar10,
  Avatar11,
  Avatar12,
  Avatar13,
  Avatar14,
  Avatar15,
  Avatar16,
  Avatar17,
  Avatar18,
  Avatar19,
  Avatar20,
  Avatar21,
  Avatar22,
  Avatar23,
  Avatar24,
];

export const REFERRAL_AVATAR_COUNT = AVATARS.length;

// FNV-1a 32-bit hash followed by a Murmur3 avalanche finalizer so similar
// seeds (short wallet labels bound on the same day) spread uniformly across
// all 24 mascot avatars and stay identical to the web app.
export function referralAvatarIndex(seed: string): number {
  let hash = 0x811c9dc5;
  for (let i = 0; i < seed.length; i += 1) {
    hash ^= seed.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193);
  }
  hash ^= hash >>> 16;
  hash = Math.imul(hash, 0x85ebca6b);
  hash ^= hash >>> 13;
  hash = Math.imul(hash, 0xc2b2ae35);
  hash ^= hash >>> 16;
  return (hash >>> 0) % REFERRAL_AVATAR_COUNT;
}

export function referralAvatarComponent(seed: string): FC<SvgProps> {
  return AVATARS[referralAvatarIndex(seed)];
}
