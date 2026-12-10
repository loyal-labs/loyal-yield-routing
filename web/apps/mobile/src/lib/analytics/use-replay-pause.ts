import { useLayoutEffect } from "react";

import { pauseReplay } from "./analytics";

// Layout effect so recording stops before the screen can take input.
export function useReplayPause(active = true): void {
  useLayoutEffect(() => (active ? pauseReplay() : undefined), [active]);
}
