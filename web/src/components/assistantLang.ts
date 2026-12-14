// Language of the assistant panel's own labels: Dutch when the browser
// prefers Dutch, English otherwise.
export const LABEL_LANG: "en" | "nl" =
  typeof navigator !== "undefined" &&
  (navigator.languages ?? [navigator.language]).some((l) => l?.toLowerCase().startsWith("nl"))
    ? "nl"
    : "en";
