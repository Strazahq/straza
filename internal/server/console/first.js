// strazad puts this script before all others on both entry pages. The files
// of the first load can come from two versions, when two of them answer
// behind one address. A file then misses a name that another one asks for,
// and the browser runs none of them, so the page stays white. The address
// below has no mark, so strazad answers it with reload.js.
addEventListener("error", (e) => {
  if (e.error instanceof SyntaxError && !document.getElementById("root").hasChildNodes()) import("../reload.js");
});
