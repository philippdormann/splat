// Pre-paint theme init: runs before first paint (parser-blocking script in
// index.html <head>) so dark-OS users never see a light flash while the SPA
// boots. External file because the served Content-Security-Policy is
// script-src 'self' — an inline script would be blocked. Lives under
// /assets/ because the server only serves fingerprinted assets there plus a
// few explicit root files. Keep this dependency-free and synchronous.
(function () {
  try {
    if (window.matchMedia("(prefers-color-scheme: dark)").matches) {
      document.documentElement.classList.add("dark");
    }
  } catch {
    // matchMedia unavailable — App.svelte applies the theme on mount anyway.
  }
})();
