import {
  type BottomSheetModalHandle,
  createBottomSheetModalController,
} from "../useControlledBottomSheetModal";

function createTestHarness() {
  const frames = new Map<number, () => void>();
  let nextFrameId = 1;
  const timers = new Map<number, () => void>();
  let nextTimerId = 1;

  const present = jest.fn();
  const dismiss = jest.fn();
  const snapToIndex = jest.fn();
  const onDismiss = jest.fn();
  const onChange = jest.fn();

  const sheet: BottomSheetModalHandle = {
    present,
    dismiss,
    snapToIndex,
  };

  const controller = createBottomSheetModalController({
    getSheet: () => sheet,
    onDismiss,
    onChange,
    scheduleFrame: (cb) => {
      const id = nextFrameId++;
      frames.set(id, cb);
      return id;
    },
    cancelFrame: (id) => {
      frames.delete(id);
    },
    scheduleTimer: (cb) => {
      const id = nextTimerId++;
      timers.set(id, cb);
      return id as unknown as ReturnType<typeof setTimeout>;
    },
    cancelTimer: (id) => {
      timers.delete(id as unknown as number);
    },
  });

  const flushFrames = () => {
    while (frames.size > 0) {
      const batch = Array.from(frames.entries());
      frames.clear();
      for (const [, cb] of batch) {
        cb();
      }
    }
  };

  const flushTimers = () => {
    const batch = Array.from(timers.entries());
    timers.clear();
    for (const [, cb] of batch) {
      cb();
    }
  };

  return {
    controller,
    present,
    dismiss,
    snapToIndex,
    onDismiss,
    onChange,
    flushFrames,
    flushTimers,
  };
}

describe("createBottomSheetModalController", () => {
  it("opens, settles, dismisses via requestDismiss, and notifies parent once onDismiss fires", () => {
    const h = createTestHarness();

    h.controller.sync(true, 1);
    expect(h.present).toHaveBeenCalledTimes(1);
    expect(h.controller.getPhase()).toBe("presenting");

    h.controller.handleChange(0);
    expect(h.controller.getPhase()).toBe("open");
    expect(h.onChange).toHaveBeenCalledWith(0);

    h.controller.requestDismiss();
    expect(h.dismiss).toHaveBeenCalledTimes(1);
    expect(h.onDismiss).not.toHaveBeenCalled();
    expect(h.controller.getPhase()).toBe("dismissing");

    h.controller.handleDismiss();
    expect(h.controller.getPhase()).toBe("closed");
    expect(h.onDismiss).toHaveBeenCalledTimes(1);
  });

  it("defers re-present when user taps the same button mid-dismiss instead of losing the tap", () => {
    const h = createTestHarness();

    h.controller.sync(true, 1);
    h.controller.handleChange(0);

    // User taps X -> dismiss animation starts.
    h.controller.requestDismiss();
    expect(h.dismiss).toHaveBeenCalledTimes(1);
    expect(h.controller.getPhase()).toBe("dismissing");

    // User taps the same action button again before the close animation finishes.
    h.controller.sync(true, 2);
    expect(h.present).toHaveBeenCalledTimes(1); // waits for old dismiss to finish

    // Old dismiss finishes -> immediately re-presents cleanly without calling parent onDismiss.
    h.controller.handleDismiss();
    expect(h.onDismiss).not.toHaveBeenCalled();
    expect(h.present).toHaveBeenCalledTimes(2);
    expect(h.controller.getPhase()).toBe("presenting");
  });

  it("defers dismiss across two frames when closed immediately after present before rAF mounts", () => {
    const h = createTestHarness();

    h.controller.sync(true, 1);
    expect(h.present).toHaveBeenCalledTimes(1);
    expect(h.controller.getPhase()).toBe("presenting");

    // Parent closes on the very same tick before BottomSheetModal's internal rAF ran.
    h.controller.sync(false, 1);
    expect(h.dismiss).not.toHaveBeenCalled();
    expect(h.controller.getPhase()).toBe("dismissing");

    h.flushFrames();
    expect(h.dismiss).toHaveBeenCalledTimes(1);

    // Even if BottomSheet finishes animating open first, handleChange immediately re-dismisses.
    h.controller.handleChange(0);
    expect(h.dismiss).toHaveBeenCalledTimes(2);

    h.controller.handleDismiss();
    expect(h.controller.getPhase()).toBe("closed");
    expect(h.onDismiss).toHaveBeenCalledTimes(1);
  });

  it("recovers via watchdog if BottomSheetModal swallows dismiss without firing onDismiss", () => {
    const h = createTestHarness();

    h.controller.sync(true, 1);
    h.controller.sync(false, 1);
    h.flushFrames();
    expect(h.controller.getPhase()).toBe("dismissing");

    // Suppose BottomSheetModal returned early and never emitted onDismiss.
    h.flushTimers();
    expect(h.controller.getPhase()).toBe("closed");
    expect(h.onDismiss).toHaveBeenCalledTimes(1);

    // Subsequent tap works normally instead of becoming a dead button.
    h.controller.sync(true, 2);
    expect(h.present).toHaveBeenCalledTimes(2);
    expect(h.controller.getPhase()).toBe("presenting");
  });

  it("recovers cleanly if requestDismiss is tapped while controller is already closed", () => {
    const h = createTestHarness();

    h.controller.requestDismiss();
    expect(h.onDismiss).toHaveBeenCalledTimes(1);
    expect(h.controller.getPhase()).toBe("closed");
  });

  it("cancels a deferred pre-mount dismiss without flickering if re-opened before rAF fires", () => {
    const h = createTestHarness();

    h.controller.sync(true, 1);
    h.controller.sync(false, 1);
    expect(h.dismiss).not.toHaveBeenCalled();
    expect(h.controller.getPhase()).toBe("dismissing");

    // Re-opened before the deferred 2-frame dismiss ever dispatched.
    h.controller.sync(true, 2);
    expect(h.controller.getPhase()).toBe("presenting");

    h.flushFrames();
    h.flushTimers();
    expect(h.dismiss).not.toHaveBeenCalled();
    expect(h.onDismiss).not.toHaveBeenCalled();

    h.controller.handleChange(0);
    expect(h.controller.getPhase()).toBe("open");
  });
});
