// The split pages (login, session expired, 404): play the video only where
// it makes sense, and run the admin login form's small bits.
"use strict";
document.addEventListener("DOMContentLoaded", () => {
  const $ = (s) => document.querySelector(s);
  const v = $("#bgvid");
  const wide = matchMedia("(min-width: 901px)").matches;
  const still = matchMedia("(prefers-reduced-motion: reduce)").matches;
  // Phones and reduced motion get the poster only (no download).
  if (v && wide && !still && v.dataset.src) {
    v.innerHTML = '<source src="' + v.dataset.src + '" type="video/webm">';
    v.load();
    v.play().catch(() => { /* the poster stays */ });
  }

  const form = $("#admin-form"), toggle = $("#admin-toggle");
  if (toggle && form) {
    toggle.addEventListener("click", () => {
      form.hidden = false;
      toggle.hidden = true;
      toggle.setAttribute("aria-expanded", "true");
      $("#password").focus();
    });
    if (location.search.includes("admin")) toggle.click();
  }
  const eye = $("#eye");
  if (eye) {
    eye.addEventListener("click", () => {
      const on = eye.getAttribute("aria-pressed") !== "true";
      eye.setAttribute("aria-pressed", String(on));
      eye.setAttribute("aria-label", on ? "Hide password" : "Show password");
      $("#password").type = on ? "text" : "password";
      eye.querySelector("use").setAttribute("href", "/static/icons.svg#" + (on ? "eye-off" : "eye"));
    });
  }
});
