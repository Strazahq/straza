// strazad answers with this module when a page asks for a script of another
// version of the console, as a tab does that was open during an upgrade. The
// page then never runs a file its own scripts do not fit. The module loads
// the page again, and where that would not help it says what happened.
const SENTENCE = "Straza was upgraded while this page was open. Reload the page.";
const KEY = "straza.reload";
const AGAIN_AFTER_MS = 30000;

// mayReload stores the time before it allows a reload. The stored time is
// what ends a loop when two versions answer in turn, so without storage
// there is no reload. A time in the future counts as recent.
function mayReload() {
  // Several files can be asked for at once, and they share one reload.
  if (window.strazaReloads) return true;
  try {
    if (Date.now() - Number(sessionStorage.getItem(KEY)) < AGAIN_AFTER_MS) return false;
    const now = String(Date.now());
    sessionStorage.setItem(KEY, now);
    return sessionStorage.getItem(KEY) === now;
  } catch {
    return false;
  }
}

if (mayReload()) {
  window.strazaReloads = true;
  location.reload();
  // An import that never finishes shows no error while the page loads again.
  await new Promise(() => {});
}

// say puts the sentence on a page that shows nothing. The page shows nothing
// when its first script got this module, and also when the error below ends
// an app that has no place for it, so say runs a second time.
function say() {
  const root = document.getElementById("root");
  if (!root || root.hasChildNodes()) return;
  const p = document.createElement("p");
  p.setAttribute("role", "alert");
  p.style.margin = "24px";
  p.textContent = SENTENCE;
  root.append(p);
}
say();
setTimeout(say, 1000);
throw new Error(SENTENCE);
