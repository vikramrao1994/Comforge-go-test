// Applies the saved theme before first paint to avoid a flash of the wrong theme.
(function () {
  var t = null;
  try { t = localStorage.getItem("hookrelay-theme"); } catch (e) {}
  if (t !== "light" && t !== "dark") {
    t = window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
  }
  document.documentElement.setAttribute("data-theme", t);
})();
