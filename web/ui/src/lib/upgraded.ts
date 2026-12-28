// A page that was open during an upgrade gets no file of the new version.
// strazad answers each script it asks for with the module in
// internal/server/console/reload.js, which loads the page again once and
// after that fails with the sentence below.
export const UPGRADED = "Straza was upgraded while this page was open. Reload the page.";

// mixed holds the failed loads whose files came from two versions, which
// happens while two of them answer behind one address. The module above is
// then a file that a screen's own file asks names of, and the browser refuses
// the load before the module runs. Vite reports every failed load of a screen
// in this event, with the error that React throws after it.
const mixed = new WeakSet<Error>();
window.addEventListener("vite:preloadError", (e) => {
  if (e.payload instanceof SyntaxError) mixed.add(e.payload);
});

// isUpgraded reports whether a screen could not load because strazad runs
// another version than the one this page came from.
export const isUpgraded = (error: Error): boolean => error.message === UPGRADED || mixed.has(error);
