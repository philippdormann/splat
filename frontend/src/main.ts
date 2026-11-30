import "./app.css";
import "@fontsource-variable/oxanium";
import App from "./App.svelte";
import { mount } from "svelte";

const el = document.getElementById("app");
if (el) {
  mount(App, { target: el });
}

if (import.meta.env.PROD && "serviceWorker" in navigator) {
  // Only the Go binary serves /sw.js; ignore the dev server's 404.
  void navigator.serviceWorker.register("/sw.js").catch(() => {});
}
