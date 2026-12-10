import { pauseReplay } from "../analytics";
import { useReplayPause } from "../use-replay-pause";

type Effect = () => (() => void) | undefined;
const effects: { effect: Effect; deps: unknown[] }[] = [];

jest.mock("react", () => ({
  useLayoutEffect: (effect: Effect, deps: unknown[]) =>
    effects.push({ effect, deps }),
}));
jest.mock("../analytics", () => ({ pauseReplay: jest.fn() }));

const pause = jest.mocked(pauseReplay);

beforeEach(() => {
  effects.length = 0;
  pause.mockReset();
});

test("an active screen pauses replay until it unmounts", () => {
  const resume = jest.fn();
  pause.mockReturnValue(resume);
  useReplayPause();
  const [{ effect, deps }] = effects;
  expect(deps).toEqual([true]);
  const cleanup = effect();
  expect(pause).toHaveBeenCalledTimes(1);
  expect(resume).not.toHaveBeenCalled();
  cleanup?.();
  expect(resume).toHaveBeenCalledTimes(1);
});

test("an inactive screen leaves replay running", () => {
  useReplayPause(false);
  const [{ effect, deps }] = effects;
  expect(deps).toEqual([false]);
  expect(effect()).toBeUndefined();
  expect(pause).not.toHaveBeenCalled();
});
