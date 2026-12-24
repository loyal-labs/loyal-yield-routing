// Under test: the card and modal stay hidden in production unless this
// browser opted in by opening the wallet once with ?securityUpdate=1
// (?securityUpdate=0 opts out). Local and dev environments always show it.
// Deposits still rotate retired policies for everyone.

const OPT_IN_PARAM = "securityUpdate";
const OPT_IN_STORAGE_KEY = "loyal.dev.securityUpdate";

export function readSecurityUpdateOptIn(
  appEnvironment: "local" | "dev" | "prod",
  location: Pick<Location, "search"> | undefined,
  storage: Pick<Storage, "getItem" | "setItem" | "removeItem"> | undefined
): boolean {
  if (appEnvironment !== "prod") {
    return true;
  }
  if (!(location && storage)) {
    return false;
  }
  try {
    const requested = new URLSearchParams(location.search).get(OPT_IN_PARAM);
    if (requested === "1") {
      storage.setItem(OPT_IN_STORAGE_KEY, "1");
    } else if (requested === "0") {
      storage.removeItem(OPT_IN_STORAGE_KEY);
    }
    return storage.getItem(OPT_IN_STORAGE_KEY) === "1";
  } catch {
    return false;
  }
}
